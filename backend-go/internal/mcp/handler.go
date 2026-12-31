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
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/arosyihuddin/toolsmith-mcp/backend-go/internal/controlplane"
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
	registry   *Registry
	token      string
	oauthDB    *sql.DB
	name       string
	version    string
	policy     *controlplane.Manager
	clientInfo sync.Map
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
	if r.Method != "POST" {
		w.Header().Set("Allow", "POST")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	provided := bearerToken(r.Header.Get("Authorization"))
	if !s.authorized(r, provided) {
		w.Header().Set("Cache-Control", "no-store")
		http.Error(w, "unauthorized", http.StatusUnauthorized)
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
	var result any
	var rpcErr *rpcError
	switch req.Method {
	case "initialize":
		var params struct {
			ProtocolVersion string         `json:"protocolVersion"`
			ClientInfo      map[string]any `json:"clientInfo"`
		}
		_ = json.Unmarshal(rawParams(req.Params), &params)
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
	expected := strings.TrimSpace(s.token)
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

// oauthResourceURL resolves the externally visible MCP resource URL.
// Forwarded headers are used only when the local reverse proxy supplies them;
// an explicit fallback must be a valid HTTPS origin.
func oauthResourceURL(r *http.Request) string {
	forwardedHost := strings.TrimSpace(strings.Split(r.Header.Get("X-Forwarded-Host"), ",")[0])
	host := forwardedHost
	if host == "" {
		host = strings.TrimSpace(r.Host)
	}
	forwardedProto := strings.ToLower(strings.TrimSpace(strings.Split(r.Header.Get("X-Forwarded-Proto"), ",")[0]))
	if forwardedProto == "" {
		var visitor struct {
			Scheme string `json:"scheme"`
		}
		if json.Unmarshal([]byte(r.Header.Get("CF-Visitor")), &visitor) == nil {
			forwardedProto = strings.ToLower(visitor.Scheme)
		}
	}
	origin := ""
	if forwardedProto == "https" && host != "" {
		origin = "https://" + host
	} else if r.TLS != nil && host != "" {
		origin = "https://" + host
	} else if forwardedHost == "" && r.Header.Get("X-Forwarded-Proto") == "" && r.Header.Get("CF-Visitor") == "" && host != "" && isLoopbackHost(host) {
		origin = "http://" + host
	} else {
		fallback := strings.TrimSpace(os.Getenv("MCP_PUBLIC_URL"))
		parsed, err := url.Parse(fallback)
		if err != nil || parsed.Scheme != "https" || parsed.Host == "" || parsed.User != nil || (parsed.Path != "" && parsed.Path != "/") || parsed.RawQuery != "" || parsed.Fragment != "" {
			return ""
		}
		origin = parsed.Scheme + "://" + parsed.Host
	}
	parsed, err := url.Parse(origin)
	if err != nil || parsed.Host == "" || parsed.User != nil || parsed.Path != "" || parsed.RawQuery != "" || parsed.Fragment != "" {
		return ""
	}
	path := os.Getenv("MCP_HTTP_PATH")
	if path == "" || !strings.HasPrefix(path, "/") {
		path = "/mcp"
	}
	return strings.TrimRight(origin, "/") + path
}

func isLoopbackHost(host string) bool {
	parsed, err := url.Parse("http://" + host)
	if err != nil || parsed.User != nil || parsed.Host == "" || parsed.Path != "" {
		return false
	}
	name := strings.Trim(parsed.Hostname(), "[]")
	return name == "localhost" || name == "127.0.0.1" || name == "::1"
}

func (s *Server) writeRPC(w http.ResponseWriter, id, result any, err *rpcError) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_ = json.NewEncoder(w).Encode(response{JSONRPC: "2.0", ID: id, Result: result, Error: err})
}
