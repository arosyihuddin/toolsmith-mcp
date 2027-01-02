//go:build windows

package terminal

import (
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/arosyihuddin/toolsmith-mcp/backend-go/internal/apitoken"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	pty "github.com/aymanbagabas/go-pty"
	"github.com/google/uuid"
	"github.com/gorilla/websocket"

	"github.com/arosyihuddin/toolsmith-mcp/backend-go/internal/events"
)

const maxOutput = 256 * 1024
const maxClientsMessage = 64 * 1024

type Info struct {
	ID            string    `json:"id"`
	Title         string    `json:"title"`
	CWD           string    `json:"cwd"`
	Scope         string    `json:"scope"`
	WorkspaceRoot string    `json:"workspaceRoot,omitempty"`
	Status        string    `json:"status"`
	CreatedAt     time.Time `json:"createdAt"`
	UpdatedAt     time.Time `json:"updatedAt"`
	ExitCode      *int      `json:"exitCode,omitempty"`
}
type record struct {
	Info
	cmd      *pty.Cmd
	terminal pty.Pty
	output   string
	clients  map[*socket]bool
	done     chan struct{}
	exited   chan struct{}
	closed   bool
	ownerID  string
}
type socket struct {
	conn *websocket.Conn
	mu   sync.Mutex
}

func (s *socket) write(v any) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	_ = s.conn.SetWriteDeadline(time.Now().Add(10 * time.Second))
	return s.conn.WriteJSON(v)
}
func (s *socket) close(code int, reason string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	_ = s.conn.WriteControl(websocket.CloseMessage, websocket.FormatCloseMessage(code, reason), time.Now().Add(time.Second))
	_ = s.conn.Close()
}

type Manager struct {
	mu                   sync.RWMutex
	items                map[string]*record
	pending              int
	root, token, ownerID string
	idle                 time.Duration
	db                   *sql.DB
	closed               bool
	stop                 chan struct{}
	stopOnce             sync.Once
	upgrader             websocket.Upgrader
}

func NewManager(token string) *Manager { return NewManagerWithDB(token, nil) }
func NewManagerWithDB(token string, db *sql.DB, buses ...*events.Bus) *Manager {
	root := strings.TrimSpace(os.Getenv("TOOLSMITH_TERMINAL_ROOT"))
	if root == "" {
		root, _ = os.UserHomeDir()
	}
	if root == "" {
		root = os.TempDir()
	}
	root, _ = filepath.Abs(root)
	idle := 30 * time.Minute
	if raw := os.Getenv("TOOLSMITH_TERMINAL_IDLE_TIMEOUT_MS"); raw != "" {
		if n, e := time.ParseDuration(raw + "ms"); e == nil && n >= 0 {
			idle = n
		}
	}
	h := sha256.Sum256([]byte(token))
	m := &Manager{items: map[string]*record{}, root: root, token: token, ownerID: hex.EncodeToString(h[:]), idle: idle, db: db, stop: make(chan struct{}), upgrader: websocket.Upgrader{ReadBufferSize: 4096, WriteBufferSize: 4096, CheckOrigin: func(*http.Request) bool { return true }}}
	m.restoreHistory()
	return m
}
func (m *Manager) restoreHistory() {
	if m.db == nil {
		return
	}
	_, _ = m.db.Exec(`UPDATE terminal_sessions SET status='exited',exit_code=-1,updated_at=? WHERE owner_id=? AND status='running'`, time.Now().UTC().Format(time.RFC3339Nano), m.ownerID)
	rows, e := m.db.Query(`SELECT id,title,cwd,scope,COALESCE(workspace_root,''),status,created_at,updated_at,exit_code,output FROM terminal_sessions WHERE owner_id=? ORDER BY created_at DESC LIMIT 64`, m.ownerID)
	if e != nil {
		return
	}
	defer rows.Close()
	for rows.Next() {
		var i Info
		var c, u string
		var code sql.NullInt64
		var out string
		if rows.Scan(&i.ID, &i.Title, &i.CWD, &i.Scope, &i.WorkspaceRoot, &i.Status, &c, &u, &code, &out) != nil {
			continue
		}
		i.CreatedAt, _ = time.Parse(time.RFC3339Nano, c)
		i.UpdatedAt, _ = time.Parse(time.RFC3339Nano, u)
		if code.Valid {
			v := int(code.Int64)
			i.ExitCode = &v
		}
		done, exited := make(chan struct{}), make(chan struct{})
		close(done)
		close(exited)
		m.items[i.ID] = &record{Info: i, output: out, clients: map[*socket]bool{}, done: done, exited: exited, ownerID: m.ownerID}
	}
}
func nullableTerminalRoot(s string) any {
	if s == "" {
		return nil
	}
	return s
}
func (m *Manager) persist(r *record) {
	if m.db == nil || r == nil {
		return
	}
	var code any
	if r.ExitCode != nil {
		code = *r.ExitCode
	}
	_, _ = m.db.Exec(`UPDATE terminal_sessions SET status=?,updated_at=?,exit_code=?,output=? WHERE id=? AND owner_id=?`, r.Status, r.UpdatedAt.UTC().Format(time.RFC3339Nano), code, r.output, r.ID, r.ownerID)
}
func (m *Manager) persistSnapshot(r *record) {
	if m.db == nil || r == nil {
		return
	}
	var code any
	if r.ExitCode != nil {
		code = *r.ExitCode
	}
	_, _ = m.db.Exec(`INSERT OR REPLACE INTO terminal_sessions(id,owner_id,title,cwd,scope,workspace_root,status,created_at,updated_at,exit_code,output) VALUES(?,?,?,?,?,?,?,?,?,?,?)`, r.ID, r.ownerID, r.Title, r.CWD, r.Scope, nullableTerminalRoot(r.WorkspaceRoot), r.Status, r.CreatedAt.UTC().Format(time.RFC3339Nano), r.UpdatedAt.UTC().Format(time.RFC3339Nano), code, r.output)
}
func (m *Manager) cwd(input string) (string, error) {
	if input == "" {
		input = "."
	}
	if input == "~" {
		home, _ := os.UserHomeDir()
		input = home
	} else if strings.HasPrefix(input, "~/") {
		home, _ := os.UserHomeDir()
		input = filepath.Join(home, input[2:])
	}
	if !filepath.IsAbs(input) {
		input = filepath.Join(m.root, input)
	}
	target, e := filepath.Abs(input)
	if e != nil {
		return "", e
	}
	info, e := os.Stat(target)
	if e != nil {
		return "", e
	}
	if !info.IsDir() {
		return "", errors.New("terminal cwd is not a directory")
	}
	return filepath.EvalSymlinks(target)
}
func within(root, target string) bool {
	rel, e := filepath.Rel(root, target)
	return e == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel)
}
func (m *Manager) Create(cwd, title, scope, workspaceRoot string) (Info, error) {
	if scope != "project" {
		scope = "general"
	}
	target, e := m.cwd(cwd)
	if e != nil {
		return Info{}, e
	}
	root := ""
	if scope == "project" {
		if workspaceRoot == "" {
			return Info{}, errors.New("Project terminal requires a workspace root")
		}
		root, e = m.cwd(workspaceRoot)
		if e != nil {
			return Info{}, e
		}
		if !within(root, target) {
			return Info{}, errors.New("Project terminal cwd must stay inside its workspace root")
		}
	}
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return Info{}, errors.New("terminal manager is closed")
	}
	running := 0
	for _, v := range m.items {
		if v.Status == "running" {
			running++
		}
	}
	if running+m.pending >= 64 {
		m.mu.Unlock()
		return Info{}, errors.New("maximum number of terminal sessions reached")
	}
	m.pending++
	m.mu.Unlock()
	shell := strings.TrimSpace(os.Getenv("COMSPEC"))
	if shell == "" {
		shell = "powershell.exe"
	}
	env := os.Environ()
	env = append(env, "TERM=xterm-256color", "COLORTERM=truecolor")
	term, e := pty.New()
	if e != nil {
		m.mu.Lock()
		m.pending--
		m.mu.Unlock()
		return Info{}, fmt.Errorf("create Windows ConPTY: %w", e)
	}
	cmd := term.Command(shell, "-NoLogo", "-NoExit")
	cmd.Dir = target
	cmd.Env = env
	if e = cmd.Start(); e != nil {
		_ = term.Close()
		m.mu.Lock()
		m.pending--
		m.mu.Unlock()
		return Info{}, fmt.Errorf("start Windows ConPTY: %w", e)
	}
	now := time.Now().UTC()
	if strings.TrimSpace(title) == "" {
		title = "Terminal"
	}
	r := &record{Info: Info{ID: uuid.NewString(), Title: title, CWD: target, Scope: scope, WorkspaceRoot: root, Status: "running", CreatedAt: now, UpdatedAt: now}, cmd: cmd, terminal: term, clients: map[*socket]bool{}, done: make(chan struct{}), exited: make(chan struct{}), ownerID: m.ownerID}
	if m.db != nil {
		_, e = m.db.Exec(`INSERT INTO terminal_sessions(id,owner_id,title,cwd,scope,workspace_root,status,created_at,updated_at,output) VALUES(?,?,?,?,?,?,?,?,?,?)`, r.ID, m.ownerID, r.Title, r.CWD, r.Scope, nullableTerminalRoot(root), r.Status, now.Format(time.RFC3339Nano), now.Format(time.RFC3339Nano), "")
		if e != nil {
			_ = term.Close()
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
			m.mu.Lock()
			m.pending--
			m.mu.Unlock()
			return Info{}, fmt.Errorf("persist terminal: %w", e)
		}
	}
	m.mu.Lock()
	m.pending--
	if m.closed {
		m.mu.Unlock()
		_ = term.Close()
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		return Info{}, errors.New("terminal manager is closed")
	}
	m.items[r.ID] = r
	m.mu.Unlock()
	go m.readOutput(r)
	go m.wait(r)
	return r.Info, nil
}
func (m *Manager) List(scope, root string) []Info {
	normalized := ""
	if root != "" {
		var e error
		normalized, e = m.cwd(root)
		if e != nil {
			return []Info{}
		}
	}
	m.mu.RLock()
	out := []Info{}
	for _, r := range m.items {
		if scope != "" && scope != r.Scope {
			continue
		}
		if normalized != "" && normalized != r.WorkspaceRoot {
			continue
		}
		out = append(out, r.Info)
	}
	m.mu.RUnlock()
	return out
}
func (m *Manager) Get(id string) (Info, bool) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	r, ok := m.items[id]
	if !ok {
		return Info{}, false
	}
	return r.Info, true
}
func (m *Manager) Dispose(id string) bool {
	m.mu.Lock()
	r, ok := m.items[id]
	if !ok {
		m.mu.Unlock()
		return false
	}
	delete(m.items, id)
	r.closed = true
	clients := []*socket{}
	for c := range r.clients {
		clients = append(clients, c)
	}
	r.clients = map[*socket]bool{}
	m.mu.Unlock()
	if r.terminal != nil {
		_ = r.terminal.Close()
	}
	if r.cmd != nil && r.cmd.Process != nil {
		_ = r.cmd.Process.Kill()
	}
	if m.db != nil {
		_, _ = m.db.Exec("DELETE FROM terminal_sessions WHERE id=? AND owner_id=?", id, r.ownerID)
	}
	for _, c := range clients {
		c.close(websocket.CloseNormalClosure, "Terminal disposed")
	}
	return true
}
func (m *Manager) DisposeAll() {
	m.mu.Lock()
	m.closed = true
	m.stopOnce.Do(func() { close(m.stop) })
	records := []*record{}
	for _, r := range m.items {
		if r.cmd != nil {
			records = append(records, r)
		}
	}
	m.mu.Unlock()
	for _, r := range records {
		m.mu.Lock()
		r.closed = true
		delete(m.items, r.ID)
		clients := []*socket{}
		for c := range r.clients {
			clients = append(clients, c)
		}
		r.clients = map[*socket]bool{}
		m.mu.Unlock()
		for _, c := range clients {
			c.close(websocket.CloseGoingAway, "Server shutting down")
		}
		if r.terminal != nil {
			_ = r.terminal.Close()
		}
		if r.cmd.Process != nil {
			_ = r.cmd.Process.Kill()
		}
		select {
		case <-r.done:
		case <-time.After(2 * time.Second):
		}
		code := -1
		r.Status = "exited"
		r.ExitCode = &code
		r.UpdatedAt = time.Now().UTC()
		m.persistSnapshot(r)
	}
}
func (m *Manager) readOutput(r *record) {
	buf := make([]byte, 8192)
	for {
		n, e := r.terminal.Read(buf)
		if n > 0 {
			m.broadcast(r, string(buf[:n]))
		}
		if e != nil {
			return
		}
	}
}
func (m *Manager) broadcast(r *record, data string) {
	m.mu.Lock()
	if r.closed {
		m.mu.Unlock()
		return
	}
	r.output += data
	if len(r.output) > maxOutput {
		r.output = r.output[len(r.output)-maxOutput:]
	}
	r.UpdatedAt = time.Now().UTC()
	clients := []*socket{}
	for c := range r.clients {
		clients = append(clients, c)
	}
	m.mu.Unlock()
	m.persist(r)
	for _, c := range clients {
		if e := c.write(map[string]any{"type": "output", "data": data}); e != nil {
			m.detach(r.ID, c)
		}
	}
}
func (m *Manager) wait(r *record) {
	defer close(r.done)
	e := r.cmd.Wait()
	close(r.exited)
	code := 0
	if e != nil {
		var exit *exec.ExitError
		if errors.As(e, &exit) {
			code = exit.ExitCode()
		} else if r.cmd.ProcessState != nil {
			code = r.cmd.ProcessState.ExitCode()
		} else {
			code = -1
		}
	}
	m.mu.Lock()
	r.Status = "exited"
	r.ExitCode = &code
	r.UpdatedAt = time.Now().UTC()
	closed := r.closed
	clients := []*socket{}
	for c := range r.clients {
		clients = append(clients, c)
	}
	m.mu.Unlock()
	m.persist(r)
	if !closed {
		m.broadcast(r, fmt.Sprintf("\r\n[process exited with code %d]\r\n", code))
		for _, c := range clients {
			_ = c.write(map[string]any{"type": "exit", "exitCode": code})
		}
	}
}
func (m *Manager) input(id, data string) bool {
	m.mu.RLock()
	r := m.items[id]
	if r == nil || r.Status != "running" || r.terminal == nil {
		m.mu.RUnlock()
		return false
	}
	term := r.terminal
	m.mu.RUnlock()
	_, e := term.Write([]byte(data))
	return e == nil
}
func (m *Manager) resize(id string, cols, rows int) bool {
	if cols < 20 || cols > 300 || rows < 5 || rows > 100 {
		return false
	}
	m.mu.RLock()
	r := m.items[id]
	if r == nil || r.Status != "running" || r.terminal == nil {
		m.mu.RUnlock()
		return false
	}
	term := r.terminal
	m.mu.RUnlock()
	return term.Resize(cols, rows) == nil
}
func (m *Manager) detach(id string, c *socket) {
	m.mu.Lock()
	if r := m.items[id]; r != nil {
		delete(r.clients, c)
	}
	m.mu.Unlock()
}
func (m *Manager) authorize(r *http.Request) bool {
	expected := apitoken.Current(m.token)
	if expected == "" {
		return false
	}
	parts := strings.Fields(r.Header.Get("Authorization"))
	return len(parts) == 2 && strings.EqualFold(parts[0], "Bearer") && len(parts[1]) == len(expected) && subtle.ConstantTimeCompare([]byte(parts[1]), []byte(expected)) == 1
}
func (m *Manager) ServeSocket(w http.ResponseWriter, r *http.Request) {
	if !m.authorize(r) {
		http.Error(w, "unauthorized", 401)
		return
	}
	id := r.URL.Query().Get("id")
	if _, ok := m.Get(id); !ok {
		http.Error(w, "Unknown terminal", 404)
		return
	}
	conn, e := m.upgrader.Upgrade(w, r, nil)
	if e != nil {
		return
	}
	c := &socket{conn: conn}
	m.mu.Lock()
	rec := m.items[id]
	if rec == nil || rec.closed {
		m.mu.Unlock()
		c.close(websocket.ClosePolicyViolation, "Unknown terminal")
		return
	}
	rec.clients[c] = true
	info, output := rec.Info, rec.output
	m.mu.Unlock()
	_ = c.write(map[string]any{"type": "snapshot", "terminal": info, "output": output})
	conn.SetReadLimit(maxClientsMessage)
	for {
		_, data, e := conn.ReadMessage()
		if e != nil {
			break
		}
		var msg struct {
			Type string `json:"type"`
			Data string `json:"data"`
			Cols int    `json:"cols"`
			Rows int    `json:"rows"`
			Time any    `json:"time"`
		}
		if json.Unmarshal(data, &msg) != nil {
			continue
		}
		switch msg.Type {
		case "ping":
			_ = c.write(map[string]any{"type": "pong", "time": msg.Time})
		case "input":
			if len(msg.Data) <= maxClientsMessage {
				m.input(id, msg.Data)
			}
		case "resize":
			m.resize(id, msg.Cols, msg.Rows)
		}
	}
	m.detach(id, c)
	c.close(websocket.CloseNormalClosure, "disconnected")
}
func (m *Manager) ServeAPI(w http.ResponseWriter, r *http.Request) {
	if !m.authorize(r) {
		http.Error(w, "unauthorized", 401)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	path := strings.TrimSuffix(r.URL.Path, "/")
	switch {
	case path == "/api/terminals" && r.Method == http.MethodGet:
		scope := r.URL.Query().Get("scope")
		if scope != "project" && scope != "general" {
			scope = ""
		}
		writeJSON(w, 200, map[string]any{"terminals": m.List(scope, r.URL.Query().Get("workspaceRoot"))})
	case path == "/api/terminals" && r.Method == http.MethodPost:
		var body struct {
			CWD           string `json:"cwd"`
			Title         string `json:"title"`
			Scope         string `json:"scope"`
			WorkspaceRoot string `json:"workspaceRoot"`
		}
		if e := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16*1024)).Decode(&body); e != nil && e.Error() != "EOF" {
			writeJSON(w, 400, map[string]any{"error": "Invalid request body"})
			return
		}
		info, e := m.Create(body.CWD, body.Title, body.Scope, body.WorkspaceRoot)
		if e != nil {
			writeJSON(w, 400, map[string]any{"error": e.Error()})
			return
		}
		writeJSON(w, 201, map[string]any{"terminal": info})
	case strings.HasPrefix(path, "/api/terminals/") && r.Method == http.MethodDelete:
		id := strings.TrimPrefix(path, "/api/terminals/")
		if strings.Contains(id, "/") || id == "" || !m.Dispose(id) {
			writeJSON(w, 404, map[string]any{"error": "Unknown terminal"})
			return
		}
		writeJSON(w, 200, map[string]any{"disposed": true})
	default:
		writeJSON(w, 405, map[string]any{"error": "Method not allowed"})
	}
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func (m *Manager) DisposeByProcessID(processID string) bool { return false }
