package mcp

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/arosyihuddin/toolsmith-mcp/backend-go/internal/database"
	"github.com/google/uuid"
)

var (
	secretAuthRE       = regexp.MustCompile(`(?i)\b(Bearer|Basic)\s+[A-Za-z0-9._~+/=-]{8,}`)
	secretAssignmentRE = regexp.MustCompile(`(?i)\b((?:api[_-]?)?(?:key|token|secret|password|passwd|pwd)s?\s*[=:]\s*)(?:"[^"]{4,}"|'[^']{4,}'|[^\s"']{4,})`)
	secretPrefixRE     = regexp.MustCompile(`\b(gh[pousr]_|sk-|xox[abp]-|AKIA)[A-Za-z0-9_-]{8,}`)
	longHexRE          = regexp.MustCompile(`\b[a-f0-9]{32,}\b`)
)

func redactProjectSecrets(value string) string {
	value = secretAuthRE.ReplaceAllString(value, "$1 ••••")
	value = secretAssignmentRE.ReplaceAllString(value, "$1••••")
	value = secretPrefixRE.ReplaceAllString(value, "$1••••")
	return longHexRE.ReplaceAllStringFunc(value, func(hex string) string {
		if len(hex) == 40 {
			return hex
		}
		return "••••"
	})
}
func projectToolDefinitions() []Tool {
	path := ToolField{Type: "string", Description: "Any path inside the project. Omit to use the configured workspace."}
	return []Tool{
		newTool("project_list", "List every project registered in Toolsmith (read-only).", map[string]ToolField{}),
		newTool("project_context", "Read the registered project summary, repository guidance files, latest handoffs, open todos and recent activity.", map[string]ToolField{"path": path}),
		newTool("project_search", "Full-text search across project memories, handoffs, todos and summaries.", map[string]ToolField{"path": path, "query": {Type: "string", Required: true}, "kinds": {Type: "array", ItemsType: "string", ItemsEnum: []string{"decision", "knowledge", "handoff", "todo", "summary"}, Description: "Limit to decision, knowledge, handoff, todo and/or summary."}, "limit": {Type: "integer", Minimum: intPtr(1), Maximum: intPtr(50), Default: 20}}),
		newTool("project_summary", "Replace or append to the project summary stored in Toolsmith.", map[string]ToolField{"path": path, "action": {Type: "string", Enum: []string{"replace", "append"}, Default: "replace"}, "text": {Type: "string", Required: true}}),
		newTool("project_handoff", "Save a project handoff note and optionally add its next steps to the shared todo list.", map[string]ToolField{"path": path, "summary": {Type: "string", Required: true}, "done": {Type: "array", ItemsType: "string", MaxItems: intPtr(50), Description: "What was completed."}, "next": {Type: "array", ItemsType: "string", MaxItems: intPtr(50), Description: "Next steps or open problems."}, "files": {Type: "array", ItemsType: "string", MaxItems: intPtr(200), Description: "Files created or changed."}, "addTodos": {Type: "boolean", Default: true}}),
		newTool("project_todo", "List, add, update or remove shared project todos.", map[string]ToolField{"path": path, "action": {Type: "string", Required: true, Enum: []string{"list", "add", "update", "remove"}}, "id": {Type: "string"}, "title": {Type: "string"}, "status": {Type: "string", Enum: []string{"pending", "in_progress", "completed"}}}),
	}
}

const (
	internalAgentID = "toolsmith-go"
	displayAgentID  = "toolsmith"
)

func displayAgent(agent string) string {
	if agent == internalAgentID {
		return displayAgentID
	}
	return agent
}

func newID() string      { return uuid.NewString() }
func projectNow() string { return time.Now().UTC().Format(time.RFC3339Nano) }
func ensureProject(ctx context.Context, db *sql.DB, path, agent string) (string, string, error) {
	if path == "" {
		return "", "", fmt.Errorf("project path is required")
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", "", err
	}
	abs = filepath.Clean(abs)
	if output, e := exec.CommandContext(ctx, "git", "-C", abs, "rev-parse", "--show-toplevel").Output(); e == nil {
		if root, e := filepath.Abs(strings.TrimSpace(string(output))); e == nil {
			abs = root
		}
	}
	info, err := os.Stat(abs)
	if err != nil || !info.IsDir() {
		return "", "", fmt.Errorf("project path is not a directory: %s", abs)
	}
	var id, name string
	err = db.QueryRowContext(ctx, "SELECT id,name FROM projects WHERE root=? ORDER BY created_at LIMIT 1", abs).Scan(&id, &name)
	if err == sql.ErrNoRows {
		name = filepath.Base(abs)
		id = newID()
		now := projectNow()
		_, err = db.ExecContext(ctx, "INSERT INTO projects(id,name,root,summary,last_agent,last_active_at,created_at,updated_at) VALUES(?,?,?,'',?,?,?,?)", id, name, abs, agent, now, now, now)
		if err != nil {
			return "", "", err
		}
	} else if err != nil {
		return "", "", err
	}
	_, _ = db.ExecContext(ctx, "UPDATE projects SET last_agent=?,last_active_at=?,updated_at=? WHERE id=?", agent, projectNow(), projectNow(), id)
	return id, name, nil
}
func projectPath(config ToolConfig, args map[string]any) (string, error) {
	p, err := stringArg(args, "path", false)
	if err != nil {
		return "", err
	}
	if p == "" {
		return config.Workspace, nil
	}
	return resolvePath(p, config.Workspace)
}
func projectActivity(ctx context.Context, db *sql.DB, id, agent, action, detail string) {
	now := projectNow()
	_, _ = db.ExecContext(ctx, "INSERT INTO project_activity(id,project_id,agent,action,detail,created_at) VALUES(?,?,?,?,?,?)", newID(), id, agent, action, detail, now)
	_, _ = db.ExecContext(ctx, "UPDATE projects SET last_agent=?,last_active_at=?,updated_at=? WHERE id=?", agent, now, now, id)
}
func stringArrayArg(args map[string]any, key string) ([]string, error) {
	value, ok := args[key]
	if !ok || value == nil {
		return []string{}, nil
	}
	out := []string{}
	switch items := value.(type) {
	case []string:
		out = append(out, items...)
	case []any:
		for _, item := range items {
			v, ok := item.(string)
			if !ok {
				return nil, fmt.Errorf("%s items must be strings", key)
			}
			out = append(out, v)
		}
	default:
		return nil, fmt.Errorf("%s must be an array", key)
	}
	if len(out) > 200 {
		return nil, fmt.Errorf("%s has too many entries", key)
	}
	for i, item := range out {
		out[i] = redactProjectSecrets(item)
		if len(item) > 500 {
			return nil, fmt.Errorf("%s item exceeds 500 characters", key)
		}
	}
	return out, nil
}

func projectTool(ctx context.Context, c ToolConfig, args map[string]any) (any, error) {
	if c.DB == nil {
		return nil, fmt.Errorf("project storage unavailable")
	}
	agent := internalAgentID
	name := args["__tool"].(string)
	if name == "project_list" {
		rows, err := c.DB.QueryContext(ctx, "SELECT id,name,root FROM projects ORDER BY name COLLATE NOCASE")
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		items := []map[string]string{}
		for rows.Next() {
			var id, n, p string
			if err = rows.Scan(&id, &n, &p); err != nil {
				return nil, err
			}
			items = append(items, map[string]string{"id": id, "name": n, "path": p})
		}
		return map[string]any{"projects": items}, rows.Err()
	}
	path, err := projectPath(c, args)
	if err != nil {
		return nil, err
	}
	id, projectName, err := ensureProject(ctx, c.DB, path, agent)
	if err != nil {
		return nil, err
	}
	switch name {
	case "project_search":
		query, _ := stringArg(args, "query", true)
		limit, e := intArg(args, "limit", 20, 1, 50)
		if e != nil {
			return nil, e
		}
		kinds := []string{"decision", "knowledge", "handoff", "todo", "summary"}
		if raw, ok := args["kinds"]; ok {
			kinds = nil
			if items, ok := raw.([]any); ok {
				for _, item := range items {
					if v, ok := item.(string); ok {
						kinds = append(kinds, v)
					}
				}
			} else if items, ok := raw.([]string); ok {
				kinds = items
			}
		}
		return searchProjectDB(ctx, c.DB, id, query, kinds, limit)
	case "project_summary":
		text, e := stringArg(args, "text", true)
		if e != nil {
			return nil, e
		}
		action, _ := stringArg(args, "action", false)
		if action == "" {
			action = "replace"
		}
		text = redactProjectSecrets(text)
		if len(text) > 40000 {
			return nil, fmt.Errorf("summary exceeds 40000 characters")
		}
		var current string
		_ = c.DB.QueryRowContext(ctx, "SELECT summary FROM projects WHERE id=?", id).Scan(&current)
		summary := text
		if action == "append" && strings.TrimSpace(current) != "" {
			summary = strings.TrimRight(current, "\n") + "\n\n" + text
		}
		if c.Brain != nil {
			if e = c.Brain.RecordProjectChange(ctx, id, "summary", "summary", map[string]any{"kind": "summary", "text": summary}, agent); e != nil {
				return nil, e
			}
		}
		if _, e = c.DB.ExecContext(ctx, "UPDATE projects SET summary=?,summary_updated_by=?,summary_updated_at=?,updated_at=? WHERE id=?", summary, agent, projectNow(), projectNow(), id); e != nil {
			return nil, e
		}
		projectActivity(ctx, c.DB, id, agent, "project_summary", action)
		return map[string]any{"project": map[string]string{"id": id, "name": projectName}, "summaryLength": len(summary), "updatedBy": displayAgent(agent)}, nil
	case "project_todo":
		return projectTodo(ctx, c.DB, c.Brain, id, projectName, agent, args)
	case "project_handoff":
		summary, e := stringArg(args, "summary", true)
		if e != nil {
			return nil, e
		}
		summary = redactProjectSecrets(summary)
		if len(summary) > 8000 {
			return nil, fmt.Errorf("summary exceeds 8000 characters")
		}
		done, e := stringArrayArg(args, "done")
		if e != nil {
			return nil, e
		}
		next, e := stringArrayArg(args, "next")
		if e != nil {
			return nil, e
		}
		files, e := stringArrayArg(args, "files")
		if e != nil {
			return nil, e
		}
		add, e := boolArg(args, "addTodos", true)
		if e != nil {
			return nil, e
		}
		idNote := newID()
		now := projectNow()
		encode := func(v []string) string { b, _ := json.Marshal(v); return string(b) }
		if c.Brain != nil {
			if e = c.Brain.RecordProjectChange(ctx, id, "handoff", idNote, map[string]any{"kind": "handoff", "summary": summary, "done": done, "next": next, "files": files, "pinned": false}, agent); e != nil {
				return nil, e
			}
		}
		if _, e = c.DB.ExecContext(ctx, "INSERT INTO project_notes(id,project_id,kind,agent,summary,done,next,files,pinned,created_at,updated_at) VALUES(?,?,'handoff',?,?,?,?,?,0,?,?)", idNote, id, agent, summary, encode(done), encode(next), encode(files), now, now); e != nil {
			return nil, e
		}
		added := []map[string]string{}
		if add {
			for _, title := range next {
				var exists int
				e = c.DB.QueryRowContext(ctx, "SELECT count(*) FROM project_todos WHERE project_id=? AND lower(trim(title))=lower(trim(?)) AND status!='completed'", id, title).Scan(&exists)
				if e != nil {
					return nil, e
				}
				if exists == 0 {
					todo := newID()
					var position int
					if e = c.DB.QueryRowContext(ctx, "SELECT coalesce(max(position),0)+1 FROM project_todos WHERE project_id=?", id).Scan(&position); e != nil {
						return nil, e
					}
					if c.Brain != nil {
						if e = c.Brain.RecordProjectChange(ctx, id, "todo", todo, map[string]any{"kind": "todo", "title": title, "status": "pending", "position": position}, agent); e != nil {
							return nil, e
						}
					}
					_, e = c.DB.ExecContext(ctx, "INSERT INTO project_todos(id,project_id,title,status,position,updated_by,created_at,updated_at) VALUES(?,?,?,'pending',?,?,?,?)", todo, id, title, position, agent, now, now)
					if e != nil {
						return nil, e
					}
					added = append(added, map[string]string{"id": todo, "title": title})
				}
			}
		}
		projectActivity(ctx, c.DB, id, agent, "project_handoff", idNote)
		return map[string]any{"saved": true, "project": projectName, "note": map[string]any{"id": idNote, "summary": summary, "done": done, "next": next, "files": files}, "todosAdded": added}, nil
	case "project_context":
		return projectContext(ctx, c.DB, id, projectName, path)
	default:
		return nil, fmt.Errorf("unsupported project tool %s", name)
	}
}

func searchProjectDB(ctx context.Context, db *sql.DB, project, query string, kinds []string, limit int) (any, error) {
	match := database.FTSQuery(query)
	if match == "" {
		return map[string]any{"items": []any{}}, nil
	}
	if len(kinds) == 0 {
		return map[string]any{"items": []any{}}, nil
	}
	place := strings.TrimSuffix(strings.Repeat("?,", len(kinds)), ",")
	args := []any{match, project}
	for _, k := range kinds {
		args = append(args, k)
	}
	args = append(args, limit)
	rows, err := db.QueryContext(ctx, "SELECT kind,ref,state,title,snippet(project_search,-1,'«','»','…',24),bm25(project_search,0,0,0,0,4.0,1.0) FROM project_search WHERE project_search MATCH ? AND project=? AND kind IN ("+place+") ORDER BY 6 LIMIT ?", args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := []map[string]any{}
	for rows.Next() {
		var kind, id, state, title, snippet string
		var score float64
		if err = rows.Scan(&kind, &id, &state, &title, &snippet, &score); err != nil {
			return nil, err
		}
		items = append(items, map[string]any{"kind": kind, "id": id, "state": state, "title": title, "snippet": snippet, "score": -score})
	}
	return map[string]any{"items": items}, rows.Err()
}
func projectTodo(ctx context.Context, db *sql.DB, recorder ProjectChangeRecorder, id, name, agent string, args map[string]any) (any, error) {
	action, e := stringArg(args, "action", true)
	if e != nil {
		return nil, e
	}
	todoID, _ := stringArg(args, "id", false)
	title, _ := stringArg(args, "title", false)
	status, _ := stringArg(args, "status", false)
	now := projectNow()
	switch action {
	case "add":
		title = redactProjectSecrets(title)
		if strings.TrimSpace(title) == "" || len(title) > 500 {
			return nil, fmt.Errorf("title is required and must be at most 500 characters")
		}
		if status == "" {
			status = "pending"
		}
		todoID = newID()
		var position int
		if e = db.QueryRowContext(ctx, "SELECT coalesce(max(position),0)+1 FROM project_todos WHERE project_id=?", id).Scan(&position); e != nil {
			return nil, e
		}
		if recorder != nil {
			if e = recorder.RecordProjectChange(ctx, id, "todo", todoID, map[string]any{"kind": "todo", "title": title, "status": status, "position": position}, agent); e != nil {
				return nil, e
			}
		}
		_, e = db.ExecContext(ctx, "INSERT INTO project_todos(id,project_id,title,status,position,updated_by,created_at,updated_at) VALUES(?,?,?,?,?,?,?,?)", todoID, id, title, status, position, agent, now, now)
	case "update":
		if todoID == "" {
			return nil, fmt.Errorf("id is required for update")
		}
		var currentTitle, currentStatus string
		var position int
		if e = db.QueryRowContext(ctx, "SELECT title,status,position FROM project_todos WHERE id=? AND project_id=?", todoID, id).Scan(&currentTitle, &currentStatus, &position); e != nil {
			if e == sql.ErrNoRows {
				return nil, fmt.Errorf("todo not found")
			}
			return nil, e
		}
		if title == "" && status == "" {
			return nil, fmt.Errorf("title or status is required for update")
		}
		if title != "" {
			currentTitle = redactProjectSecrets(title)
		}
		if status != "" {
			currentStatus = status
		}
		if recorder != nil {
			if e = recorder.RecordProjectChange(ctx, id, "todo", todoID, map[string]any{"kind": "todo", "title": currentTitle, "status": currentStatus, "position": position}, agent); e != nil {
				return nil, e
			}
		}
		_, e = db.ExecContext(ctx, "UPDATE project_todos SET title=?,status=?,updated_by=?,updated_at=? WHERE id=? AND project_id=?", currentTitle, currentStatus, agent, now, todoID, id)
	case "remove":
		if todoID == "" {
			return nil, fmt.Errorf("id is required for remove")
		}
		var exists int
		if e = db.QueryRowContext(ctx, "SELECT count(*) FROM project_todos WHERE id=? AND project_id=?", todoID, id).Scan(&exists); e != nil {
			return nil, e
		}
		if exists == 0 {
			return nil, fmt.Errorf("todo not found")
		}
		if recorder != nil {
			if e = recorder.RecordProjectChange(ctx, id, "todo", todoID, json.RawMessage("null"), agent); e != nil {
				return nil, e
			}
		}
		_, e = db.ExecContext(ctx, "DELETE FROM project_todos WHERE id=? AND project_id=?", todoID, id)
	case "list":
	default:
		return nil, fmt.Errorf("invalid todo action")
	}
	if e != nil {
		return nil, e
	}
	rows, e := db.QueryContext(ctx, "SELECT id,title,status,coalesce(updated_by,'') FROM project_todos WHERE project_id=? ORDER BY position,created_at", id)
	if e != nil {
		return nil, e
	}
	defer rows.Close()
	items := []map[string]string{}
	for rows.Next() {
		var i, t, s, u string
		if e = rows.Scan(&i, &t, &s, &u); e != nil {
			return nil, e
		}
		items = append(items, map[string]string{"id": i, "title": t, "status": s, "updatedBy": displayAgent(u)})
	}
	projectActivity(ctx, db, id, agent, "project_todo", action)
	return map[string]any{"project": name, "items": items}, rows.Err()
}
func projectContext(ctx context.Context, db *sql.DB, id, name, path string) (any, error) {
	var root, summary, lastAgent, lastActive string
	err := db.QueryRowContext(ctx, "SELECT root,summary,coalesce(last_agent,''),coalesce(last_active_at,'') FROM projects WHERE id=?", id).Scan(&root, &summary, &lastAgent, &lastActive)
	if err != nil {
		return nil, err
	}
	todos := []map[string]string{}
	rows, err := db.QueryContext(ctx, "SELECT id,title,status,coalesce(updated_by,'') FROM project_todos WHERE project_id=? AND status!='completed' ORDER BY position", id)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var i, t, s, u string
		if err = rows.Scan(&i, &t, &s, &u); err != nil {
			rows.Close()
			return nil, err
		}
		todos = append(todos, map[string]string{"id": i, "title": t, "status": s, "updatedBy": displayAgent(u)})
	}
	rows.Close()
	notes := []map[string]any{}
	rows, err = db.QueryContext(ctx, "SELECT id,kind,agent,summary,done,next,files,pinned,created_at FROM project_notes WHERE project_id=? ORDER BY created_at DESC LIMIT 8", id)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var i, k, a, s, d, n, f, at string
		var pin int
		if err = rows.Scan(&i, &k, &a, &s, &d, &n, &f, &pin, &at); err != nil {
			rows.Close()
			return nil, err
		}
		notes = append(notes, map[string]any{"id": i, "kind": k, "agent": displayAgent(a), "summary": s, "done": json.RawMessage(d), "next": json.RawMessage(n), "files": json.RawMessage(f), "pinned": pin != 0, "createdAt": at})
	}
	rows.Close()
	activity := []map[string]string{}
	rows, err = db.QueryContext(ctx, "SELECT agent,action,detail,created_at FROM project_activity WHERE project_id=? ORDER BY created_at DESC LIMIT 15", id)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var a, act, d, at string
		if err = rows.Scan(&a, &act, &d, &at); err != nil {
			rows.Close()
			return nil, err
		}
		activity = append(activity, map[string]string{"agent": displayAgent(a), "action": act, "detail": d, "at": at})
	}
	rows.Close()
	docs := []map[string]string{}
	for _, file := range []string{"AGENTS.md", "CLAUDE.md"} {
		data, e := os.ReadFile(filepath.Join(root, file))
		if e == nil {
			docs = append(docs, map[string]string{"name": file, "content": string(data)})
		}
	}
	return map[string]any{"project": map[string]string{"id": id, "name": name, "root": root, "lastAgent": displayAgent(lastAgent), "lastActiveAt": lastActive}, "summary": map[string]string{"text": summary}, "repoDocs": docs, "handoffs": notes, "openTodos": todos, "recentActivity": activity}, nil
}
