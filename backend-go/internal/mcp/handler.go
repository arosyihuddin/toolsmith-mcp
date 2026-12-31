package mcp

import (
	"crypto/subtle"
	"encoding/json"
	"io"
	"net/http"
	"strings"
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
	registry *Registry
	token    string
	name     string
	version  string
}

func NewServer(registry *Registry, token string) *Server {
	return &Server{registry: registry, token: token, name: "toolsmith-mcp-server", version: "0.13.7-go"}
}

func (s *Server) Handler() http.Handler { return http.HandlerFunc(s.serveHTTP) }

func (s *Server) serveHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != "POST" {
		w.Header().Set("Allow", "POST")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if s.token == "" {
		http.Error(w, "MCP API token is not configured", http.StatusServiceUnavailable)
		return
	}
	authParts := strings.Fields(r.Header.Get("Authorization"))
	provided := ""
	if len(authParts) == 2 && strings.EqualFold(authParts[0], "Bearer") {
		provided = authParts[1]
	}
	provided = strings.TrimSpace(provided)
	if provided == "" || len(provided) != len(s.token) || subtle.ConstantTimeCompare([]byte(provided), []byte(s.token)) != 1 {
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
		protocol := "2025-03-26"
		if params.ProtocolVersion == "2025-06-18" {
			protocol = params.ProtocolVersion
		}
		result = map[string]any{"protocolVersion": protocol, "capabilities": map[string]any{"tools": map[string]any{"listChanged": false}}, "serverInfo": map[string]string{"name": s.name, "version": s.version}}
	case "ping":
		result = map[string]any{}
	case "tools/list":
		tools := s.registry.List()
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
		value, err := s.registry.Call(r.Context(), params.Name, params.Arguments)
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

func (s *Server) writeRPC(w http.ResponseWriter, id, result any, err *rpcError) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_ = json.NewEncoder(w).Encode(response{JSONRPC: "2.0", ID: id, Result: result, Error: err})
}
