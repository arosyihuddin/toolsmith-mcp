package httpserver

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"math"
	"net/http"
	"os"
	"strings"

	"github.com/arosyihuddin/toolsmith-mcp/backend-go/internal/brain"
	"github.com/arosyihuddin/toolsmith-mcp/backend-go/internal/events"
	coremcp "github.com/arosyihuddin/toolsmith-mcp/backend-go/internal/mcp"
	"github.com/google/uuid"
)

const (
	summaryLimit   = 40_000
	agentsMdStart  = "<!-- toolsmith:summary:start -->"
	agentsMdEnd    = "<!-- toolsmith:summary:end -->"
	agentsMdNotice = "<!-- Ditulis dari Toolsmith; bagian di luar penanda ini tidak diubah. -->"
)

type projectAPI struct {
	db    *sql.DB
	brain *brain.Manager
	bus   *events.Bus
}

func displayProjectAgent(agent string) string {
	if agent == "toolsmith-go" {
		return "toolsmith"
	}
	return agent
}

func displayNullableProjectAgent(agent sql.NullString) any {
	if !agent.Valid {
		return nil
	}
	return displayProjectAgent(agent.String)
}

func displayProjectAgentPointer(agent *string) *string {
	if agent == nil {
		return nil
	}
	display := displayProjectAgent(*agent)
	return &display
}

func consoleActor(r *http.Request) string {
	if r.Header.Get("X-Toolsmith-Actor") == "Toolsmith UI" {
		return "Toolsmith UI"
	}
	return "Console"
}

// cleanText redacts secrets, trims and caps a string at limit runes.
func cleanText(value any, limit int) string {
	text, _ := value.(string)
	text = strings.TrimSpace(coremcp.RedactSecrets(text))
	if runes := []rune(text); len(runes) > limit {
		text = string(runes[:limit])
	}
	return text
}

func cleanList(value any, limit int) []string {
	out := []string{}
	items, _ := value.([]any)
	for _, item := range items {
		if text := cleanText(item, 500); text != "" && len(out) < limit {
			out = append(out, text)
		}
	}
	return out
}

func validTodoStatus(status string) bool {
	return status == "pending" || status == "in_progress" || status == "completed"
}

func (a *projectAPI) fail(w http.ResponseWriter) {
	writeDashboardError(w, http.StatusServiceUnavailable, "project operation failed")
}

// record journals the change for Brain sync before the local row is written.
func (a *projectAPI) record(w http.ResponseWriter, r *http.Request, project, kind, id string, value any) bool {
	if a.brain == nil {
		return true
	}
	if err := a.brain.RecordProjectChange(r.Context(), project, kind, id, value, consoleActor(r)); err != nil {
		writeDashboardError(w, http.StatusBadRequest, err.Error())
		return false
	}
	return true
}

func (a *projectAPI) changed(project string) {
	if a.bus == nil {
		return
	}
	data := map[string]any{}
	if project != "" {
		data["project"] = project
	}
	a.bus.PublishDashboard(events.DashboardEvent{Type: "project.updated", Data: data})
}

func (a *projectAPI) touch(r *http.Request, project string) {
	_, _ = a.db.ExecContext(r.Context(), "UPDATE projects SET last_agent=?,last_active_at=? WHERE id=?", consoleActor(r), consoleNow(), project)
	a.changed(project)
}

// serve handles /api/projects/:id and its notes, todos, activity and agents-md.
func (a *projectAPI) serve(w http.ResponseWriter, r *http.Request, id string, rest []string) {
	var name, root, summary string
	err := a.db.QueryRowContext(r.Context(), "SELECT name,root,summary FROM projects WHERE id=?", id).Scan(&name, &root, &summary)
	if errors.Is(err, sql.ErrNoRows) {
		writeDashboardError(w, http.StatusNotFound, "Proyek tidak ditemukan.")
		return
	}
	if err != nil {
		a.fail(w)
		return
	}
	switch {
	case len(rest) == 0:
		switch r.Method {
		case http.MethodGet:
			serveProjectDetail(w, r, a.db, id)
		case http.MethodPatch:
			a.update(w, r, id)
		case http.MethodDelete:
			a.remove(w, r, id)
		default:
			methodNotAllowed(w, "GET, PATCH, DELETE")
		}
	case len(rest) == 1 && rest[0] == "activity":
		a.activity(w, r, id)
	case len(rest) == 1 && rest[0] == "agents-md":
		a.agentsMd(w, r, root, summary)
	case len(rest) <= 2 && rest[0] == "todos":
		a.todos(w, r, id, rest[1:])
	case len(rest) <= 2 && rest[0] == "notes":
		a.notes(w, r, id, rest[1:])
	default:
		writeDashboardError(w, http.StatusNotFound, "Not found")
	}
}

func (a *projectAPI) update(w http.ResponseWriter, r *http.Request, id string) {
	body, ok := readConsoleBody(w, r)
	if !ok {
		return
	}
	// Validate everything before the first write.
	var name, summary string
	rawName, setName := body["name"]
	rawSummary, setSummary := body["summary"]
	if setName {
		if name = cleanName(rawName); name == "" {
			writeDashboardError(w, http.StatusBadRequest, "Nama proyek tidak boleh kosong.")
			return
		}
	}
	if setSummary {
		text, isText := rawSummary.(string)
		summary = coremcp.RedactSecrets(text)
		if !isText || len([]rune(summary)) > summaryLimit {
			writeDashboardError(w, http.StatusBadRequest, fmt.Sprintf("Ringkasan tidak valid (maks %d karakter).", summaryLimit))
			return
		}
		if !a.record(w, r, id, "summary", "summary", map[string]any{"kind": "summary", "text": summary}) {
			return
		}
	}
	now := consoleNow()
	query, args := "UPDATE projects SET updated_at=?", []any{now}
	if setName {
		query, args = query+",name=?", append(args, name)
	}
	if setSummary {
		query, args = query+",summary=?,summary_updated_by=?,summary_updated_at=?", append(args, summary, consoleActor(r), now)
	}
	if _, err := a.db.ExecContext(r.Context(), query+" WHERE id=?", append(args, id)...); err != nil {
		a.fail(w)
		return
	}
	a.changed(id)
	project, err := a.view(r, id)
	if err != nil {
		a.fail(w)
		return
	}
	writeDashboardJSON(w, map[string]any{"project": project})
}

// cleanName trims a project name to 120 runes without redaction.
func cleanName(value any) string {
	text, _ := value.(string)
	text = strings.TrimSpace(text)
	if runes := []rune(text); len(runes) > 120 {
		text = string(runes[:120])
	}
	return text
}

func (a *projectAPI) view(r *http.Request, id string) (map[string]any, error) {
	var name, root, summary, created, updated string
	var summaryBy, summaryAt, lastAgent, lastActive *string
	var todos, notes int
	err := a.db.QueryRowContext(r.Context(), `SELECT name,root,summary,summary_updated_by,summary_updated_at,last_agent,last_active_at,created_at,updated_at,
	(SELECT count(*) FROM project_todos WHERE project_id=p.id AND status<>'completed'),
	(SELECT count(*) FROM project_notes WHERE project_id=p.id) FROM projects p WHERE id=?`, id).
		Scan(&name, &root, &summary, &summaryBy, &summaryAt, &lastAgent, &lastActive, &created, &updated, &todos, &notes)
	return map[string]any{"id": id, "name": name, "root": root, "summary": summary, "summaryUpdatedBy": displayProjectAgentPointer(summaryBy), "summaryUpdatedAt": summaryAt, "lastAgent": displayProjectAgentPointer(lastAgent), "lastActiveAt": lastActive, "createdAt": created, "updatedAt": updated, "openTodos": todos, "notes": notes}, err
}

// remove unregisters a project; files on disk are never touched.
func (a *projectAPI) remove(w http.ResponseWriter, r *http.Request, id string) {
	tx, err := a.db.BeginTx(r.Context(), nil)
	if err != nil {
		a.fail(w)
		return
	}
	defer tx.Rollback()
	var linked int
	if err = tx.QueryRow("SELECT count(*) FROM brain_links WHERE project=?", id).Scan(&linked); err != nil {
		a.fail(w)
		return
	}
	if linked > 0 {
		writeDashboardError(w, http.StatusConflict, "Putuskan tautan Brain sebelum menghapus proyek")
		return
	}
	for _, query := range []string{"DELETE FROM project_notes WHERE project_id=?", "DELETE FROM project_todos WHERE project_id=?", "DELETE FROM project_activity WHERE project_id=?", "DELETE FROM projects WHERE id=?"} {
		if _, err = tx.Exec(query, id); err != nil {
			a.fail(w)
			return
		}
	}
	if err = tx.Commit(); err != nil {
		a.fail(w)
		return
	}
	a.changed("")
	w.WriteHeader(http.StatusNoContent)
}

func (a *projectAPI) activity(w http.ResponseWriter, r *http.Request, id string) {
	if r.Method != http.MethodGet {
		methodNotAllowed(w, http.MethodGet)
		return
	}
	limit := min(positiveInt(r.URL.Query().Get("limit"), 100), 500)
	rows, err := a.db.QueryContext(r.Context(), "SELECT id,session_id,agent,action,detail,path,created_at FROM project_activity WHERE project_id=? ORDER BY created_at DESC LIMIT ?", id, limit)
	if err != nil {
		a.fail(w)
		return
	}
	defer rows.Close()
	activity := []map[string]any{}
	for rows.Next() {
		var aid, agent, action, detail, created string
		var session, path *string
		if rows.Scan(&aid, &session, &agent, &action, &detail, &path, &created) != nil {
			a.fail(w)
			return
		}
		activity = append(activity, map[string]any{"id": aid, "projectId": id, "sessionId": session, "agent": displayProjectAgent(agent), "action": action, "detail": detail, "path": path, "createdAt": created})
	}
	if rows.Err() != nil {
		a.fail(w)
		return
	}
	writeDashboardJSON(w, map[string]any{"activity": activity})
}

// agentsMd writes the summary between Toolsmith markers in AGENTS.md. os.Root
// refuses a symlink that leaves the project folder.
func (a *projectAPI) agentsMd(w http.ResponseWriter, r *http.Request, root, summary string) {
	if r.Method != http.MethodPost {
		methodNotAllowed(w, http.MethodPost)
		return
	}
	if strings.TrimSpace(summary) == "" {
		writeDashboardError(w, http.StatusBadRequest, "Ringkasan masih kosong.")
		return
	}
	writeFailed := func() { writeDashboardError(w, http.StatusConflict, "AGENTS.md tidak bisa dibaca atau ditulis.") }
	dir, err := os.OpenRoot(root)
	if err != nil {
		writeFailed()
		return
	}
	defer dir.Close()
	data, err := dir.ReadFile("AGENTS.md")
	created := errors.Is(err, fs.ErrNotExist)
	if err != nil && !created {
		writeFailed()
		return
	}
	current := string(data)
	block := agentsMdStart + "\n" + agentsMdNotice + "\n" + strings.TrimSpace(summary) + "\n" + agentsMdEnd
	start, end := strings.Index(current, agentsMdStart), strings.Index(current, agentsMdEnd)
	next := block + "\n"
	if start >= 0 && end > start {
		next = current[:start] + block + current[end+len(agentsMdEnd):]
	} else if head := strings.TrimRight(current, " \t\r\n"); head != "" {
		next = head + "\n\n" + next
	}
	if err = dir.WriteFile("AGENTS.md", []byte(next), 0o644); err != nil {
		writeFailed()
		return
	}
	writeDashboardJSON(w, map[string]any{"file": root + string(os.PathSeparator) + "AGENTS.md", "created": created})
}

func (a *projectAPI) todos(w http.ResponseWriter, r *http.Request, project string, rest []string) {
	now, actor := consoleNow(), consoleActor(r)
	var id, title, status, created string
	var position int
	if len(rest) == 0 {
		if r.Method != http.MethodPost {
			methodNotAllowed(w, http.MethodPost)
			return
		}
		status, created, id = "pending", now, uuid.NewString()
	} else {
		if r.Method != http.MethodPatch && r.Method != http.MethodDelete {
			methodNotAllowed(w, "PATCH, DELETE")
			return
		}
		id = rest[0]
		err := a.db.QueryRowContext(r.Context(), "SELECT title,status,position,created_at FROM project_todos WHERE id=? AND project_id=?", id, project).Scan(&title, &status, &position, &created)
		if errors.Is(err, sql.ErrNoRows) {
			writeDashboardError(w, http.StatusNotFound, "Todo tidak ditemukan.")
			return
		}
		if err != nil {
			a.fail(w)
			return
		}
	}
	if r.Method == http.MethodDelete {
		if !a.record(w, r, project, "todo", id, json.RawMessage("null")) {
			return
		}
		if _, err := a.db.ExecContext(r.Context(), "DELETE FROM project_todos WHERE id=? AND project_id=?", id, project); err != nil {
			a.fail(w)
			return
		}
		a.changed(project)
		w.WriteHeader(http.StatusNoContent)
		return
	}
	body, ok := readConsoleBody(w, r)
	if !ok {
		return
	}
	if value, present := body["title"]; present || len(rest) == 0 {
		if title = cleanText(value, 500); title == "" {
			writeDashboardError(w, http.StatusBadRequest, "Judul todo tidak boleh kosong.")
			return
		}
	}
	if value, present := body["status"]; present && value != nil {
		if status, _ = value.(string); !validTodoStatus(status) {
			writeDashboardError(w, http.StatusBadRequest, "Status todo tidak valid.")
			return
		}
	}
	if len(rest) == 0 {
		if err := a.db.QueryRowContext(r.Context(), "SELECT COALESCE(MAX(position),0)+1 FROM project_todos WHERE project_id=?", project).Scan(&position); err != nil {
			a.fail(w)
			return
		}
	} else if value, isNumber := body["position"].(float64); isNumber && math.Abs(value) < 1e9 {
		position = int(value)
	}
	if !a.record(w, r, project, "todo", id, map[string]any{"kind": "todo", "title": title, "status": status, "position": position}) {
		return
	}
	code := http.StatusOK
	var err error
	if len(rest) == 0 {
		code = http.StatusCreated
		_, err = a.db.ExecContext(r.Context(), "INSERT INTO project_todos(id,project_id,title,status,position,updated_by,created_at,updated_at) VALUES(?,?,?,?,?,?,?,?)", id, project, title, status, position, actor, now, now)
	} else {
		_, err = a.db.ExecContext(r.Context(), "UPDATE project_todos SET title=?,status=?,position=?,updated_by=?,updated_at=? WHERE id=? AND project_id=?", title, status, position, actor, now, id, project)
	}
	if err != nil {
		a.fail(w)
		return
	}
	a.touch(r, project)
	writeConsoleStatus(w, code, map[string]any{"todo": map[string]any{"id": id, "projectId": project, "title": title, "status": status, "position": position, "updatedBy": actor, "createdAt": created, "updatedAt": now}})
}

func (a *projectAPI) notes(w http.ResponseWriter, r *http.Request, project string, rest []string) {
	now, actor := consoleNow(), consoleActor(r)
	var id, kind, agent, summary, done, next, files, created string
	var pinned bool
	if len(rest) == 0 {
		if r.Method != http.MethodPost {
			methodNotAllowed(w, http.MethodPost)
			return
		}
		id, kind, agent, created = uuid.NewString(), "handoff", actor, now
	} else {
		if r.Method != http.MethodPatch && r.Method != http.MethodDelete {
			methodNotAllowed(w, "PATCH, DELETE")
			return
		}
		id = rest[0]
		err := a.db.QueryRowContext(r.Context(), "SELECT kind,agent,summary,done,next,files,pinned,created_at FROM project_notes WHERE id=? AND project_id=?", id, project).
			Scan(&kind, &agent, &summary, &done, &next, &files, &pinned, &created)
		if errors.Is(err, sql.ErrNoRows) {
			writeDashboardError(w, http.StatusNotFound, "Catatan tidak ditemukan.")
			return
		}
		if err != nil {
			a.fail(w)
			return
		}
	}
	if r.Method == http.MethodDelete {
		// Automatic notes are local only and never enter the Brain journal.
		if kind == "handoff" && !a.record(w, r, project, "handoff", id, json.RawMessage("null")) {
			return
		}
		if _, err := a.db.ExecContext(r.Context(), "DELETE FROM project_notes WHERE id=? AND project_id=?", id, project); err != nil {
			a.fail(w)
			return
		}
		a.changed(project)
		w.WriteHeader(http.StatusNoContent)
		return
	}
	body, ok := readConsoleBody(w, r)
	if !ok {
		return
	}
	doneList, nextList, fileList := parseProjectList(done), parseProjectList(next), parseProjectList(files)
	if value, present := body["summary"]; present || len(rest) == 0 {
		if summary = cleanText(value, 8000); summary == "" {
			writeDashboardError(w, http.StatusBadRequest, "Ringkasan catatan tidak boleh kosong.")
			return
		}
	}
	if value, present := body["done"]; present {
		doneList = cleanList(value, 50)
	}
	if value, present := body["next"]; present {
		nextList = cleanList(value, 50)
	}
	if len(rest) == 0 {
		fileList = cleanList(body["files"], 200)
	} else if value, isBool := body["pinned"].(bool); isBool {
		pinned = value
	}
	if kind == "handoff" && !a.record(w, r, project, "handoff", id, map[string]any{"kind": "handoff", "summary": summary, "done": doneList, "next": nextList, "files": fileList, "pinned": pinned}) {
		return
	}
	encode := func(list []string) string { data, _ := json.Marshal(list); return string(data) }
	code := http.StatusOK
	var err error
	if len(rest) == 0 {
		code = http.StatusCreated
		_, err = a.db.ExecContext(r.Context(), "INSERT INTO project_notes(id,project_id,kind,agent,summary,done,next,files,pinned,created_at,updated_at) VALUES(?,?,'handoff',?,?,?,?,?,0,?,?)", id, project, agent, summary, encode(doneList), encode(nextList), encode(fileList), now, now)
	} else {
		_, err = a.db.ExecContext(r.Context(), "UPDATE project_notes SET summary=?,done=?,next=?,pinned=?,updated_at=? WHERE id=? AND project_id=?", summary, encode(doneList), encode(nextList), pinned, now, id, project)
	}
	if err != nil {
		a.fail(w)
		return
	}
	a.touch(r, project)
	writeConsoleStatus(w, code, map[string]any{"note": map[string]any{"id": id, "kind": kind, "agent": agent, "summary": summary, "done": doneList, "next": nextList, "files": fileList, "pinned": pinned, "createdAt": created, "updatedAt": now}})
}
