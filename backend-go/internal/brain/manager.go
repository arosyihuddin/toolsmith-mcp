package brain

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/arosyihuddin/toolsmith-mcp/backend-go/internal/database"
	"github.com/arosyihuddin/toolsmith-mcp/backend-go/internal/events"
	"github.com/google/uuid"
)

const pageSize = 8
const maxBody = 2 << 20

var categories = map[string]bool{"summary": true, "handoff": true, "todo": true, "decision": true, "knowledge": true}
var unsafePatterns = []*regexp.Regexp{
	regexp.MustCompile(`(?i)\b(Bearer|Basic)\s+[A-Za-z0-9._~+/=-]{8,}`),
	regexp.MustCompile(`(?i)\b((?:api[_-]?)?(?:key|token|secret|password|passwd|pwd)s?\s*[=:]\s*)(?:"[^"]{4,}"|'[^']{4,}'|[^\s"']{4,})`),
	regexp.MustCompile(`\b(gh[pousr]_|sk-|xox[abp]-|AKIA)[A-Za-z0-9_-]{8,}`),
	regexp.MustCompile(`-----BEGIN .*PRIVATE KEY`),
	regexp.MustCompile(`://[^\s/:@]+:[^\s/@]+@`),
	regexp.MustCompile(`\b[a-f0-9]{48,}\b`),
}

type Manager struct {
	db        *sql.DB
	bus       *events.Bus
	syncMu    sync.Mutex
	syncLocks map[string]*sync.Mutex
}
type Link struct {
	Project    string         `json:"project"`
	Brain      string         `json:"brain"`
	Replica    string         `json:"replica"`
	Mode       string         `json:"mode"`
	Categories []string       `json:"categories"`
	Endpoint   string         `json:"endpoint,omitempty"`
	Credential string         `json:"-"`
	Cursor     int64          `json:"cursor"`
	Checkpoint sql.NullString `json:"-"`
	PullOnly   bool           `json:"pullOnly"`
	State      string         `json:"state"`
	Synced     sql.NullString `json:"-"`
}
type Change struct {
	Revision string          `json:"revision"`
	Origin   string          `json:"origin"`
	Author   string          `json:"author"`
	At       string          `json:"at"`
	Parents  []string        `json:"parents"`
	Kind     string          `json:"kind"`
	ID       string          `json:"id"`
	Value    json.RawMessage `json:"value"`
}
type Entry struct {
	Seq   int64  `json:"seq"`
	Event Change `json:"event"`
}
type page struct {
	Protocol int     `json:"protocol"`
	Brain    string  `json:"brain"`
	Entries  []Entry `json:"entries"`
	More     bool    `json:"more"`
}

func New(db *sql.DB, bus *events.Bus) *Manager {
	if bus == nil {
		bus = events.New()
	}
	return &Manager{db: db, bus: bus, syncLocks: map[string]*sync.Mutex{}}
}

// RecordProjectChange journals a project-tool mutation using the same revision
// and conflict rules as the Console Brain API. The caller owns the projection
// write; this method records the value and wakes the replica watch stream.
func (m *Manager) RecordProjectChange(ctx context.Context, project, kind, id string, value any, author string) error {
	l, err := m.link(project)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	raw, err := json.Marshal(value)
	if err != nil {
		return err
	}
	_, err = m.commit(ctx, project, l, kind, id, raw, author, nil, false)
	if err != nil {
		return err
	}
	if l.Project != "" && l.State != "disconnecting" && allowed(l, kind) {
		m.publish(project, l.Brain, l.Replica, "local")
	}
	return nil
}

func (m *Manager) publish(project, brain, origin, source string) {
	if m.bus != nil {
		m.bus.PublishBrain(events.BrainChange{Project: project, Brain: brain, Origin: origin, Source: source})
	}
}
func (m *Manager) audit(project, action, detail string) {
	_, _ = m.db.Exec(`INSERT INTO project_activity(id,project_id,agent,action,detail,created_at) VALUES(?,?,'Brain',?,?,?)`, uuid.NewString(), project, action, detail, time.Now().UTC().Format(time.RFC3339Nano))
}
func displayBrainAuthor(author string) string {
	if author == "toolsmith-go" {
		return "toolsmith"
	}
	return author
}

func digest(s string) string { h := sha256.Sum256([]byte(s)); return hex.EncodeToString(h[:]) }
func secret() (string, error) {
	b := make([]byte, 32)
	if _, e := rand.Read(b); e != nil {
		return "", e
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}
func validUUID(s string) bool { _, e := uuid.Parse(s); return e == nil }
func jsonResponse(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
func fail(w http.ResponseWriter, status int, msg string) {
	jsonResponse(w, status, map[string]string{"error": msg})
}
func decodeBody(w http.ResponseWriter, r *http.Request, dst any) bool {
	defer r.Body.Close()
	if r.Body == nil {
		return true
	}
	if e := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBody)).Decode(dst); e != nil {
		fail(w, 400, "Input Brain tidak valid")
		return false
	}
	return true
}

// Link returns the current project Brain link for integrations and tests.
func (m *Manager) Link(project string) (Link, error) { return m.link(project) }

// Sync performs one journal exchange for the supplied current link.
func (m *Manager) Sync(ctx context.Context, link Link) (any, error) { return m.sync(ctx, link) }

func (m *Manager) link(project string) (Link, error) {
	var l Link
	var cats string
	e := m.db.QueryRow(`SELECT project,brain,replica,mode,categories,COALESCE(endpoint,''),COALESCE(credential,''),cursor,checkpoint,pull_only,state,synced FROM brain_links WHERE project=?`, project).Scan(&l.Project, &l.Brain, &l.Replica, &l.Mode, &cats, &l.Endpoint, &l.Credential, &l.Cursor, &l.Checkpoint, &l.PullOnly, &l.State, &l.Synced)
	if e != nil {
		return l, e
	}
	if e = json.Unmarshal([]byte(cats), &l.Categories); e != nil {
		return l, e
	}
	return l, nil
}
func allowed(l Link, kind string) bool {
	for _, k := range l.Categories {
		if k == kind {
			return true
		}
	}
	return false
}
func (m *Manager) projectExists(project string) bool {
	var n int
	return m.db.QueryRow("SELECT count(*) FROM projects WHERE id=?", project).Scan(&n) == nil && n == 1
}
func (m *Manager) ServeProject(w http.ResponseWriter, r *http.Request, project, action string) {
	if !m.projectExists(project) {
		fail(w, 404, "Proyek tidak ditemukan")
		return
	}
	if r.Method != http.MethodGet && r.Method != http.MethodPost {
		w.Header().Set("Allow", "GET, POST")
		fail(w, 405, "Metode ditolak")
		return
	}
	if r.Method == http.MethodGet {
		m.readProject(w, r, project, action)
		return
	}
	body := map[string]json.RawMessage{}
	if !decodeBody(w, r, &body) {
		return
	}
	m.writeProject(w, r, project, action, body)
}
func rawString(body map[string]json.RawMessage, key string) string {
	var s string
	_ = json.Unmarshal(body[key], &s)
	return s
}
func rawBool(body map[string]json.RawMessage, key string) bool {
	var b bool
	_ = json.Unmarshal(body[key], &b)
	return b
}
func rawStrings(body map[string]json.RawMessage, key string) []string {
	var v []string
	_ = json.Unmarshal(body[key], &v)
	return v
}
func normalizeKinds(in []string) ([]string, error) {
	seen := map[string]bool{}
	out := []string{}
	for _, k := range in {
		if !categories[k] {
			return nil, fmt.Errorf("Kategori Brain tidak valid")
		}
		if !seen[k] {
			seen[k] = true
			out = append(out, k)
		}
	}
	if len(out) == 0 || len(out) > 5 {
		return nil, fmt.Errorf("Pilih 1 sampai 5 kategori")
	}
	return out, nil
}
func (m *Manager) readProject(w http.ResponseWriter, r *http.Request, project, action string) {
	l, linkErr := m.link(project)
	switch action {
	case "review":
		// Review references that point outside this project's root before sharing.
		var root string
		_ = m.db.QueryRow("SELECT root FROM projects WHERE id=?", project).Scan(&root)
		notes := []string{}
		activity := []map[string]any{}
		rows, err := m.db.Query("SELECT id,files FROM project_notes WHERE project_id=?", project)
		if err == nil {
			defer rows.Close()
			for rows.Next() {
				var id, raw string
				var paths []string
				if rows.Scan(&id, &raw) == nil && json.Unmarshal([]byte(raw), &paths) == nil {
					for _, path := range paths {
						if filepath.IsAbs(path) && root != "" && !withinRoot(root, path) {
							notes = append(notes, id)
							break
						}
					}
				}
			}
		}
		activityRows, activityErr := m.db.Query("SELECT agent,action,detail,path,created_at FROM project_activity WHERE project_id=? AND path IS NOT NULL ORDER BY created_at DESC LIMIT 100", project)
		if activityErr == nil {
			defer activityRows.Close()
			for activityRows.Next() {
				var agent, action, detail, path, created string
				if activityRows.Scan(&agent, &action, &detail, &path, &created) == nil && filepath.IsAbs(path) && root != "" && !withinRoot(root, path) {
					activity = append(activity, map[string]any{"agent": displayBrainAuthor(agent), "action": action, "detail": detail, "path": path, "createdAt": created})
				}
			}
		}
		jsonResponse(w, 200, map[string]any{"root": root, "notes": notes, "activity": activity})
	case "status":
		pending, conflicts := 0, 0
		if linkErr == nil {
			_ = m.db.QueryRow("SELECT count(*) FROM brain_events WHERE project=? AND brain=? AND pending=1", project, l.Brain).Scan(&pending)
			conflicts, _ = m.conflictCount(l)
		}
		if linkErr != nil {
			jsonResponse(w, 200, map[string]any{"protocol": 1, "mode": "local", "pending": 0, "conflicts": 0})
		} else {
			jsonResponse(w, 200, map[string]any{"protocol": 1, "mode": l.Mode, "project": project, "brain": l.Brain, "replica": l.Replica, "categories": l.Categories, "state": l.State, "cursor": l.Cursor, "synced": nullableSQLString(l.Synced), "pending": pending, "conflicts": conflicts, "pullOnly": l.PullOnly})
		}
	case "history":
		kind := r.URL.Query().Get("kind")
		id := r.URL.Query().Get("id")
		brain := r.URL.Query().Get("archive")
		if brain == "" {
			brain = "local"
			if linkErr == nil && allowed(l, kind) {
				brain = l.Brain
			}
		}
		events, e := m.history(project, brain, kind+":"+id)
		if e != nil {
			fail(w, 500, "Riwayat Brain tidak tersedia")
		} else {
			jsonResponse(w, 200, map[string]any{"events": events})
		}
	case "conflicts":
		items := []any{}
		if linkErr == nil {
			items, _ = m.conflicts(l)
		}
		jsonResponse(w, 200, map[string]any{"items": items})
	case "archives":
		rows, e := m.db.Query(`SELECT brain,count(*) FROM brain_events WHERE project=? AND brain<>? GROUP BY brain`, project, func() string {
			if linkErr == nil {
				return l.Brain
			}
			return ""
		}())
		if e != nil {
			fail(w, 500, "Arsip Brain tidak tersedia")
			return
		}
		defer rows.Close()
		items := []map[string]any{}
		for rows.Next() {
			var b string
			var n int
			if rows.Scan(&b, &n) == nil {
				items = append(items, map[string]any{"brain": b, "total": n})
			}
		}
		jsonResponse(w, 200, map[string]any{"items": items})
	case "peers":
		rows, e := m.db.Query("SELECT replica,revoked FROM brain_peers WHERE project=? AND replica IS NOT NULL", project)
		if e != nil {
			fail(w, 500, "Peer tidak tersedia")
			return
		}
		defer rows.Close()
		items := []map[string]any{}
		for rows.Next() {
			var id string
			var revoked int
			if rows.Scan(&id, &revoked) == nil {
				items = append(items, map[string]any{"replica": id, "revoked": revoked != 0})
			}
		}
		jsonResponse(w, 200, map[string]any{"items": items})
	case "pending":
		items := []map[string]string{}
		if linkErr == nil {
			rows, e := m.db.Query("SELECT item,revision FROM brain_events WHERE project=? AND brain=? AND pending=1 ORDER BY seq", project, l.Brain)
			if e == nil {
				defer rows.Close()
				for rows.Next() {
					var item, rev string
					if rows.Scan(&item, &rev) == nil {
						items = append(items, map[string]string{"item": item, "revision": rev})
					}
				}
			}
		}
		jsonResponse(w, 200, map[string]any{"items": items})
	case "memory":
		query := strings.TrimSpace(r.URL.Query().Get("q"))
		items := []map[string]any{}
		if query == "" {
			rows, e := m.db.QueryContext(r.Context(), `SELECT id,kind,content,revision,author,updated,title,status FROM brain_memory WHERE project=? ORDER BY (status='active') DESC,updated DESC LIMIT 20`, project)
			if e != nil {
				fail(w, 500, "Memory Brain tidak tersedia")
				return
			}
			defer rows.Close()
			for rows.Next() {
				var id, k, c, rev, a, at, title, status string
				if rows.Scan(&id, &k, &c, &rev, &a, &at, &title, &status) == nil {
					items = append(items, map[string]any{"id": id, "kind": k, "content": c, "revision": rev, "author": displayBrainAuthor(a), "updated": at, "title": title, "status": status})
				}
			}
			jsonResponse(w, 200, map[string]any{"items": items})
			return
		}
		match := database.FTSQuery(query)
		if match == "" {
			jsonResponse(w, 200, map[string]any{"items": items})
			return
		}
		rows, e := m.db.QueryContext(r.Context(), `SELECT b.id,b.kind,b.content,b.revision,b.author,b.updated,b.title,b.status, snippet(project_search,5,'«','»','…',24), -bm25(project_search,0,0,0,0,4.0,1.0) FROM project_search JOIN brain_memory b ON b.project=project_search.project AND b.id=project_search.ref WHERE project_search MATCH ? AND project_search.project=? AND project_search.kind IN ('decision','knowledge') ORDER BY bm25(project_search,0,0,0,0,4.0,1.0) LIMIT 20`, match, project)
		if e != nil {
			fail(w, 400, "Kueri pencarian Brain tidak valid")
			return
		}
		defer rows.Close()
		for rows.Next() {
			var id, k, c, rev, a, at, title, status, snippet string
			var score float64
			if rows.Scan(&id, &k, &c, &rev, &a, &at, &title, &status, &snippet, &score) == nil {
				items = append(items, map[string]any{"id": id, "kind": k, "content": c, "revision": rev, "author": displayBrainAuthor(a), "updated": at, "title": title, "status": status, "snippet": snippet, "score": score})
			}
		}
		jsonResponse(w, 200, map[string]any{"items": items})

	default:
		fail(w, 404, "Tidak ditemukan")
	}
}
func (m *Manager) writeProject(w http.ResponseWriter, r *http.Request, project, action string, b map[string]json.RawMessage) {
	l, linkErr := m.link(project)
	switch action {
	case "memory":
		kind := rawString(b, "kind")
		id := rawString(b, "id")
		revision := rawString(b, "revision")
		title := strings.TrimSpace(rawString(b, "title"))
		status := rawString(b, "status")
		if kind != "decision" && kind != "knowledge" {
			fail(w, 400, "kind must be decision or knowledge")
			return
		}
		if (id != "" && !validUUID(id)) || (revision != "" && !validUUID(revision)) || (revision != "" && id == "") {
			fail(w, 400, "ID atau revisi memory tidak valid")
			return
		}
		if linkErr != nil && !errors.Is(linkErr, sql.ErrNoRows) {
			fail(w, http.StatusInternalServerError, "Memory Brain tidak tersedia")
			return
		}
		var existingTitle, existingStatus string
		if id != "" && revision != "" {
			var existingKind string
			if err := m.db.QueryRowContext(r.Context(), "SELECT kind,title,status FROM brain_memory WHERE project=? AND id=?", project, id).Scan(&existingKind, &existingTitle, &existingStatus); err != nil {
				if errors.Is(err, sql.ErrNoRows) {
					fail(w, http.StatusNotFound, "memory entry not found")
				} else {
					fail(w, http.StatusInternalServerError, "Memory Brain tidak tersedia")
				}
				return
			}
			if existingKind != kind {
				fail(w, http.StatusConflict, "memory kind does not match")
				return
			}
		}
		textRaw, hasText := b["text"]
		if !hasText {
			fail(w, 400, "text is required")
			return
		}
		var content *string
		if string(textRaw) != "null" {
			var value string
			if json.Unmarshal(textRaw, &value) != nil || (id == "" && strings.TrimSpace(value) == "") || len(value) > 7600 {
				fail(w, 400, "text is required and must not exceed 7600 characters")
				return
			}
			if strings.HasPrefix(strings.TrimSpace(value), "# ") {
				lines := strings.Split(strings.ReplaceAll(value, "\r\n", "\n"), "\n")
				if title == "" {
					title = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(lines[0]), "# "))
				}
				value = strings.TrimSpace(strings.Join(lines[1:], "\n"))
			}
			if title == "" {
				title = existingTitle
			}
			if title == "" {
				firstLine := strings.SplitN(strings.TrimSpace(value), "\n", 2)[0]
				title = strings.TrimSpace(strings.TrimLeft(firstLine, "#>*- `"))
				if title == "" {
					title = "Tanpa judul"
				}
				if len(title) > 100 {
					title = title[:100]
				}
			}
			if len(title) > 200 || strings.ContainsAny(title, "\r\n") {
				fail(w, 400, "title must be one line and at most 200 characters")
				return
			}
			if status == "" {
				status = existingStatus
			}
			if status == "" {
				status = "active"
			}
			if status != "active" && status != "stale" && status != "superseded" {
				fail(w, 400, "invalid status")
				return
			}
			formatted := "# " + title + "\n"
			if status != "active" {
				formatted += "Status: " + status + "\n"
			}
			formatted += "\n" + strings.TrimSpace(value)
			content = &formatted
		} else if id == "" || revision == "" {
			fail(w, 400, "id and revision are required to delete memory")
			return
		}
		if id == "" {
			id = uuid.NewString()
		} else if revision == "" {
			brainID := "local"
			if linkErr == nil && l.State != "disconnecting" && allowed(l, kind) {
				brainID = l.Brain
			}
			tips, _, err := m.tips(project, brainID, kind+":"+id)
			if err != nil {
				fail(w, http.StatusInternalServerError, "Memory Brain tidak tersedia")
				return
			}
			if len(tips) > 0 {
				fail(w, http.StatusConflict, "memory entry already exists")
				return
			}
		}
		var expected []string
		if revision != "" {
			expected = []string{revision}
		}
		value := json.RawMessage("null")
		if content != nil {
			value = mustJSON(map[string]any{"kind": kind, "text": *content})
		}
		newRevision, err := m.commit(r.Context(), project, l, kind, id, value, "Console", expected, false)
		if err != nil {
			statusCode := http.StatusConflict
			if strings.Contains(err.Error(), "Input Brain") {
				statusCode = http.StatusBadRequest
			}
			fail(w, statusCode, err.Error())
			return
		}
		m.audit(project, "brain_memory", kind+":"+id)
		if linkErr == nil && l.State != "disconnecting" && allowed(l, kind) {
			m.publish(project, l.Brain, l.Replica, "local")
		}
		jsonResponse(w, http.StatusOK, map[string]string{"id": id, "revision": newRevision})
	case "preview":
		kinds, e := normalizeKinds(rawStrings(b, "categories"))
		if e != nil {
			fail(w, 400, e.Error())
			return
		}
		jsonResponse(w, 200, map[string]any{"local": map[string]any{"counts": m.inventory(project, kinds), "blocked": []string{}}})
	case "hub":
		if !rawBool(b, "confirm") {
			fail(w, 400, "Konfirmasi hub diperlukan")
			return
		}
		kinds, e := normalizeKinds(rawStrings(b, "categories"))
		if e != nil {
			fail(w, 400, e.Error())
			return
		}
		brain, replica := uuid.NewString(), uuid.NewString()
		tx, e := m.db.BeginTx(r.Context(), nil)
		if e != nil {
			fail(w, 500, "Brain gagal dibuat")
			return
		}
		defer tx.Rollback()
		if _, e = tx.Exec("UPDATE brain_events SET brain=?,pending=0 WHERE project=? AND brain=?", uuid.NewString(), project, brain); e != nil {
			fail(w, 500, "Journal gagal diarsipkan")
			return
		}
		_, e = tx.Exec(`INSERT INTO brain_links(project,brain,replica,mode,categories,state) VALUES(?,?,?,'hub',?,'ready')`, project, brain, replica, mustJSON(kinds))
		if e != nil {
			fail(w, 409, "Proyek sudah terhubung")
			return
		}
		if e = tx.Commit(); e != nil {
			fail(w, 500, "Brain gagal dibuat")
			return
		}
		if err := m.seedSnapshot(project, brain, replica, kinds); err != nil {
			_, _ = m.db.Exec("DELETE FROM brain_links WHERE project=?", project)
			fail(w, 500, "Snapshot Brain gagal dibuat")
			return
		}
		m.audit(project, "brain_link", brain)
		m.publish(project, brain, replica, "local")
		jsonResponse(w, 200, map[string]any{"protocol": 1, "mode": "hub", "project": project, "brain": brain, "replica": replica, "categories": kinds, "state": "ready", "pending": 0, "conflicts": 0})
	case "invite":
		if linkErr != nil || l.Mode != "hub" {
			fail(w, 409, "Khusus hub")
			return
		}
		inv, e := secret()
		if e != nil {
			fail(w, 500, "Undangan gagal dibuat")
			return
		}
		expires := time.Now().Add(10 * time.Minute).UnixMilli()
		_, e = m.db.Exec("DELETE FROM brain_peers WHERE expires IS NOT NULL AND expires<=?", time.Now().UnixMilli())
		if e == nil {
			_, e = m.db.Exec("INSERT INTO brain_peers(digest,project,expires) VALUES(?,?,?)", digest(inv), project, expires)
		}
		if e != nil {
			fail(w, 500, "Undangan gagal dibuat")
			return
		}
		m.audit(project, "brain_invite", "")
		jsonResponse(w, 200, map[string]any{"brain": l.Brain, "invitation": inv, "expires": expires})
	case "join":
		var input struct {
			Endpoint   string   `json:"endpoint"`
			Brain      string   `json:"brain"`
			Invitation string   `json:"invitation"`
			Categories []string `json:"categories"`
			PullOnly   bool     `json:"pullOnly"`
			Confirm    bool     `json:"confirm"`
		}
		if json.Unmarshal(mustJSON(b), &input) != nil || !input.Confirm || !validUUID(input.Brain) || len(input.Invitation) != 43 {
			fail(w, 400, "Input pairing tidak valid")
			return
		}
		kinds, e := normalizeKinds(input.Categories)
		if e != nil {
			fail(w, 400, e.Error())
			return
		}
		if linkErr == nil {
			fail(w, 409, "Proyek sudah terhubung")
			return
		}
		if !validEndpoint(input.Endpoint) {
			fail(w, 400, "URL hub tidak valid")
			return
		}
		credential, e := secret()
		if e != nil {
			fail(w, 500, "Pairing gagal")
			return
		}
		replica := uuid.NewString()
		preview, e := remote(input.Endpoint, "preview", input.Invitation, map[string]any{"brain": input.Brain})
		if e != nil {
			fail(w, 502, "Hub tidak terjangkau atau menolak undangan")
			return
		}
		var pv struct {
			Brain      string   `json:"brain"`
			Categories []string `json:"categories"`
		}
		_ = json.Unmarshal(preview, &pv)
		hubKinds, kindsErr := normalizeKinds(pv.Categories)
		if pv.Brain != input.Brain || kindsErr != nil || !sameStrings(hubKinds, kinds) {
			fail(w, 409, "Periksa pilihan kategori")
			return
		}
		// The hub owns the canonical category order. Keep that order for the
		// join request because older TypeScript hubs compare the JSON array
		// exactly, even though category selection itself is an unordered set.
		kinds = hubKinds
		joined, e := remote(input.Endpoint, "join", input.Invitation, map[string]any{"brain": input.Brain, "replica": replica, "credential": credential, "categories": kinds, "pullOnly": input.PullOnly})
		if e != nil {
			fail(w, 502, "Hub menolak pairing")
			return
		}
		var ack struct {
			Brain    string `json:"brain"`
			Protocol int    `json:"protocol"`
		}
		_ = json.Unmarshal(joined, &ack)
		if ack.Brain != input.Brain || ack.Protocol != 1 {
			fail(w, 502, "Respons pairing hub tidak valid")
			return
		}
		// Everything already in this Brain journal predates the new pairing.
		// Treat it as local baseline, including pending snapshot revisions left
		// behind by an older seedSnapshot-based pairing. Keep the events intact
		// for ancestry/idempotency, but do not export them as post-pair edits.
		tx, txErr := m.db.BeginTx(r.Context(), nil)
		if txErr == nil {
			_, txErr = tx.Exec("UPDATE brain_events SET pending=0 WHERE project=? AND brain=? AND pending=1", project, input.Brain)
		}
		if txErr == nil {
			_, txErr = tx.Exec(`INSERT INTO brain_links(project,brain,replica,mode,categories,endpoint,credential,cursor,pull_only,state) VALUES(?,?,?,'replica',?,?,?,0,?,'pending')`, project, input.Brain, replica, mustJSON(kinds), input.Endpoint, credential, boolInt(input.PullOnly))
		}
		if txErr == nil {
			txErr = tx.Commit()
		} else if tx != nil {
			_ = tx.Rollback()
		}
		if txErr != nil {
			_, _ = remote(input.Endpoint, "leave", credential, map[string]any{"brain": input.Brain, "replica": replica})
			fail(w, 409, "Brain sudah aktif atau proyek sudah terhubung")
			return
		}
		m.audit(project, "brain_join", replica)
		m.publish(project, input.Brain, replica, "local")
		link, _ := m.link(project)
		state := "pending"
		if _, syncErr := m.sync(r.Context(), link); syncErr != nil {
			state = "offline"
		} else if current, linkErr := m.link(project); linkErr == nil {
			state = current.State
		}
		jsonResponse(w, 200, map[string]any{"protocol": 1, "mode": "replica", "project": project, "brain": input.Brain, "replica": replica, "categories": kinds, "state": state, "pending": 0, "conflicts": 0})
	case "resolve":
		if linkErr != nil {
			fail(w, 409, "Brain belum terhubung")
			return
		}
		var input struct {
			Kind    string          `json:"kind"`
			ID      string          `json:"id"`
			Parents []string        `json:"parents"`
			Value   json.RawMessage `json:"value"`
		}
		if json.Unmarshal(mustJSON(b), &input) != nil || !categories[input.Kind] || len(input.Parents) < 2 || !validUUID(input.ID) && input.ID != "summary" {
			fail(w, 400, "Input resolusi tidak valid")
			return
		}
		if !allowed(l, input.Kind) {
			fail(w, 403, "Kategori tidak diizinkan")
			return
		}
		rev, e := m.commit(r.Context(), project, l, input.Kind, input.ID, input.Value, "Console", input.Parents, true)
		if e != nil {
			fail(w, 409, e.Error())
			return
		}
		m.audit(project, "brain_resolve", l.Replica)
		m.publish(project, l.Brain, l.Replica, "local")
		jsonResponse(w, 200, map[string]any{"revision": rev})
	case "recover":
		if linkErr != nil || l.Mode != "replica" || !rawBool(b, "confirm") {
			fail(w, 409, "Replika tidak dapat dipulihkan")
			return
		}
		result, e := m.recover(r.Context(), l)
		if e != nil {
			fail(w, 503, "Hub tidak terjangkau atau pemulihan gagal")
			return
		}
		jsonResponse(w, 200, result)
	case "revoke":
		if linkErr != nil || l.Mode != "hub" {
			fail(w, 409, "Khusus hub")
			return
		}
		replica := rawString(b, "replica")
		if !validUUID(replica) {
			fail(w, 400, "ID replika tidak valid")
			return
		}
		result, e := m.db.Exec("UPDATE brain_peers SET revoked=1 WHERE project=? AND replica=? AND revoked=0", project, replica)
		if e != nil {
			fail(w, 500, "Akses replika gagal dicabut")
			return
		}
		count, _ := result.RowsAffected()
		if count == 0 {
			fail(w, 404, "Replika tidak ditemukan")
			return
		}
		m.audit(project, "brain_revoke", replica)
		if m.bus != nil {
			m.bus.PublishPeerRevoked(replica)
		}
		jsonResponse(w, 200, map[string]bool{"ok": true})
	case "retry":
		if linkErr != nil || l.Mode != "replica" {
			fail(w, 409, "Replika tidak aktif")
			return
		}
		status, e := m.sync(r.Context(), l)
		if e != nil {
			fail(w, 503, "Hub tidak terjangkau atau sinkronisasi gagal")
			return
		}
		jsonResponse(w, 200, status)
	case "disconnect":
		if linkErr != nil {
			fail(w, 409, "Brain belum terhubung")
			return
		}
		conf, e := m.conflictCount(l)
		if e != nil || conf > 0 {
			fail(w, 409, "Selesaikan konflik sebelum memutuskan tautan")
			return
		}
		var pending int
		_ = m.db.QueryRow("SELECT count(*) FROM brain_events WHERE project=? AND brain=? AND pending=1", project, l.Brain).Scan(&pending)
		if pending > 0 && !rawBool(b, "keepPending") {
			fail(w, 409, "Konfirmasi simpan perubahan tertunda secara lokal")
			return
		}
		if l.Mode == "hub" {
			_, e = m.db.Exec("DELETE FROM brain_links WHERE project=?", project)
		} else {
			_, e = m.db.Exec("UPDATE brain_links SET state='disconnecting' WHERE project=?", project)
			if e == nil {
				_, e = remote(l.Endpoint, "leave", l.Credential, map[string]any{"brain": l.Brain, "replica": l.Replica})
				if e == nil {
					_, e = m.db.Exec("DELETE FROM brain_links WHERE project=?", project)
				}
			}
		}
		if e != nil {
			fail(w, 503, "Pemutusan Brain belum selesai")
			return
		}
		m.audit(project, "brain_disconnect", l.Replica)
		jsonResponse(w, 200, map[string]any{"protocol": 1, "mode": "local", "pending": pending, "conflicts": 0})
	default:
		fail(w, 404, "Tidak ditemukan")
	}
}
func (m *Manager) seedSnapshot(project, brainID, replica string, kinds []string) error {
	l, err := m.link(project)
	if err != nil {
		return err
	}
	if l.Brain != brainID || l.Replica != replica {
		return errors.New("Brain link changed")
	}
	add := func(kind, id string, value any) error {
		raw := mustJSON(value)
		_, e := m.commit(context.Background(), project, l, kind, id, raw, "Console", nil, false)
		return e
	}
	for _, kind := range kinds {
		switch kind {
		case "summary":
			var summary string
			if err = m.db.QueryRow("SELECT summary FROM projects WHERE id=?", project).Scan(&summary); err != nil {
				return err
			}
			if strings.TrimSpace(summary) != "" {
				if err = add("summary", "summary", map[string]any{"kind": "summary", "text": summary}); err != nil {
					return err
				}
			}
		case "todo":
			rows, e := m.db.Query("SELECT id,title,status,position FROM project_todos WHERE project_id=? ORDER BY position,created_at", project)
			if e != nil {
				return e
			}
			type item struct {
				id, title, status string
				position          int
			}
			all := []item{}
			for rows.Next() {
				var v item
				if e = rows.Scan(&v.id, &v.title, &v.status, &v.position); e != nil {
					rows.Close()
					return e
				}
				all = append(all, v)
			}
			e = rows.Err()
			rows.Close()
			if e != nil {
				return e
			}
			for _, v := range all {
				if e = add("todo", v.id, map[string]any{"kind": "todo", "title": v.title, "status": v.status, "position": v.position}); e != nil {
					return e
				}
			}
		case "handoff":
			rows, e := m.db.Query("SELECT id,summary,done,next,files,pinned FROM project_notes WHERE project_id=? AND kind='handoff' ORDER BY created_at", project)
			if e != nil {
				return e
			}
			type item struct {
				id, summary, done, next, files string
				pinned                         int
			}
			all := []item{}
			for rows.Next() {
				var v item
				if e = rows.Scan(&v.id, &v.summary, &v.done, &v.next, &v.files, &v.pinned); e != nil {
					rows.Close()
					return e
				}
				all = append(all, v)
			}
			e = rows.Err()
			rows.Close()
			if e != nil {
				return e
			}
			for _, v := range all {
				var done, next, files []string
				_ = json.Unmarshal([]byte(v.done), &done)
				_ = json.Unmarshal([]byte(v.next), &next)
				_ = json.Unmarshal([]byte(v.files), &files)
				if e = add("handoff", v.id, map[string]any{"kind": "handoff", "summary": v.summary, "done": done, "next": next, "files": files, "pinned": v.pinned != 0}); e != nil {
					return e
				}
			}
		case "decision", "knowledge":
			rows, e := m.db.Query("SELECT id,content FROM brain_memory WHERE project=? AND kind=? ORDER BY updated", project, kind)
			if e != nil {
				return e
			}
			type item struct{ id, content string }
			all := []item{}
			for rows.Next() {
				var v item
				if e = rows.Scan(&v.id, &v.content); e != nil {
					rows.Close()
					return e
				}
				all = append(all, v)
			}
			e = rows.Err()
			rows.Close()
			if e != nil {
				return e
			}
			for _, v := range all {
				if e = add(kind, v.id, map[string]any{"kind": kind, "text": v.content}); e != nil {
					return e
				}
			}
		}
	}
	return nil
}

func mustJSON(v any) []byte { b, _ := json.Marshal(v); return b }
func sameStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	aa := append([]string{}, a...)
	bb := append([]string{}, b...)
	for i := range aa {
		for j := i + 1; j < len(aa); j++ {
			if aa[j] < aa[i] {
				aa[i], aa[j] = aa[j], aa[i]
			}
		}
	}
	for i := range bb {
		for j := i + 1; j < len(bb); j++ {
			if bb[j] < bb[i] {
				bb[i], bb[j] = bb[j], bb[i]
			}
		}
	}
	for i := range aa {
		if aa[i] != bb[i] {
			return false
		}
	}
	return true
}
func validEndpoint(raw string) bool {
	u, e := url.Parse(raw)
	if e != nil || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || u.Path != "" {
		return false
	}
	if u.Scheme == "https" {
		return true
	}
	if u.Scheme != "http" {
		return false
	}
	host := u.Hostname()
	ip := net.ParseIP(host)
	if ip == nil {
		return strings.EqualFold(host, "localhost")
	}
	return ip.IsLoopback() || ip.IsPrivate() || (ip.To4() != nil && ip.To4()[0] == 100 && ip.To4()[1] >= 64 && ip.To4()[1] <= 127)
}

type hubStatusError struct{ status int }

func (e *hubStatusError) Error() string { return fmt.Sprintf("hub status %d", e.status) }

func remote(endpoint, action, key string, body map[string]any) (json.RawMessage, error) {
	if !validEndpoint(endpoint) {
		return nil, errors.New("invalid endpoint")
	}
	raw := mustJSON(merge(body, map[string]any{"protocol": 1}))
	req, e := http.NewRequest(http.MethodPost, strings.TrimRight(endpoint, "/")+"/brain/v1/"+action, bytes.NewReader(raw))
	if e != nil {
		return nil, e
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+key)
	client := &http.Client{Timeout: 10 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	res, e := client.Do(req)
	if e != nil {
		return nil, e
	}
	defer res.Body.Close()
	data, e := io.ReadAll(io.LimitReader(res.Body, maxBody+1))
	if e != nil {
		return nil, e
	}
	if len(data) > maxBody {
		return nil, errors.New("response too large")
	}
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		return nil, &hubStatusError{status: res.StatusCode}
	}
	return data, nil
}
func merge(a, b map[string]any) map[string]any {
	o := map[string]any{}
	for k, v := range a {
		o[k] = v
	}
	for k, v := range b {
		o[k] = v
	}
	return o
}
func (m *Manager) ServeHub(w http.ResponseWriter, r *http.Request, action string) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", "POST")
		fail(w, 405, "Metode ditolak")
		return
	}
	var in map[string]json.RawMessage
	if !decodeBody(w, r, &in) {
		return
	}
	key := strings.TrimSpace(strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "))
	if len(key) != 43 {
		fail(w, 403, "Akses ditolak")
		return
	}
	var project string
	var replica sql.NullString
	var expires sql.NullInt64
	var brain, mode string
	var pullOnly bool
	e := m.db.QueryRow(`SELECT p.project,p.replica,p.expires,l.brain,l.mode,p.pull_only FROM brain_peers p JOIN brain_links l ON l.project=p.project WHERE p.digest=? AND p.revoked=0`, digest(key)).Scan(&project, &replica, &expires, &brain, &mode, &pullOnly)
	if e != nil || expires.Valid && expires.Int64 <= time.Now().UnixMilli() || mode != "hub" {
		fail(w, 403, "Akses ditolak")
		return
	}
	var target string
	_ = json.Unmarshal(in["brain"], &target)
	if target != brain {
		fail(w, 403, "Akses ditolak")
		return
	}
	var protocol int
	_ = json.Unmarshal(in["protocol"], &protocol)
	if protocol != 1 {
		fail(w, 426, "Versi protokol berbeda")
		return
	}
	l, e := m.link(project)
	if e != nil {
		fail(w, 403, "Akses ditolak")
		return
	}
	switch action {
	case "preview":
		if replica.Valid {
			fail(w, 403, "Undangan tidak berlaku")
			return
		}
		jsonResponse(w, 200, map[string]any{"protocol": 1, "brain": brain, "replica": l.Replica, "categories": l.Categories, "counts": m.inventory(project, l.Categories)})
	case "join":
		if replica.Valid {
			fail(w, 403, "Undangan tidak berlaku")
			return
		}
		var input struct {
			Replica    string   `json:"replica"`
			Credential string   `json:"credential"`
			Categories []string `json:"categories"`
			PullOnly   bool     `json:"pullOnly"`
		}
		_ = json.Unmarshal(mustJSON(in), &input)
		if !validUUID(input.Replica) || len(input.Credential) != 43 || !sameStrings(input.Categories, l.Categories) || input.Credential == key {
			fail(w, 400, "Input pairing tidak valid")
			return
		}
		var count int
		_ = m.db.QueryRow("SELECT count(*) FROM brain_peers WHERE replica=?", input.Replica).Scan(&count)
		if count > 0 || input.Replica == l.Replica {
			fail(w, 409, "Replika sudah terdaftar")
			return
		}
		_, e = m.db.Exec("UPDATE brain_peers SET digest=?,replica=?,expires=NULL,pull_only=? WHERE digest=?", digest(input.Credential), input.Replica, boolInt(input.PullOnly), digest(key))
		if e != nil {
			fail(w, 500, "Pairing gagal")
			return
		}
		jsonResponse(w, 200, map[string]any{"protocol": 1, "brain": brain})
	case "leave":
		if !replica.Valid {
			fail(w, 403, "Akses ditolak")
			return
		}
		var rid string
		_ = json.Unmarshal(in["replica"], &rid)
		if rid != replica.String {
			fail(w, 403, "Akses ditolak")
			return
		}
		_, _ = m.db.Exec("UPDATE brain_peers SET revoked=1 WHERE digest=?", digest(key))
		m.audit(project, "brain_leave", rid)
		if m.bus != nil {
			m.bus.PublishPeerRevoked(rid)
		}
		jsonResponse(w, 200, map[string]bool{"ok": true})
	case "exchange":
		if !replica.Valid {
			fail(w, 403, "Akses ditolak")
			return
		}
		var input struct {
			Replica    string   `json:"replica"`
			Cursor     int64    `json:"cursor"`
			Checkpoint *string  `json:"checkpoint"`
			Changes    []Change `json:"changes"`
		}
		if json.Unmarshal(mustJSON(in), &input) != nil || input.Replica != replica.String || len(input.Changes) > pageSize {
			fail(w, 400, "Input journal tidak valid")
			return
		}
		if input.Cursor > 0 {
			var n int
			e = m.db.QueryRow("SELECT count(*) FROM brain_events WHERE project=? AND brain=? AND seq=? AND revision=?", project, brain, input.Cursor, nullable(input.Checkpoint)).Scan(&n)
			if e != nil || n == 0 {
				fail(w, 412, "Posisi baca berubah")
				return
			}
		}
		if pullOnly && len(input.Changes) > 0 {
			fail(w, 403, "Replika hanya diizinkan menerima perubahan dari hub")
			return
		}
		for _, ev := range input.Changes {
			if ev.Origin != replica.String || !allowed(l, ev.Kind) || unsafe(ev.Author) || unsafe(string(ev.Value)) {
				fail(w, 422, "Perubahan ditolak")
				return
			}
			if e = m.append(project, brain, ev, false, true); e != nil {
				fail(w, 409, e.Error())
				return
			}
		}
		out, e := m.journalPage(l, input.Cursor, false)
		if e != nil {
			fail(w, 500, "Journal tidak tersedia")
			return
		}
		if len(input.Changes) > 0 {
			m.audit(project, "brain_receive", replica.String)
			m.publish(project, brain, replica.String, "remote")
		}
		jsonResponse(w, 200, out)
	default:
		fail(w, 404, "Tidak ditemukan")
	}
}
func nullableSQLString(s sql.NullString) any {
	if !s.Valid {
		return nil
	}
	return s.String
}

func nullable(s *string) any {
	if s == nil {
		return nil
	}
	return *s
}
func unsafe(s string) bool {
	for _, pattern := range unsafePatterns {
		if pattern.MatchString(s) {
			return true
		}
	}
	return strings.Contains(s, "••••")
}
func (m *Manager) inventory(project string, kinds []string) map[string]int {
	out := map[string]int{}
	for _, k := range kinds {
		var n int
		switch k {
		case "summary":
			_ = m.db.QueryRow("SELECT count(*) FROM projects WHERE id=? AND summary<>''", project).Scan(&n)
		case "todo":
			_ = m.db.QueryRow("SELECT count(*) FROM project_todos WHERE project_id=?", project).Scan(&n)
		case "handoff":
			_ = m.db.QueryRow("SELECT count(*) FROM project_notes WHERE project_id=? AND kind='handoff'", project).Scan(&n)
		default:
			_ = m.db.QueryRow("SELECT count(*) FROM brain_memory WHERE project=? AND kind=?", project, k).Scan(&n)
		}
		out[k] = n
	}
	return out
}
func (m *Manager) history(project, brain, item string) ([]Change, error) {
	rows, e := m.db.Query("SELECT payload FROM brain_events WHERE project=? AND brain=? AND item=? ORDER BY seq", project, brain, item)
	if e != nil {
		return nil, e
	}
	defer rows.Close()
	out := []Change{}
	for rows.Next() {
		var raw string
		var ev Change
		if e = rows.Scan(&raw); e != nil {
			return nil, e
		}
		if e = json.Unmarshal([]byte(raw), &ev); e != nil {
			return nil, e
		}
		out = append(out, ev)
	}
	return out, rows.Err()
}
func (m *Manager) tips(project, brain, item string) ([]Change, []Change, error) {
	history, e := m.history(project, brain, item)
	if e != nil {
		return nil, nil, e
	}
	parents := map[string]bool{}
	for _, ev := range history {
		for _, p := range ev.Parents {
			parents[p] = true
		}
	}
	tips := []Change{}
	for _, ev := range history {
		if !parents[ev.Revision] {
			tips = append(tips, ev)
		}
	}
	anc := make([]map[string]bool, len(tips))
	byRev := map[string]Change{}
	for _, ev := range history {
		byRev[ev.Revision] = ev
	}
	for i, t := range tips {
		anc[i] = map[string]bool{t.Revision: true}
		for changed := true; changed; {
			changed = false
			for rev := range anc[i] {
				if ev, ok := byRev[rev]; ok {
					for _, p := range ev.Parents {
						if !anc[i][p] {
							anc[i][p] = true
							changed = true
						}
					}
				}
			}
		}
	}
	if len(tips) > 1 {
		same := true
		for _, tip := range tips[1:] {
			if !valuesEqual(tip.Value, tips[0].Value) {
				same = false
				break
			}
		}
		if same {
			sort.Slice(tips, func(i, j int) bool { return tips[i].Revision < tips[j].Revision })
			return tips, []Change{tips[0]}, nil
		}
	}
	var base []Change
	for _, ev := range history {
		all := true
		for _, set := range anc {
			if !set[ev.Revision] {
				all = false
				break
			}
		}
		if all {
			base = []Change{ev}
		}
	}
	return tips, base, nil
}
func valuesEqual(a, b json.RawMessage) bool {
	var x, y any
	_ = json.Unmarshal(a, &x)
	_ = json.Unmarshal(b, &y)
	return fmt.Sprintf("%#v", x) == fmt.Sprintf("%#v", y)
}

func sameChange(a, b Change) bool {
	return a.Revision == b.Revision && a.Origin == b.Origin && a.Author == b.Author &&
		a.At == b.At && sameStrings(a.Parents, b.Parents) && a.Kind == b.Kind &&
		a.ID == b.ID && valuesEqual(a.Value, b.Value)
}
func (m *Manager) conflicts(l Link) ([]any, error) {
	rows, e := m.db.Query("SELECT DISTINCT item FROM brain_events WHERE project=? AND brain=?", l.Project, l.Brain)
	if e != nil {
		return nil, e
	}
	items := []string{}
	for rows.Next() {
		var item string
		if e = rows.Scan(&item); e != nil {
			rows.Close()
			return nil, e
		}
		items = append(items, item)
	}
	e = rows.Err()
	_ = rows.Close()
	if e != nil {
		return nil, e
	}
	out := []any{}
	for _, item := range items {
		tips, base, err := m.tips(l.Project, l.Brain, item)
		if err != nil {
			return nil, err
		}
		different := false
		if len(tips) > 1 {
			for _, tip := range tips[1:] {
				if !valuesEqual(tip.Value, tips[0].Value) {
					different = true
				}
			}
		}
		if different {
			var b any
			if len(base) > 0 {
				b = base[len(base)-1]
			}
			out = append(out, map[string]any{"item": item, "base": b, "tips": tips})
		}
	}
	return out, nil
}

func (m *Manager) conflictCount(l Link) (int, error) { v, e := m.conflicts(l); return len(v), e }
func validateChange(ev Change) error {
	if !validUUID(ev.Revision) || !validUUID(ev.Origin) || !categories[ev.Kind] || (!validUUID(ev.ID) && !(ev.Kind == "summary" && ev.ID == "summary")) || (ev.Kind == "summary") != (ev.ID == "summary") || len(ev.Author) > 200 || len(ev.Parents) > 64 {
		return errors.New("Perubahan Brain tidak valid")
	}
	if _, err := time.Parse(time.RFC3339Nano, ev.At); err != nil {
		return errors.New("Waktu perubahan Brain tidak valid")
	}
	seen := map[string]bool{}
	for _, parent := range ev.Parents {
		if !validUUID(parent) || seen[parent] {
			return errors.New("Versi dasar Brain tidak valid")
		}
		seen[parent] = true
	}
	if len(ev.Value) == 0 {
		return errors.New("Isi perubahan Brain tidak valid")
	}
	if string(ev.Value) == "null" {
		return nil
	}
	var v map[string]json.RawMessage
	if json.Unmarshal(ev.Value, &v) != nil {
		return errors.New("Isi perubahan Brain tidak valid")
	}
	var kind string
	_ = json.Unmarshal(v["kind"], &kind)
	if kind != ev.Kind {
		return errors.New("Kategori isi Brain berbeda")
	}
	switch ev.Kind {
	case "summary", "decision", "knowledge":
		var text string
		_ = json.Unmarshal(v["text"], &text)
		limit := 8000
		if ev.Kind == "summary" {
			limit = 40000
		}
		if (ev.Kind != "summary" && strings.TrimSpace(text) == "") || len(text) > limit {
			return errors.New("Teks Brain tidak valid")
		}
	case "todo":
		var x struct {
			Title    string `json:"title"`
			Status   string `json:"status"`
			Position int    `json:"position"`
		}
		if json.Unmarshal(ev.Value, &x) != nil || strings.TrimSpace(x.Title) == "" || len(x.Title) > 500 || (x.Status != "pending" && x.Status != "in_progress" && x.Status != "completed") {
			return errors.New("Tugas Brain tidak valid")
		}
	case "handoff":
		var x struct {
			Summary string   `json:"summary"`
			Done    []string `json:"done"`
			Next    []string `json:"next"`
			Files   []string `json:"files"`
			Pinned  bool     `json:"pinned"`
		}
		if json.Unmarshal(ev.Value, &x) != nil || strings.TrimSpace(x.Summary) == "" || len(x.Summary) > 8000 || len(x.Done) > 50 || len(x.Next) > 50 || len(x.Files) > 200 {
			return errors.New("Handoff Brain tidak valid")
		}
		for _, a := range append(append(x.Done, x.Next...), x.Files...) {
			if len(a) > 500 {
				return errors.New("Isi handoff Brain terlalu panjang")
			}
		}
	}
	return nil
}

func (m *Manager) append(project, brain string, ev Change, pending, imported bool) error {
	if err := validateChange(ev); err != nil {
		return err
	}
	item := ev.Kind + ":" + ev.ID
	hist, e := m.history(project, brain, item)
	if e != nil {
		return e
	}
	for _, old := range hist {
		if old.Revision == ev.Revision {
			// Bun's JSON.stringify preserves object insertion order while Go's
			// encoding/json emits map keys in lexical order. A hub echo of the
			// same revision can therefore have different raw Value bytes even
			// though the event is identical. Compare the envelope and decoded
			// JSON value semantically so a harmless key-order difference cannot
			// stop the inbound journal page (and every later event) from applying.
			if !sameChange(old, ev) {
				return errors.New("Revisi berbeda")
			}
			return nil
		}
	}
	known := map[string]bool{}
	for _, old := range hist {
		known[old.Revision] = true
	}
	for _, p := range ev.Parents {
		if !known[p] {
			return errors.New("Versi dasar belum tersedia")
		}
	}
	if string(ev.Value) == "null" && len(ev.Parents) == 0 {
		return errors.New("Penghapusan tanpa versi dasar")
	}
	_, e = m.db.Exec("INSERT INTO brain_events(project,brain,item,revision,payload,pending) VALUES(?,?,?,?,?,?)", project, brain, item, ev.Revision, string(mustJSON(ev)), boolInt(pending))
	if e != nil {
		return e
	}
	if imported || ev.Kind == "decision" || ev.Kind == "knowledge" {
		tips, base, e := m.tips(project, brain, item)
		if e != nil {
			return e
		}
		var current *Change
		if len(tips) == 1 {
			current = &tips[0]
		} else if len(tips) > 1 && !valuesEqual(tips[0].Value, tips[1].Value) && len(base) > 0 {
			current = &base[len(base)-1]
		} else if len(tips) > 0 {
			current = &tips[0]
		}
		if e = m.projectValue(project, ev, current); e != nil {
			return e
		}
	}
	return nil
}
func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}
func (m *Manager) projectValue(project string, ev Change, current *Change) error {
	value := map[string]json.RawMessage{}
	_ = json.Unmarshal(ev.Value, &value)
	author, at := ev.Author, ev.At
	if current != nil {
		author, at = current.Author, current.At
		_ = json.Unmarshal(current.Value, &value)
	}
	switch ev.Kind {
	case "summary":
		var v string
		_ = json.Unmarshal(value["text"], &v)
		_, e := m.db.Exec("UPDATE projects SET summary=?,summary_updated_by=?,summary_updated_at=?,updated_at=? WHERE id=?", v, author, at, at, project)
		return e
	case "decision", "knowledge":
		if string(ev.Value) == "null" {
			_, e := m.db.Exec("DELETE FROM brain_memory WHERE project=? AND id=? AND kind=?", project, ev.ID, ev.Kind)
			return e
		}
		var v string
		_ = json.Unmarshal(value["text"], &v)
		lines := strings.Split(strings.ReplaceAll(v, "\r\n", "\n"), "\n")
		title := strings.TrimSpace(strings.TrimLeft(strings.TrimSpace(lines[0]), "#>*- "))
		if len(title) > 100 {
			title = title[:100]
		}
		status := "active"
		limit := len(lines)
		if limit > 4 {
			limit = 4
		}
		for _, line := range lines[1:limit] {
			line = strings.TrimSpace(line)
			if strings.HasPrefix(strings.ToLower(line), "status:") {
				status = strings.TrimSpace(strings.TrimPrefix(strings.ToLower(line), "status:"))
				if strings.HasPrefix(status, "superseded by ") {
					status = "superseded"
				}
				if status != "stale" && status != "superseded" {
					status = "active"
				}
				break
			}
		}
		_, e := m.db.Exec(`INSERT OR REPLACE INTO brain_memory(project,id,kind,content,revision,author,updated,title,status) VALUES(?,?,?,?,?,?,?,?,?)`, project, ev.ID, ev.Kind, v, func() string {
			if current != nil {
				return current.Revision
			}
			return ev.Revision
		}(), author, at, title, status)
		return e
	case "todo":
		if string(ev.Value) == "null" {
			_, e := m.db.Exec("DELETE FROM project_todos WHERE project_id=? AND id=?", project, ev.ID)
			return e
		}
		var v struct {
			Title    string `json:"title"`
			Status   string `json:"status"`
			Position int    `json:"position"`
		}
		_ = json.Unmarshal(ev.Value, &v)
		_, e := m.db.Exec(`INSERT INTO project_todos(id,project_id,title,status,position,updated_by,created_at,updated_at) VALUES(?,?,?,?,?,?,?,?) ON CONFLICT(id) DO UPDATE SET title=excluded.title,status=excluded.status,position=excluded.position,updated_by=excluded.updated_by,updated_at=excluded.updated_at WHERE project_id=excluded.project_id`, ev.ID, project, v.Title, v.Status, v.Position, author, at, at)
		return e
	case "handoff":
		if string(ev.Value) == "null" {
			_, e := m.db.Exec("DELETE FROM project_notes WHERE project_id=? AND id=? AND kind='handoff'", project, ev.ID)
			return e
		}
		var v struct {
			Summary string   `json:"summary"`
			Done    []string `json:"done"`
			Next    []string `json:"next"`
			Files   []string `json:"files"`
			Pinned  bool     `json:"pinned"`
		}
		_ = json.Unmarshal(ev.Value, &v)
		_, e := m.db.Exec(`INSERT INTO project_notes(id,project_id,kind,agent,summary,done,next,files,pinned,created_at,updated_at) VALUES(?,?,'handoff',?,?,?,?,?,?,?,?) ON CONFLICT(id) DO UPDATE SET summary=excluded.summary,done=excluded.done,next=excluded.next,files=excluded.files,pinned=excluded.pinned,updated_at=excluded.updated_at WHERE project_id=excluded.project_id AND kind='handoff'`, ev.ID, project, author, v.Summary, mustJSON(v.Done), mustJSON(v.Next), mustJSON(v.Files), boolInt(v.Pinned), at, at)
		return e
	}
	return nil
}
func (m *Manager) commit(ctx context.Context, project string, l Link, kind, id string, value json.RawMessage, author string, expected []string, resolving bool) (string, error) {
	if !categories[kind] || (!validUUID(id) && !(kind == "summary" && id == "summary")) {
		return "", errors.New("Input Brain tidak valid")
	}
	brain, origin := "local", project
	shared := l.Project != "" && l.State != "disconnecting" && allowed(l, kind)
	if shared && l.Mode == "replica" && l.PullOnly {
		return "", errors.New("Replica ini hanya menerima perubahan dari hub")
	}
	if shared {
		brain, origin = l.Brain, l.Replica
	}
	tips, _, e := m.tips(project, brain, kind+":"+id)
	if e != nil {
		return "", e
	}
	parents := []string{}
	for _, t := range tips {
		parents = append(parents, t.Revision)
	}
	conflict := false
	if len(tips) > 1 {
		for _, t := range tips[1:] {
			if !valuesEqual(t.Value, tips[0].Value) {
				conflict = true
				break
			}
		}
	}
	if expected != nil && !sameStrings(expected, parents) {
		return "", errors.New("Revisi berubah, tinjau ulang")
	}
	if resolving != conflict {
		return "", errors.New("Periksa konflik terlebih dahulu")
	}
	if string(value) == "null" && len(parents) == 0 {
		return "", nil
	}
	ev := Change{Revision: uuid.NewString(), Origin: origin, Author: author, At: time.Now().UTC().Format(time.RFC3339Nano), Parents: parents, Kind: kind, ID: id, Value: value}
	if shared && unsafe(author+string(value)) {
		return "", errors.New("Isi ini terlihat memuat rahasia. Hapus sebelum berbagi.")
	}
	if e = m.append(project, brain, ev, shared && l.Mode == "replica", false); e != nil {
		return "", e
	}
	return ev.Revision, nil
}
func (m *Manager) journalPage(l Link, cursor int64, pending bool) (page, error) {
	rows, e := m.db.Query("SELECT seq,payload FROM brain_events WHERE project=? AND brain=? AND pending=? AND seq>? ORDER BY seq LIMIT ?", l.Project, l.Brain, boolInt(pending), cursor, pageSize+1)
	if e != nil {
		return page{}, e
	}
	defer rows.Close()
	out := page{Protocol: 1, Brain: l.Brain, Entries: []Entry{}}
	for rows.Next() {
		var seq int64
		var raw string
		var ev Change
		if e = rows.Scan(&seq, &raw); e != nil {
			return out, e
		}
		if e = json.Unmarshal([]byte(raw), &ev); e != nil {
			return out, e
		}
		out.Entries = append(out.Entries, Entry{Seq: seq, Event: ev})
	}
	out.More = len(out.Entries) > pageSize
	if out.More {
		out.Entries = out.Entries[:pageSize]
	}
	return out, rows.Err()
}

// normalizeLegacyItemIDs upgrades item identifiers emitted by older Go builds.
// The TypeScript hub validates event IDs with z.uuid(), so the old 32-hex
// identifiers must be rewritten before they cross the wire. Content and
// revision ancestry are preserved; only the item key and projection primary
// key change. This runs transactionally and is idempotent.
func (m *Manager) normalizeLegacyItemIDs(ctx context.Context, l Link) error {
	tx, err := m.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	rows, err := tx.QueryContext(ctx, "SELECT DISTINCT item FROM brain_events WHERE project=? AND brain=?", l.Project, l.Brain)
	if err != nil {
		return err
	}
	items := []string{}
	for rows.Next() {
		var item string
		if err = rows.Scan(&item); err != nil {
			rows.Close()
			return err
		}
		items = append(items, item)
	}
	if err = rows.Close(); err != nil {
		return err
	}
	for _, item := range items {
		parts := strings.SplitN(item, ":", 2)
		if len(parts) != 2 || parts[1] == "summary" {
			continue
		}
		if _, parseErr := uuid.Parse(parts[1]); parseErr != nil || len(parts[1]) != 32 {
			continue
		}
		legacyID := parts[1]
		newID := uuid.NewString()
		if _, err = tx.ExecContext(ctx, "UPDATE project_todos SET id=? WHERE project_id=? AND id=?", newID, l.Project, legacyID); err != nil {
			return err
		}
		if _, err = tx.ExecContext(ctx, "UPDATE project_notes SET id=? WHERE project_id=? AND id=?", newID, l.Project, legacyID); err != nil {
			return err
		}
		if _, err = tx.ExecContext(ctx, "UPDATE brain_memory SET id=? WHERE project=? AND id=?", newID, l.Project, legacyID); err != nil {
			return err
		}
		journalRows, queryErr := tx.QueryContext(ctx, "SELECT revision,payload FROM brain_events WHERE project=? AND brain=? AND item=?", l.Project, l.Brain, item)
		if queryErr != nil {
			return queryErr
		}
		type storedEvent struct {
			revision string
			payload  string
		}
		events := []storedEvent{}
		for journalRows.Next() {
			var row storedEvent
			if err = journalRows.Scan(&row.revision, &row.payload); err != nil {
				journalRows.Close()
				return err
			}
			events = append(events, row)
		}
		if err = journalRows.Close(); err != nil {
			return err
		}
		for _, row := range events {
			var event Change
			if err = json.Unmarshal([]byte(row.payload), &event); err != nil {
				return err
			}
			event.ID = newID
			if _, err = tx.ExecContext(ctx, "UPDATE brain_events SET item=?,payload=? WHERE project=? AND brain=? AND revision=?", parts[0]+":"+newID, string(mustJSON(event)), l.Project, l.Brain, row.revision); err != nil {
				return err
			}
		}
	}
	return tx.Commit()
}

func (m *Manager) lockProjectSync(project string) func() {
	m.syncMu.Lock()
	lock := m.syncLocks[project]
	if lock == nil {
		lock = &sync.Mutex{}
		m.syncLocks[project] = lock
	}
	m.syncMu.Unlock()
	lock.Lock()
	return lock.Unlock
}

func (m *Manager) sync(ctx context.Context, l Link) (any, error) {
	unlock := m.lockProjectSync(l.Project)
	defer unlock()
	if err := m.normalizePendingParentArrays(ctx, l); err != nil {
		return nil, err
	}
	current := l
	for attempts := 0; attempts < 1024; attempts++ {
		result, err := m.syncOnce(ctx, current)
		if err != nil {
			var statusErr *hubStatusError
			if errors.As(err, &statusErr) && statusErr.status == http.StatusConflict && current.State != "disconnecting" {
				// Bun returns 409 when a pending change references a parent
				// revision absent from its journal. Reissue only that causal
				// ancestor closure, then resume the same paginated exchange.
				changed, repairErr := m.rebasePendingChanges(ctx, current)
				if repairErr != nil {
					return nil, repairErr
				}
				if changed {
					current, err = m.link(l.Project)
					if err != nil {
						return nil, err
					}
					continue
				}
			}
			if current.State != "disconnecting" {
				if latest, linkErr := m.link(l.Project); linkErr == nil && latest.Replica == l.Replica && latest.State == current.State {
					_, _ = m.db.ExecContext(ctx, "UPDATE brain_links SET state='rejected' WHERE project=? AND replica=?", l.Project, l.Replica)
				}
			}
			return nil, err
		}
		status, _ := result.(map[string]any)
		if status["state"] != "pending" {
			return result, nil
		}
		current, err = m.link(l.Project)
		if err != nil {
			return nil, err
		}
	}
	return nil, errors.New("Brain sync exceeded page limit")
}

func (m *Manager) syncOnce(ctx context.Context, l Link) (any, error) {
	if l.State == "disconnecting" {
		_, err := remote(l.Endpoint, "leave", l.Credential, map[string]any{"brain": l.Brain, "replica": l.Replica})
		var statusErr *hubStatusError
		if err != nil && !(errors.As(err, &statusErr) && statusErr.status == http.StatusForbidden) {
			return nil, err
		}
		if _, err = m.db.ExecContext(ctx, "DELETE FROM brain_links WHERE project=? AND replica=?", l.Project, l.Replica); err != nil {
			return nil, err
		}
		m.audit(l.Project, "brain_disconnect", l.Replica)
		return map[string]any{"protocol": 1, "mode": "local", "pending": 0, "conflicts": 0}, nil
	}
	if !l.PullOnly {
		if err := m.normalizeLegacyItemIDs(ctx, l); err != nil {
			return nil, err
		}
	}
	sent := page{Entries: []Entry{}}
	var e error
	if !l.PullOnly {
		sent, e = m.journalPage(l, 0, true)
		if e != nil {
			return nil, e
		}
	}
	changes := []Change{}
	if !l.PullOnly {
		for _, v := range sent.Entries {
			changes = append(changes, v.Event)
		}
	}
	body := map[string]any{"brain": l.Brain, "replica": l.Replica, "cursor": l.Cursor, "checkpoint": nil, "changes": changes}
	if l.Checkpoint.Valid {
		body["checkpoint"] = l.Checkpoint.String
	}
	raw, e := remote(l.Endpoint, "exchange", l.Credential, body)
	if e != nil {
		state := "offline"
		var statusErr *hubStatusError
		if errors.As(e, &statusErr) {
			switch statusErr.status {
			case http.StatusForbidden:
				state = "revoked"
			case http.StatusUpgradeRequired:
				state = "incompatible"
			case http.StatusPreconditionFailed:
				state = "restore_required"
			case http.StatusServiceUnavailable:
				state = "offline"
			default:
				state = "rejected"
			}
		}
		_, _ = m.db.Exec("UPDATE brain_links SET state=? WHERE project=? AND replica=?", state, l.Project, l.Replica)
		return nil, e
	}
	var result page
	if e = json.Unmarshal(raw, &result); e != nil || result.Brain != l.Brain {
		return nil, errors.New("invalid hub page")
	}
	cursor := l.Cursor
	var checkpoint any
	if l.Checkpoint.Valid {
		checkpoint = l.Checkpoint.String
	}
	for _, row := range result.Entries {
		if row.Seq <= cursor || !allowed(l, row.Event.Kind) || unsafe(row.Event.Author+string(row.Event.Value)) {
			return nil, errors.New("hub journal rejected")
		}
		if e = m.append(l.Project, l.Brain, row.Event, false, true); e != nil {
			return nil, e
		}
		cursor = row.Seq
		checkpoint = row.Event.Revision
	}
	tx, e := m.db.BeginTx(ctx, nil)
	if e != nil {
		return nil, e
	}
	defer tx.Rollback()
	if !l.PullOnly {
		for _, row := range sent.Entries {
			_, e = tx.Exec("UPDATE brain_events SET pending=0 WHERE project=? AND brain=? AND revision=?", l.Project, l.Brain, row.Event.Revision)
			if e != nil {
				return nil, e
			}
		}
	}
	state := "ready"
	if result.More || (!l.PullOnly && sent.More) {
		state = "pending"
	}
	_, e = tx.Exec("UPDATE brain_links SET cursor=?,checkpoint=?,synced=?,state=? WHERE project=?", cursor, checkpoint, time.Now().UTC().Format(time.RFC3339Nano), state, l.Project)
	if e != nil {
		return nil, e
	}
	if e = tx.Commit(); e != nil {
		return nil, e
	}
	if len(result.Entries) > 0 {
		m.publish(l.Project, l.Brain, "", "remote")
	}
	return map[string]any{"protocol": 1, "mode": "replica", "project": l.Project, "brain": l.Brain, "replica": l.Replica, "categories": l.Categories, "state": state, "cursor": cursor, "pending": boolInt(result.More || (!l.PullOnly && sent.More)), "pullOnly": l.PullOnly}, nil
}

func withinRoot(root, candidate string) bool {
	r, err := filepath.Abs(root)
	if err != nil {
		return false
	}
	c, err := filepath.Abs(candidate)
	if err != nil {
		return false
	}
	rel, err := filepath.Rel(r, c)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}
