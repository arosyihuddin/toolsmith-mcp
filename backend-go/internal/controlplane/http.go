package controlplane

import (
	"crypto/subtle"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strings"
)

type API struct {
	manager *Manager
	token   string
	tools   map[string]string
	fields  map[string]map[string]bool
}

func NewAPI(m *Manager, token string, tools map[string]string, fields ...map[string]map[string]bool) http.Handler {
	a := &API{manager: m, token: token, tools: tools}
	if len(fields) > 0 {
		a.fields = fields[0]
	}
	return a
}
func (a *API) validateRule(rule *Rule, names []string) error {
	if rule == nil {
		return nil
	}
	if !validRule(*rule) {
		return fmt.Errorf("Invalid custom permission rule")
	}
	for _, condition := range rule.Conditions {
		if !strings.HasPrefix(condition.Field, "args.") {
			continue
		}
		path := strings.TrimPrefix(condition.Field, "args.")
		for _, name := range names {
			if a.fields != nil && !a.fields[name][path] {
				return fmt.Errorf("Field %s is not available on tool %s", condition.Field, name)
			}
		}
	}
	return nil
}
func (a *API) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if a.token == "" {
		http.Error(w, "API token is not configured", 503)
		return
	}
	parts := strings.Fields(r.Header.Get("Authorization"))
	if len(parts) != 2 || !strings.EqualFold(parts[0], "Bearer") || len(parts[1]) != len(a.token) || subtle.ConstantTimeCompare([]byte(parts[1]), []byte(a.token)) != 1 {
		http.Error(w, "unauthorized", 401)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	path := strings.TrimSuffix(r.URL.Path, "/")
	switch {
	case path == "/api/tools" && r.Method == http.MethodGet:
		out := a.toolPolicies(r)
		writeJSON(w, 200, map[string]any{"tools": out})
	case strings.HasPrefix(path, "/api/tools/sections/") && strings.HasSuffix(path, "/permission") && r.Method == http.MethodPatch:
		sectionText := strings.TrimSuffix(strings.TrimPrefix(path, "/api/tools/sections/"), "/permission")
		var body struct {
			Permission Mode  `json:"permission"`
			CustomRule *Rule `json:"customRule"`
		}
		if !readJSON(w, r, &body) {
			return
		}
		section := Section(sectionText)
		names := []string{}
		for name, risk := range a.tools {
			if sectionFor(risk) == section {
				names = append(names, name)
			}
		}
		if err := a.validateRule(body.CustomRule, names); err != nil {
			writeJSON(w, 400, map[string]any{"error": err.Error()})
			return
		}
		if err := a.manager.SetSection(r.Context(), section, body.Permission, body.CustomRule, a.tools); err != nil {
			writeJSON(w, 400, map[string]any{"error": err.Error()})
			return
		}
		writeJSON(w, 200, map[string]any{"tools": a.toolPolicies(r)})
	case strings.HasPrefix(path, "/api/tools/") && r.Method == http.MethodPatch:
		name := strings.TrimPrefix(path, "/api/tools/")
		if _, ok := a.tools[name]; !ok {
			writeJSON(w, 404, map[string]any{"error": "Unknown tool"})
			return
		}
		var body struct {
			Exposed    *bool           `json:"exposed"`
			Permission json.RawMessage `json:"permission"`
			CustomRule *Rule           `json:"customRule"`
		}
		if !readJSON(w, r, &body) {
			return
		}
		if body.Exposed == nil && body.Permission == nil && body.CustomRule == nil {
			writeJSON(w, 400, map[string]any{"error": "No tool setting provided"})
			return
		}
		var permission *Mode
		if len(body.Permission) > 0 && string(body.Permission) != "null" {
			var mode Mode
			if err := json.Unmarshal(body.Permission, &mode); err != nil || !validMode(string(mode)) {
				writeJSON(w, 400, map[string]any{"error": "Invalid permission mode"})
				return
			}
			permission = &mode
		}
		if err := a.validateRule(body.CustomRule, []string{name}); err != nil {
			writeJSON(w, 400, map[string]any{"error": err.Error()})
			return
		}
		var setErr error
		if len(body.Permission) > 0 && string(body.Permission) == "null" {
			setErr = a.manager.SetTool(r.Context(), name, body.Exposed, nil, body.CustomRule)
			if setErr == nil {
				setErr = a.manager.ClearToolPermission(r.Context(), name)
			}
		} else {
			setErr = a.manager.SetTool(r.Context(), name, body.Exposed, permission, body.CustomRule)
		}
		if setErr != nil {
			writeJSON(w, 400, map[string]any{"error": setErr.Error()})
			return
		}
		p, e := a.manager.Policy(r.Context(), name, a.tools[name])
		if e != nil {
			writeJSON(w, 500, map[string]any{"error": e.Error()})
			return
		}
		writeJSON(w, 200, map[string]any{"tool": p})
	case path == "/api/approvals" && r.Method == http.MethodGet:
		writeJSON(w, 200, map[string]any{"approvals": a.manager.ListApprovals()})
	case path == "/api/approvals/clear" && r.Method == http.MethodPost:
		a.manager.ClearApprovals()
		writeJSON(w, 200, map[string]any{"approvals": a.manager.ListApprovals()})
	case strings.HasPrefix(path, "/api/approvals/") && r.Method == http.MethodPost:
		p := strings.Split(strings.TrimPrefix(path, "/api/approvals/"), "/")
		if len(p) != 2 || (p[1] != "approve" && p[1] != "deny") {
			writeJSON(w, 400, map[string]any{"error": "Invalid approval action"})
			return
		}
		yes := p[1] == "approve"
		if !a.manager.Approve(p[0], yes) {
			writeJSON(w, 404, map[string]any{"error": "Approval not found or no longer pending"})
			return
		}
		for _, item := range a.manager.ListApprovals() {
			if item.ID == p[0] {
				writeJSON(w, 200, map[string]any{"approval": item})
				return
			}
		}
		writeJSON(w, 404, map[string]any{"error": "Approval not found"})
	case path == "/api/tool-calls" && r.Method == http.MethodGet:
		logs, e := a.manager.Logs(r.Context(), 50)
		if e != nil {
			writeJSON(w, 500, map[string]any{"error": e.Error()})
			return
		}
		writeJSON(w, 200, map[string]any{"logs": logs})
	default:
		http.NotFound(w, r)
	}
}
func readJSON(w http.ResponseWriter, r *http.Request, dst any) bool {
	b, e := io.ReadAll(http.MaxBytesReader(w, r.Body, 64<<10))
	if e != nil {
		writeJSON(w, 413, map[string]any{"error": "Request too large"})
		return false
	}
	if e = json.Unmarshal(b, dst); e != nil {
		writeJSON(w, 400, map[string]any{"error": "Invalid JSON"})
		return false
	}
	return true
}
func writeJSON(w http.ResponseWriter, status int, v any) {
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func (a *API) toolPolicies(r *http.Request) []ToolPolicy {
	out := []ToolPolicy{}
	for name, risk := range a.tools {
		p, e := a.manager.Policy(r.Context(), name, risk)
		if e == nil {
			out = append(out, p)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}
