package mcp

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/arosyihuddin/toolsmith-mcp/backend-go/internal/apitoken"
	"io"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/arosyihuddin/toolsmith-mcp/backend-go/internal/controlplane"
	"github.com/arosyihuddin/toolsmith-mcp/backend-go/internal/oauthresource"
	"github.com/google/uuid"
)

const maxRequestBytes = 1 << 20

type request struct {
	JSONRPC string                     `json:"jsonrpc"`
	ID      json.RawMessage            `json:"id"`
	Method  string                     `json:"method"`
	Params  map[string]json.RawMessage `json:"params"`
}

type response struct {
	JSONRPC string    `json:"jsonrpc"`
	ID      any       `json:"id"`
	Result  any       `json:"result,omitempty"`
	Error   *rpcError `json:"error,omitempty"`
}
type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

type Server struct {
	registry    *Registry
	token       string
	oauthDB     *sql.DB
	name        string
	version     string
	policy      *controlplane.Manager
	clientInfo  sync.Map
	connections sync.Map
}

func NewServer(registry *Registry, token string, managers ...*controlplane.Manager) *Server {
	return newServer(registry, token, nil, managers...)
}

// NewServerWithOAuthDB enables the same persisted OAuth access-token checks as
// the existing OAuth token contract while retaining the internal API-token fallback.
func NewServerWithOAuthDB(registry *Registry, token string, db *sql.DB, managers ...*controlplane.Manager) *Server {
	return newServer(registry, token, db, managers...)
}

func newServer(registry *Registry, token string, db *sql.DB, managers ...*controlplane.Manager) *Server {
	s := &Server{registry: registry, token: strings.TrimSpace(token), oauthDB: db, name: "toolsmith-mcp-server", version: "0.13.7-go"}
	if len(managers) > 0 {
		s.policy = managers[0]
	}
	return s
}

func (s *Server) Handler() http.Handler { return http.HandlerFunc(s.serveHTTP) }

func (s *Server) serveHTTP(w http.ResponseWriter, r *http.Request) {
	provided := bearerToken(r.Header.Get("Authorization"))
	if !s.authorized(r, provided) {
		w.Header().Set("Cache-Control", "no-store")
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	if r.Method == http.MethodDelete {
		session := strings.TrimSpace(r.Header.Get("Mcp-Session-Id"))
		if session == "" {
			http.Error(w, "Mcp-Session-Id required", http.StatusBadRequest)
			return
		}
		now := time.Now().UTC().Format(time.RFC3339Nano)
		if s.oauthDB != nil {
			_, _ = s.oauthDB.ExecContext(r.Context(), `UPDATE mcp_connections SET disconnected_at=?,last_activity_at=?,close_reason='client_closed' WHERE id=? AND disconnected_at IS NULL`, now, now, session)
		}
		s.connections.Delete(session)
		s.clientInfo.Delete(session)
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(http.StatusOK)
		return
	}
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", "POST, DELETE")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if r.Body == nil {
		http.Error(w, "empty request", http.StatusBadRequest)
		return
	}
	body := http.MaxBytesReader(w, r.Body, maxRequestBytes)
	defer body.Close()
	raw, err := io.ReadAll(body)
	if err != nil {
		http.Error(w, "invalid request body", http.StatusRequestEntityTooLarge)
		return
	}
	var req request
	if err := json.Unmarshal(raw, &req); err != nil || req.JSONRPC != "2.0" || req.Method == "" {
		s.writeRPC(w, nil, nil, &rpcError{Code: -32600, Message: "Invalid Request"})
		return
	}
	if len(req.ID) == 0 || string(req.ID) == "null" {
		if strings.HasPrefix(req.Method, "notifications/") {
			w.WriteHeader(http.StatusAccepted)
			return
		}
		s.writeRPC(w, nil, nil, &rpcError{Code: -32600, Message: "Invalid Request"})
		return
	}
	var id any
	if err := json.Unmarshal(req.ID, &id); err != nil {
		s.writeRPC(w, nil, nil, &rpcError{Code: -32600, Message: "Invalid Request"})
		return
	}
	s.touchConnection(r)
	var result any
	var rpcErr *rpcError
	switch req.Method {
	case "initialize":
		var params struct {
			ProtocolVersion string         `json:"protocolVersion"`
			ClientInfo      map[string]any `json:"clientInfo"`
		}
		_ = json.Unmarshal(rawParams(req.Params), &params)
		s.recordConnection(w, r, params.ProtocolVersion, params.ClientInfo)
		if caller := browserCallerFromClientInfo(params.ClientInfo); caller != nil {
			s.clientInfo.Store(mcpClientKey(r), caller)
		}
		protocol := "2025-03-26"
		if params.ProtocolVersion == "2025-06-18" {
			protocol = params.ProtocolVersion
		}
		result = map[string]any{"protocolVersion": protocol, "capabilities": map[string]any{"tools": map[string]any{"listChanged": false}}, "serverInfo": map[string]string{"name": s.name, "version": s.version}}
	case "ping":
		result = map[string]any{}
	case "tools/list":
		if err := s.registry.RefreshUpstream(r.Context()); err != nil {
			rpcErr = &rpcError{Code: -32603, Message: "Upstream discovery failed"}
			break
		}
		tools := s.registry.List()
		if s.policy != nil {
			visible := make([]Tool, 0, len(tools))
			for _, tool := range tools {
				p, err := s.policy.Policy(r.Context(), tool.Name, s.registry.Risk(tool.Name))
				if err != nil {
					rpcErr = &rpcError{Code: -32603, Message: "Control-plane lookup failed"}
					break
				}
				if p.Exposed {
					visible = append(visible, tool)
				}
			}
			tools = visible
		}
		result = map[string]any{"tools": tools}
	case "tools/call":
		var params struct {
			Name      string         `json:"name"`
			Arguments map[string]any `json:"arguments"`
		}
		if err := json.Unmarshal(rawParams(req.Params), &params); err != nil || params.Name == "" {
			rpcErr = &rpcError{Code: -32602, Message: "Invalid params"}
			break
		}
		if params.Arguments == nil {
			params.Arguments = map[string]any{}
		}
		value, err := s.callTool(r, id, params.Name, params.Arguments)
		if err != nil {
			result = map[string]any{"content": []map[string]string{{"type": "text", "text": err.Error()}}, "isError": true}
		} else if existing, ok := value.(map[string]any); ok {
			if _, hasContent := existing["content"]; hasContent {
				result = existing
			} else {
				result = toolTextResult(value)
			}
		} else {
			result = toolTextResult(value)
		}
	default:
		rpcErr = &rpcError{Code: -32601, Message: "Method not found"}
	}
	s.writeRPC(w, id, result, rpcErr)
}

func (s *Server) recordConnection(w http.ResponseWriter, r *http.Request, protocol string, info map[string]any) {
	if s.oauthDB == nil {
		return
	}
	key := mcpClientKey(r)
	providedSession := strings.TrimSpace(r.Header.Get("Mcp-Session-Id"))
	if providedSession != "" {
		if existing, ok := s.connections.Load(key); ok {
			s.touchConnection(r)
			_ = existing
			return
		}
	}
	name, _ := info["name"].(string)
	version, _ := info["version"].(string)
	auth := "api_token"
	var oauthClient any
	provided := bearerToken(r.Header.Get("Authorization"))
	if provided != "" && provided != s.token {
		hash := sha256.Sum256([]byte(provided))
		var clientID string
		if err := s.oauthDB.QueryRowContext(r.Context(), `SELECT client_id FROM oauth_tokens WHERE token_hash=? AND expires_at>?`, hex.EncodeToString(hash[:]), time.Now().Unix()).Scan(&clientID); err == nil {
			auth = "oauth"
			oauthClient = clientID
		}
	}
	id := strings.TrimSpace(r.Header.Get("Mcp-Session-Id"))
	if id == "" {
		id = uuid.NewString()
		w.Header().Set("Mcp-Session-Id", id)
		r.Header.Set("Mcp-Session-Id", id)
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	_, err := s.oauthDB.ExecContext(r.Context(), `INSERT INTO mcp_connections(id,transport,client_name,client_version,protocol_version,user_agent,origin,remote_address,auth,oauth_client_id,connected_at,last_activity_at) VALUES(?,'http',?,?,?,?,?,?,?,?,?,?)`, id, nullText(name), nullText(version), nullText(protocol), nullText(r.UserAgent()), nullText(r.Header.Get("Origin")), nullText(r.RemoteAddr), auth, oauthClient, now, now)
	if err == nil {
		s.connections.Store(key, id)
		s.connections.Store(id, id)
		s.connections.Store(r.RemoteAddr, id)
	}
}
func (s *Server) touchConnection(r *http.Request) {
	if s.oauthDB == nil {
		return
	}
	if value, ok := s.connections.Load(mcpClientKey(r)); ok {
		_, _ = s.oauthDB.ExecContext(r.Context(), `UPDATE mcp_connections SET last_activity_at=? WHERE id=? AND disconnected_at IS NULL`, time.Now().UTC().Format(time.RFC3339Nano), value)
	}
}
func nullText(value string) any {
	if strings.TrimSpace(value) == "" {
		return nil
	}
	if len(value) > 512 {
		value = value[:512]
	}
	return value
}

func mcpClientKey(r *http.Request) string {
	if id := strings.TrimSpace(r.Header.Get("Mcp-Session-Id")); id != "" {
		return id
	}
	return r.RemoteAddr
}
func (s *Server) callContext(r *http.Request) context.Context {
	ctx := context.WithValue(r.Context(), sessionContextKey{}, mcpClientKey(r))
	if value, ok := s.clientInfo.Load(mcpClientKey(r)); ok {
		ctx = context.WithValue(ctx, browserCallerContextKey{}, value)
	}
	return ctx
}

func Risk(name string) string { return toolRisk(name) }

func toolRisk(name string) string {
	switch name {
	case "read", "find", "grep", "fs_find", "fs_grep", "system_info", "hardware_info", "capabilities", "window_list", "window_active", "app_list", "screenshot", "brave_container_list":
		return "low"
	case "bash", "write", "browser_upload_file", "browser_fill_credential":
		return "high"
	case "browser_tab_list", "browser_snapshot", "browser_inspect_dom", "browser_downloads", "browser_screenshot", "browser_get_text", "browser_list_credentials":
		return "low"
	default:
		return "medium"
	}
}

func (s *Server) callTool(r *http.Request, requestID any, name string, args map[string]any) (any, error) {
	if err := s.registry.Validate(name, args); err != nil {
		return nil, err
	}
	if s.policy == nil {
		if s.registry.Risk(name) == "high" {
			return nil, errors.New("mutating tool is disabled because the Toolsmith control-plane is unavailable")
		}
		return s.registry.Call(s.callContext(r), name, args)
	}
	policy, err := s.policy.Policy(r.Context(), name, s.registry.Risk(name))
	if err != nil {
		return nil, fmt.Errorf("control-plane policy unavailable: %w", err)
	}
	if !policy.Exposed {
		return nil, fmt.Errorf("tool '%s' is not exposed", name)
	}
	logID, err := s.policy.LogStart(r.Context(), fmt.Sprint(requestID), r.Header.Get("Mcp-Session-Id"), name, args)
	if err != nil {
		return nil, fmt.Errorf("cannot record tool call: %w", err)
	}
	started := time.Now()
	finish := func(status, approval, message, result string) {
		_ = s.policy.LogUpdate(context.Background(), logID, status, approval, message, result, time.Since(started).Milliseconds())
	}
	decision := s.policy.Decide(policy, args)
	if decision == controlplane.ActionApproval && name == "sudo_exec" && s.policy.RootCommandRuleMatch(r.Context(), args) {
		decision = controlplane.ActionAllow
	}
	if decision == controlplane.ActionBlock {
		message := fmt.Sprintf("Tool '%s' is blocked by the Toolsmith permission policy.", name)
		finish("error", "", message, message)
		return nil, errors.New(message)
	}
	if decision == controlplane.ActionApproval {
		reason := "Tool permission policy requires approval before execution."
		if policy.Permission == controlplane.Custom {
			reason = "Custom permission rule requires approval."
		}
		approved, status, approvalErr := s.policy.RequestApproval(r.Context(), name, args, s.registry.Risk(name), r.Header.Get("Mcp-Session-Id"), fmt.Sprint(requestID), reason, 10*time.Minute)
		if approvalErr != nil || !approved {
			message := "Operation was not approved."
			switch status {
			case "denied":
				message = "Approval denied by user."
			case "expired":
				message = "Approval expired."
			case "cancelled":
				message = "Approval cancelled."
			}
			finish("error", status, message, message)
			if approvalErr != nil {
				return nil, approvalErr
			}
			return nil, errors.New(message)
		}
		_ = s.policy.LogUpdate(r.Context(), logID, "running", "approved", "", "", 0)
	} else {
		_ = s.policy.LogUpdate(r.Context(), logID, "running", "", "", "", 0)
	}
	value, err := s.registry.Call(s.callContext(r), name, args)
	if err != nil {
		finish("error", "", err.Error(), err.Error())
		return nil, err
	}
	encoded, _ := json.Marshal(value)
	serialized := string(encoded)
	if len(serialized) > 20000 {
		serialized = serialized[:20000] + "…"
	}
	finish("success", "", "", serialized)
	return value, nil
}

func toolTextResult(value any) map[string]any {
	encoded, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		encoded = []byte(`null`)
	}
	return map[string]any{"content": []map[string]string{{"type": "text", "text": string(encoded)}}}
}

func rawParams(params map[string]json.RawMessage) []byte {
	if raw, ok := params[""]; ok {
		return raw
	}
	// The request's params object is reconstructed from its raw fields.
	encoded, err := json.Marshal(params)
	if err != nil {
		return []byte("{}")
	}
	return encoded
}

func bearerToken(header string) string {
	parts := strings.Fields(header)
	if len(parts) != 2 || !strings.EqualFold(parts[0], "Bearer") {
		return ""
	}
	return strings.TrimSpace(parts[1])
}

func (s *Server) authorized(r *http.Request, token string) bool {
	if token == "" {
		return false
	}
	if s.oauthDB != nil && s.validOAuthAccessToken(r, token) {
		return true
	}
	expected := apitoken.Current(s.token)
	if expected == "" {
		return false
	}
	providedBytes, expectedBytes := []byte(token), []byte(expected)
	return len(providedBytes) == len(expectedBytes) && subtle.ConstantTimeCompare(providedBytes, expectedBytes) == 1
}

func (s *Server) validOAuthAccessToken(r *http.Request, token string) bool {
	hash := sha256.Sum256([]byte(token))
	var scopes, resource string
	var expiresAt int64
	err := s.oauthDB.QueryRowContext(r.Context(), `SELECT scopes,resource,expires_at FROM oauth_tokens WHERE token_hash=? AND token_type='access'`, hex.EncodeToString(hash[:])).Scan(&scopes, &resource, &expiresAt)
	if err != nil || expiresAt < time.Now().Unix() || resource == "" || resource != oauthResourceURL(r) {
		return false
	}
	var granted []string
	if json.Unmarshal([]byte(scopes), &granted) != nil {
		return false
	}
	for _, scope := range granted {
		if scope == "mcp:tools" {
			return true
		}
	}
	return false
}

// oauthResourceURL resolves the canonical external MCP resource URL.
func oauthResourceURL(r *http.Request) string {
	return oauthresource.Resolve(r, os.Getenv("MCP_PUBLIC_URL"), os.Getenv("MCP_HTTP_PATH"))
}

func (s *Server) writeRPC(w http.ResponseWriter, id, result any, err *rpcError) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_ = json.NewEncoder(w).Encode(response{JSONRPC: "2.0", ID: id, Result: result, Error: err})
}
