package browser

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/gorilla/websocket"
)

const (
	DefaultCommandTimeout = 30 * time.Second
	DefaultAuthTimeout    = 10 * time.Second
	MaxIdentityLength     = 128
	MaxMessageBytes       = 32 << 20
)

type Socket interface {
	Send([]byte) error
	Close(code int, reason string) error
}

type ClientInfo struct {
	ClientID    string `json:"clientId"`
	Label       string `json:"label"`
	Version     string `json:"version"`
	ConnectedAt string `json:"connectedAt"`
}

type Caller struct {
	Name    string `json:"name"`
	Title   string `json:"title,omitempty"`
	Version string `json:"version,omitempty"`
	Icon    string `json:"icon,omitempty"`
}

type DispatchOptions struct {
	Client  string
	Timeout time.Duration
	Caller  *Caller
}
type pendingCommand struct {
	method string
	result chan commandResult
	timer  *time.Timer
}
type commandResult struct {
	value any
	err   error
}
type clientRecord struct {
	info     ClientInfo
	socket   Socket
	pending  map[string]*pendingCommand
	sequence uint64
}
type socketState struct {
	clientID  string
	authTimer *time.Timer
	request   *http.Request
}

type Manager struct {
	mu             sync.Mutex
	clients        map[string]*clientRecord
	sockets        map[Socket]*socketState
	sequence       uint64
	token          string
	db             *sql.DB
	commandTimeout time.Duration
	authTimeout    time.Duration
}

func NewManager(token string, db *sql.DB) *Manager {
	commandTimeout := DefaultCommandTimeout
	if raw := strings.TrimSpace(os.Getenv("TOOLSMITH_BROWSER_COMMAND_TIMEOUT_MS")); raw != "" {
		if ms, err := strconv.Atoi(raw); err == nil && ms > 0 {
			commandTimeout = time.Duration(ms) * time.Millisecond
		}
	}
	return &Manager{clients: map[string]*clientRecord{}, sockets: map[Socket]*socketState{}, token: strings.TrimSpace(token), db: db, commandTimeout: commandTimeout, authTimeout: DefaultAuthTimeout}
}
func (m *Manager) SetTimeouts(command, auth time.Duration) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if command > 0 {
		m.commandTimeout = command
	}
	if auth > 0 {
		m.authTimeout = auth
	}
}
func cleanIdentity(value any) string {
	text, ok := value.(string)
	if !ok {
		return ""
	}
	text = strings.TrimSpace(text)
	if len(text) > MaxIdentityLength {
		text = text[:MaxIdentityLength]
	}
	return text
}
func (m *Manager) Attach(socket Socket, request *http.Request) {
	m.mu.Lock()
	defer m.mu.Unlock()
	state := &socketState{request: request}
	state.authTimer = time.AfterFunc(m.authTimeout, func() {
		m.mu.Lock()
		_, exists := m.sockets[socket]
		authenticated := state.clientID != ""
		m.mu.Unlock()
		if exists && !authenticated {
			m.send(socket, map[string]any{"type": "auth_error", "error": "Authentication timed out."})
			_ = socket.Close(1008, "Authentication timed out")
		}
	})
	m.sockets[socket] = state
}
func (m *Manager) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	upgrader := websocket.Upgrader{ReadBufferSize: 4096, WriteBufferSize: 4096, CheckOrigin: func(*http.Request) bool { return true }}
	conn, err := upgrader.Upgrade(w, r, nil)
	if err != nil {
		return
	}
	conn.SetReadLimit(MaxMessageBytes)
	socket := &webSocket{conn: conn}
	m.Attach(socket, r)
	for {
		_, data, readErr := conn.ReadMessage()
		if readErr != nil {
			break
		}
		m.HandleMessage(socket, data, r.Context())
	}
	m.HandleClose(socket)
}

type webSocket struct {
	conn *websocket.Conn
	mu   sync.Mutex
}

func (s *webSocket) Send(data []byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	_ = s.conn.SetWriteDeadline(time.Now().Add(10 * time.Second))
	return s.conn.WriteMessage(websocket.TextMessage, data)
}
func (s *webSocket) Close(code int, reason string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	_ = s.conn.SetWriteDeadline(time.Now().Add(time.Second))
	_ = s.conn.WriteMessage(websocket.CloseMessage, websocket.FormatCloseMessage(code, reason))
	return s.conn.Close()
}
func (m *Manager) HandleMessage(socket Socket, raw []byte, ctx context.Context) {
	var payload map[string]any
	if err := json.Unmarshal(raw, &payload); err != nil {
		m.mu.Lock()
		state := m.sockets[socket]
		unauth := state != nil && state.clientID == ""
		m.mu.Unlock()
		if unauth {
			m.rejectAuth(socket, "First message must be a JSON auth message.")
		}
		return
	}
	m.mu.Lock()
	state := m.sockets[socket]
	if state == nil {
		m.mu.Unlock()
		return
	}
	authenticated := state.clientID != ""
	m.mu.Unlock()
	if payload["type"] == "ping" {
		m.send(socket, map[string]any{"type": "pong"})
		return
	}
	if !authenticated {
		m.authenticate(socket, payload)
		return
	}
	if payload["type"] == "result" {
		m.handleResult(socket, payload)
	}
}
func (m *Manager) authenticate(socket Socket, payload map[string]any) {
	clientID, token := cleanIdentity(payload["clientId"]), ""
	if v, ok := payload["token"].(string); ok {
		token = v
	}
	if payload["type"] != "auth" || clientID == "" || token == "" {
		m.rejectAuth(socket, "First message must be an auth message with token and clientId.")
		return
	}
	if !m.authorized(token, socket) {
		m.rejectAuth(socket, "Invalid or expired token.")
		return
	}
	m.mu.Lock()
	state := m.sockets[socket]
	if state == nil {
		m.mu.Unlock()
		return
	}
	if state.authTimer != nil {
		state.authTimer.Stop()
	}
	state.clientID = clientID
	label := cleanIdentity(payload["label"])
	if label == "" {
		label = clientID
	}
	version := cleanIdentity(payload["version"])
	previous := m.clients[clientID]
	if previous != nil && previous.socket != socket {
		m.rejectPendingLocked(previous, fmt.Sprintf("Browser extension '%s' reconnected.", previous.info.Label))
		_ = previous.socket.Close(1000, "Replaced by a newer connection")
	}
	m.sequence++
	m.clients[clientID] = &clientRecord{info: ClientInfo{ClientID: clientID, Label: label, Version: version, ConnectedAt: time.Now().UTC().Format(time.RFC3339Nano)}, socket: socket, pending: map[string]*pendingCommand{}, sequence: m.sequence}
	m.mu.Unlock()
	m.send(socket, map[string]any{"type": "auth_ok"})
}
func (m *Manager) authorized(token string, socket Socket) bool {
	if m.token != "" && len(token) == len(m.token) && subtle.ConstantTimeCompare([]byte(token), []byte(m.token)) == 1 {
		return true
	}
	if m.db == nil {
		return false
	}
	hash := sha256.Sum256([]byte(token))
	var scopes string
	var expires int64
	err := m.db.QueryRow("SELECT scopes,expires_at FROM oauth_tokens WHERE token_hash=? AND token_type='access'", hex.EncodeToString(hash[:])).Scan(&scopes, &expires)
	if err != nil || expires < time.Now().Unix() {
		return false
	}
	m.mu.Lock()
	state := m.sockets[socket]
	request := (*http.Request)(nil)
	if state != nil {
		request = state.request
	}
	m.mu.Unlock()
	if request == nil {
		return false
	}
	expectedResource := oauthResource(request)
	var resource string
	if err := m.db.QueryRow("SELECT resource FROM oauth_tokens WHERE token_hash=? AND token_type='access'", hex.EncodeToString(hash[:])).Scan(&resource); err != nil || resource != expectedResource {
		return false
	}
	var values []string
	if json.Unmarshal([]byte(scopes), &values) != nil {
		return false
	}
	for _, scope := range values {
		if scope == "mcp:tools" {
			return true
		}
	}
	return false
}
func oauthResource(request *http.Request) string {
	forwardedHost := strings.TrimSpace(strings.Split(request.Header.Get("X-Forwarded-Host"), ",")[0])
	host := forwardedHost
	if host == "" {
		host = strings.TrimSpace(request.Host)
	}
	forwardedProto := strings.ToLower(strings.TrimSpace(strings.Split(request.Header.Get("X-Forwarded-Proto"), ",")[0]))
	if forwardedProto == "" {
		if raw := request.Header.Get("CF-Visitor"); raw != "" {
			var v struct {
				Scheme string `json:"scheme"`
			}
			if json.Unmarshal([]byte(raw), &v) == nil {
				forwardedProto = strings.ToLower(v.Scheme)
			}
		}
	}
	origin := ""
	if forwardedProto == "https" && host != "" {
		origin = "https://" + host
	} else if request.TLS != nil && host != "" {
		origin = "https://" + host
	} else if forwardedHost == "" && request.Header.Get("X-Forwarded-Proto") == "" && request.Header.Get("CF-Visitor") == "" && host != "" && (host == "localhost" || strings.HasPrefix(host, "localhost:") || host == "127.0.0.1" || strings.HasPrefix(host, "127.0.0.1:") || strings.HasPrefix(host, "[::1]")) {
		origin = "http://" + host
	} else {
		fallback := strings.TrimSpace(os.Getenv("MCP_PUBLIC_URL"))
		parsed, err := url.Parse(fallback)
		if err != nil || parsed.Scheme != "https" || parsed.Host == "" || parsed.Path != "" && parsed.Path != "/" || parsed.RawQuery != "" || parsed.Fragment != "" {
			return ""
		}
		origin = parsed.Scheme + "://" + parsed.Host
	}
	parsed, err := url.Parse(origin)
	if err != nil || parsed.Host == "" || parsed.User != nil || parsed.Path != "" {
		return ""
	}
	path := os.Getenv("MCP_HTTP_PATH")
	if path == "" || !strings.HasPrefix(path, "/") {
		path = "/mcp"
	}
	return strings.TrimRight(origin, "/") + path
}
func (m *Manager) rejectAuth(socket Socket, message string) {
	m.send(socket, map[string]any{"type": "auth_error", "error": message})
	_ = socket.Close(1008, "Authentication failed")
	m.HandleClose(socket)
}
func (m *Manager) send(socket Socket, payload any) {
	data, err := json.Marshal(payload)
	if err == nil {
		_ = socket.Send(data)
	}
}
func (m *Manager) handleResult(socket Socket, payload map[string]any) {
	id, _ := payload["id"].(string)
	m.mu.Lock()
	state := m.sockets[socket]
	if state == nil || state.clientID == "" {
		m.mu.Unlock()
		return
	}
	record := m.clients[state.clientID]
	pending := recordPending(record, id)
	if pending != nil {
		delete(record.pending, id)
		pending.timer.Stop()
	}
	m.mu.Unlock()
	if pending == nil {
		return
	}
	if payload["ok"] == true {
		pending.result <- commandResult{value: payload["result"]}
	} else {
		message, _ := payload["error"].(string)
		if strings.TrimSpace(message) == "" {
			message = "Browser command failed in the extension."
		}
		pending.result <- commandResult{err: errors.New(message)}
	}
}
func recordPending(record *clientRecord, id string) *pendingCommand {
	if record == nil {
		return nil
	}
	return record.pending[id]
}
func (m *Manager) HandleClose(socket Socket) {
	m.mu.Lock()
	state := m.sockets[socket]
	delete(m.sockets, socket)
	if state != nil && state.authTimer != nil {
		state.authTimer.Stop()
	}
	if state == nil || state.clientID == "" {
		m.mu.Unlock()
		return
	}
	record := m.clients[state.clientID]
	if record == nil || record.socket != socket {
		m.mu.Unlock()
		return
	}
	delete(m.clients, state.clientID)
	m.rejectPendingLocked(record, fmt.Sprintf("Browser extension '%s' disconnected.", record.info.Label))
	m.mu.Unlock()
}
func (m *Manager) rejectPendingLocked(record *clientRecord, message string) {
	for id, p := range record.pending {
		p.timer.Stop()
		p.result <- commandResult{err: errors.New(message)}
		delete(record.pending, id)
	}
}
func (m *Manager) ListClients() []ClientInfo {
	m.mu.Lock()
	defer m.mu.Unlock()
	records := make([]*clientRecord, 0, len(m.clients))
	for _, record := range m.clients {
		records = append(records, record)
	}
	sort.Slice(records, func(i, j int) bool { return records[i].sequence > records[j].sequence })
	out := make([]ClientInfo, 0, len(records))
	for _, record := range records {
		out = append(out, record.info)
	}
	return out
}
func (m *Manager) Dispatch(ctx context.Context, method string, params map[string]any, options DispatchOptions) (any, error) {
	m.mu.Lock()
	record, err := m.resolveLocked(options.Client)
	if err != nil {
		m.mu.Unlock()
		return nil, err
	}
	timeout := options.Timeout
	if timeout <= 0 {
		timeout = m.commandTimeout
	}
	id := uuid.NewString()
	pending := &pendingCommand{method: method, result: make(chan commandResult, 1)}
	pending.timer = time.AfterFunc(timeout, func() {
		m.mu.Lock()
		if current := record.pending[id]; current == pending {
			delete(record.pending, id)
		}
		m.mu.Unlock()
		select {
		case pending.result <- commandResult{err: fmt.Errorf("Browser command '%s' timed out after %s waiting for extension '%s'.", method, timeout, record.info.Label)}:
		default:
		}
	})
	record.pending[id] = pending
	socket := record.socket
	m.mu.Unlock()
	message := map[string]any{"type": "command", "id": id, "method": method, "params": params}
	if options.Caller != nil {
		message["caller"] = options.Caller
	}
	data, _ := json.Marshal(message)
	if err := socket.Send(data); err != nil {
		m.mu.Lock()
		if record.pending[id] == pending {
			delete(record.pending, id)
			pending.timer.Stop()
		}
		m.mu.Unlock()
		return nil, fmt.Errorf("Browser extension '%s' is not reachable.", record.info.Label)
	}
	select {
	case result := <-pending.result:
		return result.value, result.err
	case <-ctx.Done():
		m.mu.Lock()
		if record.pending[id] == pending {
			delete(record.pending, id)
			pending.timer.Stop()
		}
		m.mu.Unlock()
		return nil, ctx.Err()
	}
}
func (m *Manager) resolveLocked(selector string) (*clientRecord, error) {
	if selector != "" {
		if record := m.clients[selector]; record != nil {
			return record, nil
		}
		matches := []*clientRecord{}
		for _, record := range m.clients {
			if record.info.Label == selector {
				matches = append(matches, record)
			}
		}
		if len(matches) == 1 {
			return matches[0], nil
		}
		if len(matches) > 1 {
			return nil, fmt.Errorf("Browser client label '%s' matches multiple connected extensions; pass a clientId instead.", selector)
		}
		return nil, fmt.Errorf("Browser client '%s' is not connected.", selector)
	}
	var latest *clientRecord
	for _, record := range m.clients {
		if latest == nil || record.sequence > latest.sequence {
			latest = record
		}
	}
	if latest == nil {
		return nil, errors.New("No browser extension is connected to Toolsmith. Open the Toolsmith extension and enable browser control, then retry.")
	}
	return latest, nil
}
func (m *Manager) DisposeAll() {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, record := range m.clients {
		m.rejectPendingLocked(record, "Toolsmith server is shutting down.")
		_ = record.socket.Close(1001, "Toolsmith server is shutting down")
	}
	m.clients = map[string]*clientRecord{}
	for socket, state := range m.sockets {
		if state.authTimer != nil {
			state.authTimer.Stop()
		}
		if state.clientID == "" {
			_ = socket.Close(1001, "Toolsmith server is shutting down")
		}
	}
	m.sockets = map[Socket]*socketState{}
}
