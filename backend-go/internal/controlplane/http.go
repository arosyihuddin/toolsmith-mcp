package controlplane

import (
	"context"
	"crypto/subtle"
	"database/sql"
	"encoding/json"
	"fmt"
	"github.com/arosyihuddin/toolsmith-mcp/backend-go/internal/apitoken"

	"io"
	"net/http"
	"sort"
	"strings"
	"sync"
)

type ToolMetadata struct {
	Group       string
	Category    string
	Description string
	InputFields []InputField
}

type API struct {
	mu            sync.RWMutex
	upstreamNames map[string]bool
	manager       *Manager
	token         string
	tools         map[string]string
	fields        map[string]map[string]bool
	metadata      map[string]ToolMetadata
}

func NewAPI(m *Manager, token string, tools map[string]string, fields ...map[string]map[string]bool) *API {
	a := &API{manager: m, token: token, tools: tools, upstreamNames: map[string]bool{}, metadata: map[string]ToolMetadata{}}
	for name := range tools {
		if strings.Contains(name, "__") {
			a.upstreamNames[name] = true
		}
	}
	if len(fields) > 0 {
		a.fields = fields[0]
	}
	return a
}
func (a *API) SetCatalogMetadata(metadata map[string]ToolMetadata) {
	a.mu.Lock()
	defer a.mu.Unlock()
	for name, item := range metadata {
		a.metadata[name] = item
	}
}

func groupForTool(name string) string {
	switch {
	case name == "read" || name == "write" || name == "edit" || name == "bash" || name == "find" || name == "grep":
		return "Toolsmith"
	case name == "system_info" || name == "hardware_info" || name == "capabilities":
		return "System"
	case name == "fs_find" || name == "fs_grep":
		return "Filesystem"
	case strings.HasPrefix(name, "window_") || name == "app_list" || strings.HasPrefix(name, "mouse_") || strings.HasPrefix(name, "keyboard_") || name == "shortcut" || name == "screenshot":
		return "Computer"
	case strings.HasPrefix(name, "brave_container_"):
		return "Brave"
	case strings.HasPrefix(name, "tunnel_"):
		return "Cloudflare Tunnel"
	case name == "sudo_exec":
		return "Root Command"
	case name == "glob":
		return "Files"
	case name == "eval":
		return "Execution"
	case name == "ast_grep" || name == "ast_edit" || name == "lsp" || name == "debug":
		return "Code Development"
	case name == "github":
		return "GitHub"
	case strings.HasPrefix(name, "browser_"):
		return "Browser"
	default:
		return "Agent Workflow"
	}
}

func categoryForTool(name string) string {
	switch name {
	case "system_info", "hardware_info", "capabilities":
		return "system_diagnostics"
	case "fs_find", "fs_grep", "read", "glob", "grep", "find":
		return "files_search"
	case "edit", "write", "ast_grep", "ast_edit", "lsp", "debug":
		return "code_development"
	case "bash", "eval", "sudo_exec":
		return "terminal_execution"
	}
	if strings.HasPrefix(name, "window_") || name == "app_list" || strings.HasPrefix(name, "mouse_") || strings.HasPrefix(name, "keyboard_") || name == "shortcut" || name == "screenshot" {
		return "desktop_automation"
	}
	if strings.HasPrefix(name, "browser_") || strings.HasPrefix(name, "brave_container_") {
		return "browser_automation"
	}
	if strings.HasPrefix(name, "tunnel_") {
		return "network_tunnels"
	}
	if strings.Contains(name, "__") {
		return "upstream"
	}
	return "agent_workflow"
}

func (a *API) applyMetadata(policy *ToolPolicy) {
	a.mu.RLock()
	meta, ok := a.metadata[policy.Name]
	a.mu.RUnlock()
	if static, exists := bunToolCatalog[policy.Name]; exists {
		policy.Group, policy.Category, policy.Description = static.Group, static.Category, static.Description
	}
	if ok {
		if meta.Category != "" {
			policy.Category = meta.Category
		}
		if meta.Group != "" {
			policy.Group = meta.Group
		}
		if meta.Description != "" && policy.Category == "upstream" {
			policy.Description = meta.Description
		}
		policy.InputFields = meta.InputFields
	}
	if policy.Category == "" {
		policy.Category = categoryForTool(policy.Name)
	}
	if policy.Group == "" && policy.Category != "upstream" {
		policy.Group = groupForTool(policy.Name)
	}
	if policy.InputFields == nil {
		policy.InputFields = []InputField{}
	}
}

func (a *API) catalogSnapshot() (map[string]string, map[string]map[string]bool) {
	a.mu.RLock()
	defer a.mu.RUnlock()
	tools := make(map[string]string, len(a.tools))
	for k, v := range a.tools {
		tools[k] = v
	}
	fields := make(map[string]map[string]bool, len(a.fields))
	for name, items := range a.fields {
		copyItems := map[string]bool{}
		for key, value := range items {
			copyItems[key] = value
		}
		fields[name] = copyItems
	}
	return tools, fields
}
func (a *API) refreshUpstreamCatalog(ctx context.Context) {
	if a.manager == nil || a.manager.db == nil {
		return
	}
	rows, err := a.manager.db.QueryContext(ctx, `SELECT t.exposed_name,t.input_schema,t.annotations,t.description,s.name FROM upstream_tools t JOIN upstream_servers s ON s.id=t.server_id `)
	if err != nil {
		return
	}
	defer rows.Close()
	tools := map[string]string{}
	fields := map[string]map[string]bool{}
	for rows.Next() {
		var name string
		var schemaRaw, annotationsRaw, descriptionRaw sql.NullString
		var group string
		if rows.Scan(&name, &schemaRaw, &annotationsRaw, &descriptionRaw, &group) != nil {
			continue
		}
		var annotations map[string]any
		if annotationsRaw.Valid {
			_ = json.Unmarshal([]byte(annotationsRaw.String), &annotations)
		}
		risk := "medium"
		if annotations["readOnlyHint"] == true {
			risk = "low"
		}
		tools[name] = risk
		var schema map[string]any
		if schemaRaw.Valid {
			_ = json.Unmarshal([]byte(schemaRaw.String), &schema)
		}
		props, _ := schema["properties"].(map[string]any)
		names := map[string]bool{}
		for key := range props {
			names[key] = true
		}
		fields[name] = names
		inputFields := []InputField{}
		var required []string
		_ = json.Unmarshal([]byte(schemaRaw.String), &schema)
		if raw, ok := schema["required"].([]any); ok {
			for _, item := range raw {
				if value, ok := item.(string); ok {
					required = append(required, value)
				}
			}
		}
		for key, raw := range props {
			property, _ := raw.(map[string]any)
			fieldType, _ := property["type"].(string)
			if fieldType == "" {
				fieldType = "unknown"
			}
			if _, ok := property["enum"].([]any); ok {
				fieldType = "enum"
			}
			field := InputField{Path: key, Type: fieldType}
			for _, req := range required {
				if req == key {
					field.Required = true
				}
			}
			field.Description, _ = property["description"].(string)
			if values, ok := property["enum"].([]any); ok {
				for _, value := range values {
					if str, ok := value.(string); ok {
						field.Enum = append(field.Enum, str)
					}
				}
			}
			inputFields = append(inputFields, field)
		}
		description := name
		if descriptionRaw.Valid && descriptionRaw.String != "" {
			description = descriptionRaw.String
		}
		a.mu.Lock()
		a.metadata[name] = ToolMetadata{Group: group, Category: "upstream", Description: description, InputFields: inputFields}
		a.mu.Unlock()
	}
	if rows.Err() != nil {
		return
	}
	a.mu.Lock()
	for old := range a.upstreamNames {
		if _, ok := tools[old]; !ok {
			delete(a.tools, old)
			delete(a.fields, old)
			delete(a.metadata, old)
		}
	}
	for name, risk := range tools {
		a.tools[name] = risk
		a.fields[name] = fields[name]
	}
	a.upstreamNames = map[string]bool{}
	for name := range tools {
		a.upstreamNames[name] = true
	}
	a.mu.Unlock()
}
func (a *API) validateRule(rule *Rule, names []string) error {
	if rule == nil {
		return nil
	}
	if !validRule(*rule) {
		return fmt.Errorf("Invalid custom permission rule")
	}
	_, fieldCatalog := a.catalogSnapshot()
	for _, condition := range rule.Conditions {
		if !strings.HasPrefix(condition.Field, "args.") {
			continue
		}
		path := strings.TrimPrefix(condition.Field, "args.")
		for _, name := range names {
			if fieldCatalog != nil && !fieldCatalog[name][path] {
				return fmt.Errorf("Field %s is not available on tool %s", condition.Field, name)
			}
		}
	}
	return nil
}
func (a *API) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	expected := apitoken.Current(a.token)
	if expected == "" {
		http.Error(w, "API token is not configured", 503)
		return
	}
	parts := strings.Fields(r.Header.Get("Authorization"))
	if len(parts) != 2 || !strings.EqualFold(parts[0], "Bearer") || len(parts[1]) != len(expected) || subtle.ConstantTimeCompare([]byte(parts[1]), []byte(expected)) != 1 {
		http.Error(w, "unauthorized", 401)
		return
	}
	a.refreshUpstreamCatalog(r.Context())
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
		catalog, _ := a.catalogSnapshot()
		for name, risk := range catalog {
			if sectionFor(risk) == section {
				names = append(names, name)
			}
		}
		if err := a.validateRule(body.CustomRule, names); err != nil {
			writeJSON(w, 400, map[string]any{"error": err.Error()})
			return
		}
		if err := a.manager.SetSection(r.Context(), section, body.Permission, body.CustomRule, catalog); err != nil {
			writeJSON(w, 400, map[string]any{"error": err.Error()})
			return
		}
		writeJSON(w, 200, map[string]any{"tools": a.toolPolicies(r)})
	case path == "/api/tools/bulk" && r.Method == http.MethodPatch:
		a.bulkTools(w, r)
	case strings.HasPrefix(path, "/api/tools/") && r.Method == http.MethodPatch:
		name := strings.TrimPrefix(path, "/api/tools/")
		catalog, _ := a.catalogSnapshot()
		if _, ok := catalog[name]; !ok {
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
		p, e := a.manager.Policy(r.Context(), name, catalog[name])
		if e != nil {
			writeJSON(w, 500, map[string]any{"error": e.Error()})
			return
		}
		a.applyMetadata(&p)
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
	catalog, _ := a.catalogSnapshot()
	for name, risk := range catalog {
		p, e := a.manager.Policy(r.Context(), name, risk)
		if e == nil {
			a.applyMetadata(&p)
			out = append(out, p)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// bulkTools applies exposure and/or permission to many tools at once;
// permission null clears the per-tool override.
func (a *API) bulkTools(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Names      []string        `json:"names"`
		Exposed    *bool           `json:"exposed"`
		Permission json.RawMessage `json:"permission"`
	}
	if !readJSON(w, r, &body) {
		return
	}
	reject := func(status int, message string) { writeJSON(w, status, map[string]any{"error": message}) }
	if len(body.Names) == 0 || len(body.Names) > 500 {
		reject(400, "names must be a non-empty array of tool names")
		return
	}
	if body.Exposed == nil && body.Permission == nil {
		reject(400, "No tool setting provided")
		return
	}
	var permission *Mode
	clear := string(body.Permission) == "null"
	if body.Permission != nil && !clear {
		var mode Mode
		if json.Unmarshal(body.Permission, &mode) != nil || mode == "custom" || !validMode(string(mode)) {
			reject(400, "permission must be always_allow, require_approval, blocked, or null")
			return
		}
		permission = &mode
	}
	// Check every name before changing any of them.
	catalog, _ := a.catalogSnapshot()
	for _, name := range body.Names {
		if _, ok := catalog[name]; !ok {
			reject(404, "Unknown tool: "+name)
			return
		}
	}
	for _, name := range body.Names {
		var err error
		if body.Exposed != nil || permission != nil {
			err = a.manager.SetTool(r.Context(), name, body.Exposed, permission, nil)
		}
		if err == nil && clear {
			err = a.manager.ClearToolPermission(r.Context(), name)
		}
		if err != nil {
			reject(400, err.Error())
			return
		}
	}
	writeJSON(w, 200, map[string]any{"tools": a.toolPolicies(r)})
}
