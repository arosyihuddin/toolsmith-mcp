//go:build !windows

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
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/arosyihuddin/toolsmith-mcp/backend-go/internal/events"
	"github.com/arosyihuddin/toolsmith-mcp/backend-go/internal/managedprocess"
	"github.com/creack/pty"
	"github.com/google/uuid"
	"github.com/gorilla/websocket"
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
	cmd          *exec.Cmd
	file         *os.File
	output       string
	clients      map[*socket]bool
	lastDetached time.Time
	done         chan struct{}
	exited       chan struct{}
	closed       bool
	ownerID      string
	managed      *managedprocess.Handle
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
	mu       sync.RWMutex
	items    map[string]*record
	pending  int
	root     string
	token    string
	idle     time.Duration
	closed   bool
	stop     chan struct{}
	stopOnce sync.Once
	upgrader websocket.Upgrader
	db       *sql.DB
	ownerID  string
	bus      *events.Bus
}

func NewManager(token string) *Manager { return NewManagerWithDB(token, nil) }

func NewManagerWithDB(token string, db *sql.DB, buses ...*events.Bus) *Manager {
	root := os.Getenv("TOOLSMITH_TERMINAL_ROOT")
	if root == "" {
		if u, err := user.Current(); err == nil {
			root = u.HomeDir
		} else {
			root, _ = os.UserHomeDir()
		}
	}
	if root == "" {
		root = "/"
	}
	root, _ = filepath.Abs(root)
	idle := 30 * time.Minute
	if raw := os.Getenv("TOOLSMITH_TERMINAL_IDLE_TIMEOUT_MS"); raw != "" {
		if n, e := strconv.Atoi(raw); e == nil && n >= 0 {
			idle = time.Duration(n) * time.Millisecond
		}
	}
	digest := sha256.Sum256([]byte(token))
	m := &Manager{items: map[string]*record{}, root: root, token: token, idle: idle, stop: make(chan struct{}), db: db, ownerID: hex.EncodeToString(digest[:]), upgrader: websocket.Upgrader{ReadBufferSize: 4096, WriteBufferSize: 4096, CheckOrigin: func(*http.Request) bool { return true }}}
	if len(buses) > 0 {
		m.bus = buses[0]
	}
	m.restoreHistory()
	if idle > 0 {
		go m.reapIdle()
	}
	return m
}
func (m *Manager) restoreHistory() {
	if m.db == nil {
		return
	}
	_, _ = m.db.Exec(`UPDATE terminal_sessions SET status='exited',exit_code=-1,updated_at=? WHERE owner_id=? AND status='running'`, time.Now().UTC().Format(time.RFC3339Nano), m.ownerID)
	rows, err := m.db.Query(`SELECT id,title,cwd,scope,COALESCE(workspace_root,''),status,created_at,updated_at,exit_code,output FROM terminal_sessions WHERE owner_id=? ORDER BY created_at DESC LIMIT 64`, m.ownerID)
	if err != nil {
		return
	}
	defer rows.Close()
	for rows.Next() {
		var info Info
		var created, updated string
		var exit sql.NullInt64
		var output string
		if rows.Scan(&info.ID, &info.Title, &info.CWD, &info.Scope, &info.WorkspaceRoot, &info.Status, &created, &updated, &exit, &output) != nil {
			continue
		}
		info.CreatedAt, _ = time.Parse(time.RFC3339Nano, created)
		info.UpdatedAt, _ = time.Parse(time.RFC3339Nano, updated)
		if exit.Valid {
			code := int(exit.Int64)
			info.ExitCode = &code
		}
		done, exited := make(chan struct{}), make(chan struct{})
		close(done)
		close(exited)
		m.items[info.ID] = &record{Info: info, output: output, clients: map[*socket]bool{}, done: done, exited: exited, closed: false, ownerID: m.ownerID}
	}
}

func (m *Manager) persist(r *record) {
	if m.db == nil || r == nil {
		return
	}
	m.mu.RLock()
	status, updatedAt, id, ownerID, output := r.Status, r.UpdatedAt, r.ID, r.ownerID, r.output
	var exit any
	if r.ExitCode != nil {
		exit = *r.ExitCode
	}
	m.mu.RUnlock()
	_, _ = m.db.Exec(`UPDATE terminal_sessions SET status=?,updated_at=?,exit_code=?,output=? WHERE id=? AND owner_id=?`, status, updatedAt.UTC().Format(time.RFC3339Nano), exit, output, id, ownerID)
}
func (m *Manager) persistSnapshot(r *record) {
	if m.db == nil || r == nil {
		return
	}
	m.mu.RLock()
	id, ownerID, title, cwd, scope, workspaceRoot, status, createdAt, updatedAt, output := r.ID, r.ownerID, r.Title, r.CWD, r.Scope, r.WorkspaceRoot, r.Status, r.CreatedAt, r.UpdatedAt, r.output
	var exit any
	if r.ExitCode != nil {
		exit = *r.ExitCode
	}
	m.mu.RUnlock()
	_, _ = m.db.Exec(`INSERT OR REPLACE INTO terminal_sessions(id,owner_id,title,cwd,scope,workspace_root,status,created_at,updated_at,exit_code,output) VALUES(?,?,?,?,?,?,?,?,?,?,?)`, id, ownerID, title, cwd, scope, nullableTerminalRoot(workspaceRoot), status, createdAt.UTC().Format(time.RFC3339Nano), updatedAt.UTC().Format(time.RFC3339Nano), exit, output)
}

func (m *Manager) reapIdle() {
	interval := time.Minute
	if m.idle < interval {
		interval = m.idle
	}
	if interval < time.Second {
		interval = time.Second
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-m.stop:
			return
		case <-ticker.C:
			m.mu.RLock()
			ids := []string{}
			now := time.Now()
			for id, r := range m.items {
				if len(r.clients) == 0 && !r.lastDetached.IsZero() && now.Sub(r.lastDetached) >= m.idle {
					ids = append(ids, id)
				}
			}
			m.mu.RUnlock()
			for _, id := range ids {
				m.Dispose(id)
			}
		}
	}
}

func (m *Manager) cwd(input string) (string, error) {
	if input == "" {
		input = "."
	}
	var target string
	if strings.HasPrefix(input, "~/") {
		home, _ := os.UserHomeDir()
		target = filepath.Join(home, input[2:])
	} else if input == "~" {
		target, _ = os.UserHomeDir()
	} else if filepath.IsAbs(input) {
		target = input
	} else {
		target = filepath.Join(m.root, input)
	}
	target, err := filepath.Abs(target)
	if err != nil {
		return "", err
	}
	info, err := os.Stat(target)
	if err != nil {
		return "", fmt.Errorf("terminal cwd: %w", err)
	}
	if !info.IsDir() {
		return "", errors.New("terminal cwd is not a directory")
	}
	return filepath.EvalSymlinks(target)
}
func within(root, target string) bool {
	rel, err := filepath.Rel(root, target)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel)
}
func (m *Manager) Create(cwd, title, scope, workspaceRoot string) (Info, error) {
	if scope != "project" {
		scope = "general"
	}
	target, err := m.cwd(cwd)
	if err != nil {
		return Info{}, err
	}
	root := ""
	if scope == "project" {
		if workspaceRoot == "" {
			return Info{}, errors.New("Project terminal requires a workspace root")
		}
		root, err = m.cwd(workspaceRoot)
		if err != nil {
			return Info{}, err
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
	if len(m.items)+m.pending >= 64 {
		m.mu.Unlock()
		return Info{}, errors.New("maximum number of terminal sessions reached")
	}
	m.pending++
	if strings.TrimSpace(title) == "" {
		title = fmt.Sprintf("Terminal %d", len(m.items)+m.pending)
	}
	m.mu.Unlock()
	env := os.Environ()
	clean := make([]string, 0, len(env)+3)
	for _, v := range env {
		key, _, _ := strings.Cut(v, "=")
		switch key {
		case "MCP_TRANSPORT", "MCP_HTTP_HOST", "MCP_HTTP_PORT", "MCP_HTTP_PATH":
			continue
		}
		clean = append(clean, v)
	}
	clean = append(clean, "TERM=xterm-256color", "COLORTERM=truecolor")
	shell := strings.TrimSpace(os.Getenv("SHELL"))
	if shell == "" {
		shell = "/bin/sh"
	}
	scoped := buildScopedCommand(shell, []string{"-i"}, "Terminal", clean, scopesAvailable())
	cmd := exec.Command(scoped.command, scoped.args...)
	cmd.Dir = target
	cmd.Env = scoped.env
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	file, err := pty.StartWithSize(cmd, &pty.Winsize{Cols: 120, Rows: 30})
	if err != nil {
		m.mu.Lock()
		m.pending--
		m.mu.Unlock()
		return Info{}, fmt.Errorf("start terminal: %w", err)
	}
	now := time.Now().UTC()
	r := &record{Info: Info{ID: uuid.NewString(), Title: title, CWD: target, Scope: scope, WorkspaceRoot: root, Status: "running", CreatedAt: now, UpdatedAt: now}, cmd: cmd, file: file, clients: map[*socket]bool{}, done: make(chan struct{}), exited: make(chan struct{}), ownerID: m.ownerID}
	r.managed = managedprocess.Register(m.bus, cmd.Process.Pid, "terminal", title, target)
	if m.db != nil {
		_, err = m.db.Exec(`INSERT INTO terminal_sessions(id,owner_id,title,cwd,scope,workspace_root,status,created_at,updated_at,output) VALUES(?,?,?,?,?,?,?,?,?,?)`, r.ID, m.ownerID, r.Title, r.CWD, r.Scope, nullableTerminalRoot(r.WorkspaceRoot), r.Status, now.Format(time.RFC3339Nano), now.Format(time.RFC3339Nano), "")
		if err != nil {
			_ = file.Close()
			_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
			_ = cmd.Wait()
			m.mu.Lock()
			m.pending--
			m.mu.Unlock()
			return Info{}, fmt.Errorf("persist terminal: %w", err)
		}
	}
	m.mu.Lock()
	m.pending--
	if m.closed {
		m.mu.Unlock()
		_ = file.Close()
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		return Info{}, errors.New("terminal manager is closed")
	}
	m.items[r.ID] = r
	m.mu.Unlock()
	go m.readOutput(r)
	go m.wait(r)
	return r.Info, nil
}
func nullableTerminalRoot(root string) any {
	if root == "" {
		return nil
	}
	return root
}

func (m *Manager) List(scope, root string) []Info {
	var normalized string
	if root != "" {
		var err error
		normalized, err = m.cwd(root)
		if err != nil {
			return []Info{}
		}
	}
	m.mu.RLock()
	out := make([]Info, 0, len(m.items))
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
	for i := 0; i < len(out); i++ {
		for j := i + 1; j < len(out); j++ {
			if out[j].CreatedAt.After(out[i].CreatedAt) {
				out[i], out[j] = out[j], out[i]
			}
		}
	}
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
	clients := make([]*socket, 0, len(r.clients))
	for c := range r.clients {
		clients = append(clients, c)
	}
	r.clients = map[*socket]bool{}
	m.mu.Unlock()
	if r.file != nil {
		_ = r.file.Close()
	}
	running := r.cmd != nil
	if running {
		select {
		case <-r.exited:
			running = false
		default:
		}
	}
	if running {
		if r.managed == nil || !managedprocess.Stop(r.managed.ID()) {
			_ = syscall.Kill(-r.cmd.Process.Pid, syscall.SIGTERM)
		}
	}
	if m.db != nil {
		_, _ = m.db.Exec(`DELETE FROM terminal_sessions WHERE id=? AND owner_id=?`, id, r.ownerID)
	}
	for _, c := range clients {
		c.close(websocket.CloseNormalClosure, "Terminal disposed")
	}
	if running {
		go func() {
			select {
			case <-r.done:
				return
			case <-time.After(2 * time.Second):
				select {
				case <-r.exited:
					return
				default:
					_ = syscall.Kill(-r.cmd.Process.Pid, syscall.SIGKILL)
				}
			}
		}()
	}
	return true
}
func (m *Manager) DisposeByProcessID(processID string) bool {
	m.mu.RLock()
	id := ""
	for key, r := range m.items {
		if r.managed != nil && r.managed.ID() == processID {
			id = key
			break
		}
	}
	m.mu.RUnlock()
	if id == "" {
		return false
	}
	return m.Dispose(id)
}
func (m *Manager) DisposeAll() {
	m.mu.Lock()
	m.closed = true
	m.stopOnce.Do(func() { close(m.stop) })
	ids := make([]string, 0, len(m.items))
	for id, r := range m.items {
		if r.cmd != nil {
			ids = append(ids, id)
		}
	}
	m.mu.Unlock()
	records := make([]*record, 0, len(ids))
	for _, id := range ids {
		m.mu.RLock()
		r := m.items[id]
		m.mu.RUnlock()
		if r != nil && r.cmd != nil {
			records = append(records, r)
		}
		m.Dispose(id)
	}
	for _, r := range records {
		select {
		case <-r.done:
		case <-time.After(2 * time.Second):
			_ = syscall.Kill(-r.cmd.Process.Pid, syscall.SIGKILL)
			<-r.done
		}
		m.mu.Lock()
		if r.Status == "running" {
			code := -1
			r.Status = "exited"
			r.ExitCode = &code
			r.UpdatedAt = time.Now().UTC()
		}
		m.mu.Unlock()
		m.persistSnapshot(r)
	}
}
func (m *Manager) readOutput(r *record) {
	buf := make([]byte, 8192)
	for {
		n, err := r.file.Read(buf)
		if n > 0 {
			m.broadcast(r, string(buf[:n]))
		}
		if err != nil {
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
		start := len(r.output) - maxOutput
		if escape := strings.Index(r.output[start:], "\x1b"); escape >= 0 {
			start += escape
		}
		r.output = r.output[start:]
	}
	r.UpdatedAt = time.Now().UTC()
	clients := make([]*socket, 0, len(r.clients))
	for c := range r.clients {
		clients = append(clients, c)
	}
	m.mu.Unlock()
	m.persist(r)
	for _, c := range clients {
		if err := c.write(map[string]any{"type": "output", "data": data}); err != nil {
			m.detach(r.ID, c)
		}
	}
}
func (m *Manager) wait(r *record) {
	defer close(r.done)
	err := r.cmd.Wait()
	if r.managed != nil {
		r.managed.Finish(err)
	}
	close(r.exited)
	code := 0
	if err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			code = exit.ExitCode()
		} else {
			code = -1
		}
	}
	m.mu.Lock()
	r.Status = "exited"
	r.ExitCode = &code
	r.UpdatedAt = time.Now().UTC()
	closed := r.closed
	clients := make([]*socket, 0, len(r.clients))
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
	if r == nil || r.Status != "running" {
		m.mu.RUnlock()
		return false
	}
	f := r.file
	m.mu.RUnlock()
	_, err := f.Write([]byte(data))
	return err == nil
}
func (m *Manager) resize(id string, cols, rows int) bool {
	if cols < 20 || cols > 300 || rows < 5 || rows > 100 {
		return false
	}
	m.mu.RLock()
	r := m.items[id]
	if r == nil || r.Status != "running" {
		m.mu.RUnlock()
		return false
	}
	f := r.file
	m.mu.RUnlock()
	return pty.Setsize(f, &pty.Winsize{Cols: uint16(cols), Rows: uint16(rows)}) == nil
}
func (m *Manager) detach(id string, c *socket) {
	m.mu.Lock()
	if r := m.items[id]; r != nil {
		delete(r.clients, c)
		if len(r.clients) == 0 {
			r.lastDetached = time.Now()
		}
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
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	id := r.URL.Query().Get("id")
	if _, ok := m.Get(id); !ok {
		http.Error(w, "Unknown terminal", http.StatusNotFound)
		return
	}
	conn, err := m.upgrader.Upgrade(w, r, nil)
	if err != nil {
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
	info := rec.Info
	output := rec.output
	if len(output) > 0 {
		i := 0
		for i < len(output) && (output[i] == ' ' || output[i] == '\t') {
			i++
		}
		if i < len(output) && output[i] == '\r' {
			i++
		}
		if i < len(output) && output[i] == '\n' {
			output = output[i+1:]
		}
	}
	m.mu.Unlock()
	_ = c.write(map[string]any{"type": "snapshot", "terminal": info, "output": output})
	conn.SetReadLimit(maxClientsMessage)
	for {
		_, data, err := conn.ReadMessage()
		if err != nil {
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
		http.Error(w, "unauthorized", http.StatusUnauthorized)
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
		workspaceRoot := r.URL.Query().Get("workspaceRoot")
		if workspaceRoot != "" {
			if _, err := m.cwd(workspaceRoot); err != nil {
				writeJSON(w, 400, map[string]any{"error": err.Error()})
				return
			}
		}
		writeJSON(w, http.StatusOK, map[string]any{"terminals": m.List(scope, workspaceRoot)})
	case path == "/api/terminals" && r.Method == http.MethodPost:
		var body struct {
			CWD           string `json:"cwd"`
			Title         string `json:"title"`
			Scope         string `json:"scope"`
			WorkspaceRoot string `json:"workspaceRoot"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16*1024)).Decode(&body); err != nil && err.Error() != "EOF" {
			writeJSON(w, 400, map[string]any{"error": "Invalid request body"})
			return
		}
		info, err := m.Create(body.CWD, body.Title, body.Scope, body.WorkspaceRoot)
		if err != nil {
			writeJSON(w, 400, map[string]any{"error": err.Error()})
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

// ProcessSnapshots exposes the terminal sessions that are owned by Toolsmith's
// managed-process inventory without changing the public terminal API payload.
func (m *Manager) ProcessSnapshots() []map[string]any {
	m.mu.RLock()
	defer m.mu.RUnlock()
	items := make([]map[string]any, 0, len(m.items))
	for _, r := range m.items {
		pid := 0
		if r.cmd != nil && r.cmd.Process != nil {
			pid = r.cmd.Process.Pid
		}
		status := r.Status
		items = append(items, map[string]any{"id": r.ID, "pid": pid, "source": "terminal", "kind": "terminal", "label": r.Title, "cwd": r.CWD, "status": status, "startedAt": r.CreatedAt.UTC().Format(time.RFC3339Nano), "stoppable": status == "running"})
	}
	return items
}
