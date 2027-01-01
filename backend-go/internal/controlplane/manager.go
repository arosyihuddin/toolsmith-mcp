package controlplane

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/arosyihuddin/toolsmith-mcp/backend-go/internal/events"
)

type Mode string

const (
	Allow           Mode = "always_allow"
	RequireApproval Mode = "require_approval"
	Block           Mode = "blocked"
	Custom          Mode = "custom"
)

type Section string

const (
	ReadOnly   Section = "read_only"
	EditDelete Section = "edit_delete"
	Other      Section = "other"
)

type Action string

const (
	ActionAllow    Action = "allow"
	ActionApproval Action = "require_approval"
	ActionBlock    Action = "block"
)

type Condition struct {
	Field    string `json:"field"`
	Operator string `json:"operator"`
	Value    string `json:"value,omitempty"`
}
type Rule struct {
	Version        int         `json:"version"`
	Match          string      `json:"match"`
	Conditions     []Condition `json:"conditions"`
	Action         Action      `json:"action"`
	FallbackAction Action      `json:"fallbackAction"`
}
type InputField struct {
	Path        string   `json:"path"`
	Type        string   `json:"type"`
	Required    bool     `json:"required"`
	Description string   `json:"description,omitempty"`
	Enum        []string `json:"enum,omitempty"`
}
type ToolPolicy struct {
	Name               string       `json:"name"`
	Group              string       `json:"group"`
	Category           string       `json:"category"`
	Description        string       `json:"description"`
	InputFields        []InputField `json:"inputFields"`
	Risk               string       `json:"risk"`
	Exposed            bool         `json:"exposed"`
	Section            Section      `json:"section"`
	Permission         Mode         `json:"permission"`
	PermissionOverride *Mode        `json:"permissionOverride"`
	DefaultPermission  *Mode        `json:"defaultPermission"`
	AlwaysAsk          bool         `json:"alwaysAsk"`
	CustomRule         Rule         `json:"customRule"`
	SectionPermission  Mode         `json:"sectionPermission"`
	SectionCustomRule  Rule         `json:"sectionCustomRule"`
}
type Approval struct {
	ID        string         `json:"id"`
	Tool      string         `json:"tool"`
	Args      map[string]any `json:"args"`
	Risk      string         `json:"risk"`
	Status    string         `json:"status"`
	CreatedAt string         `json:"createdAt"`
	UpdatedAt string         `json:"updatedAt"`
	SessionID string         `json:"sessionId,omitempty"`
	RequestID string         `json:"requestId"`
	Reason    string         `json:"reason,omitempty"`
}
type pending struct {
	Approval
	done chan bool
}
type Manager struct {
	db        *sql.DB
	bus       *events.Bus
	mu        sync.Mutex
	approvals map[string]*pending
	finished  []Approval
}

func New(db *sql.DB, buses ...*events.Bus) *Manager {
	m := &Manager{db: db, approvals: map[string]*pending{}}
	if len(buses) > 0 {
		m.bus = buses[0]
	}
	return m
}
func (m *Manager) publish(kind string, data any) {
	if m.bus != nil {
		m.bus.PublishDashboard(events.DashboardEvent{Type: kind, Data: data})
	}
}
func now() string { return time.Now().UTC().Format(time.RFC3339Nano) }
func sectionFor(risk string) Section {
	if risk == "low" {
		return ReadOnly
	}
	if risk == "isolated" {
		return Other
	}
	return EditDelete
}

var defaultAllow = map[string]bool{"todo": true, "wait": true, "context_notes": true, "project_list": true, "project_context": true, "project_memory": true, "project_search": true, "project_summary": true, "project_handoff": true, "project_todo": true, "skill_list": true, "skill_load": true, "brave_container_list": true, "brave_container_new_tab": true, "keyboard_type": true, "keyboard_shortcut": true, "mouse_move": true, "mouse_click": true, "mouse_scroll": true, "shortcut": true}

func builtInDefault(name string) (Mode, bool) {
	if name == "browser_upload_file" {
		return RequireApproval, true
	}
	if defaultAllow[name] || strings.HasPrefix(name, "browser_") {
		return Allow, true
	}
	return "", false
}
func validMode(s string) bool {
	return s == string(Allow) || s == string(RequireApproval) || s == string(Block) || s == string(Custom)
}
func defaultRule() Rule {
	return Rule{Version: 1, Match: "all", Action: ActionApproval, FallbackAction: ActionApproval, Conditions: []Condition{}}
}
func decodeRule(raw string) Rule {
	if raw == "high_risk" {
		return Rule{Version: 1, Match: "all", Conditions: []Condition{{Field: "tool.risk", Operator: "equals", Value: "high"}}, Action: ActionApproval, FallbackAction: ActionAllow}
	}
	if raw == "block_high_risk" {
		return Rule{Version: 1, Match: "all", Conditions: []Condition{{Field: "tool.risk", Operator: "equals", Value: "high"}}, Action: ActionBlock, FallbackAction: ActionAllow}
	}
	var r Rule
	if json.Unmarshal([]byte(raw), &r) != nil || !validRule(r) {
		return defaultRule()
	}
	return r
}
func validRule(r Rule) bool {
	if r.Version != 1 || (r.Match != "all" && r.Match != "any") || len(r.Conditions) > 20 || !validAction(r.Action) || !validAction(r.FallbackAction) {
		return false
	}
	for _, c := range r.Conditions {
		if c.Field == "" || len(c.Field) > 256 || strings.TrimSpace(c.Field) != c.Field || len(c.Value) > 2000 {
			return false
		}
		if c.Field != "tool.name" && c.Field != "tool.risk" {
			if !strings.HasPrefix(c.Field, "args.") {
				return false
			}
			for _, p := range strings.Split(strings.TrimPrefix(c.Field, "args."), ".") {
				if p == "" || p == "__proto__" || p == "constructor" || p == "prototype" {
					return false
				}
				for _, ch := range p {
					if !(ch >= 'a' && ch <= 'z' || ch >= 'A' && ch <= 'Z' || ch >= '0' && ch <= '9' || ch == '_' || ch == '$' || ch == '-') {
						return false
					}
				}
			}
		}
		switch c.Operator {
		case "equals", "not_equals", "contains", "not_contains", "starts_with", "ends_with", "greater_than", "less_than", "exists", "not_exists", "in", "not_in":
		default:
			return false
		}
		if c.Operator != "exists" && c.Operator != "not_exists" && strings.TrimSpace(c.Value) == "" {
			return false
		}
	}
	return true
}
func validAction(a Action) bool { return a == ActionAllow || a == ActionApproval || a == ActionBlock }
func (m *Manager) ensureTool(ctx context.Context, name string) error {
	_, err := m.db.ExecContext(ctx, `INSERT INTO tool_configs(tool_name,exposed,created_at,updated_at) VALUES(?,1,?,?) ON CONFLICT(tool_name) DO NOTHING`, name, now(), now())
	return err
}
func (m *Manager) Policy(ctx context.Context, name, risk string) (ToolPolicy, error) {
	if err := m.ensureTool(ctx, name); err != nil {
		return ToolPolicy{}, err
	}
	sec := sectionFor(risk)
	var exposed int
	var override, customRule sql.NullString
	err := m.db.QueryRowContext(ctx, "SELECT exposed,permission_override,custom_rule FROM tool_configs WHERE tool_name=?", name).Scan(&exposed, &override, &customRule)
	if err != nil {
		return ToolPolicy{}, err
	}
	var sectionMode, sectionRule string
	err = m.db.QueryRowContext(ctx, "SELECT permission,custom_rule FROM tool_permission_groups WHERE section=?", sec).Scan(&sectionMode, &sectionRule)
	if errors.Is(err, sql.ErrNoRows) {
		if sec == ReadOnly {
			sectionMode = string(Allow)
		} else {
			sectionMode = string(RequireApproval)
		}
		sectionRule = "approval"
	} else if err != nil {
		return ToolPolicy{}, err
	}
	if !validMode(sectionMode) {
		sectionMode = string(RequireApproval)
	}
	mode := Mode(sectionMode)
	var overridePtr, defaultPtr *Mode
	if d, ok := builtInDefault(name); ok {
		defaultPtr = &d
		mode = d
	}
	if override.Valid && validMode(override.String) {
		v := Mode(override.String)
		overridePtr = &v
		mode = v
	}
	always := name == "browser_upload_file"
	if always && mode != Block {
		mode = RequireApproval
	}
	rule := decodeRule(sectionRule)
	if overridePtr != nil && *overridePtr == Custom {
		rule = decodeRule(customRule.String)
	}
	return ToolPolicy{Name: name, Risk: risk, Exposed: exposed != 0, Section: sec, Permission: mode, PermissionOverride: overridePtr, DefaultPermission: defaultPtr, AlwaysAsk: always, CustomRule: rule, SectionPermission: Mode(sectionMode), SectionCustomRule: decodeRule(sectionRule), InputFields: []InputField{}}, nil
}
func (m *Manager) ClearToolPermission(ctx context.Context, name string) error {
	if err := m.ensureTool(ctx, name); err != nil {
		return err
	}
	_, err := m.db.ExecContext(ctx, `UPDATE tool_configs SET permission_override=NULL,updated_at=? WHERE tool_name=?`, now(), name)
	return err
}
func (m *Manager) SetTool(ctx context.Context, name string, exposed *bool, permission *Mode, rule *Rule) error {
	if err := m.ensureTool(ctx, name); err != nil {
		return err
	}
	sets := []string{"updated_at=?"}
	args := []any{now()}
	if exposed != nil {
		sets = append(sets, "exposed=?")
		v := 0
		if *exposed {
			v = 1
		}
		args = append(args, v)
	}
	if permission != nil {
		if !validMode(string(*permission)) {
			return fmt.Errorf("invalid permission mode")
		}
		sets = append(sets, "permission_override=?")
		args = append(args, string(*permission))
	}
	if rule != nil {
		if !validRule(*rule) {
			return fmt.Errorf("invalid custom rule")
		}
		raw, _ := json.Marshal(rule)
		sets = append(sets, "custom_rule=?")
		args = append(args, string(raw))
	}
	args = append(args, name)
	_, err := m.db.ExecContext(ctx, "UPDATE tool_configs SET "+strings.Join(sets, ",")+" WHERE tool_name=?", args...)
	return err
}
func (m *Manager) SetSection(ctx context.Context, section Section, mode Mode, rule *Rule, tools map[string]string) error {
	if section != ReadOnly && section != EditDelete && section != Other {
		return fmt.Errorf("invalid permission section")
	}
	if !validMode(string(mode)) {
		return fmt.Errorf("invalid permission mode")
	}
	raw := "approval"
	if rule != nil {
		if !validRule(*rule) {
			return fmt.Errorf("invalid custom rule")
		}
		b, _ := json.Marshal(rule)
		raw = string(b)
	}
	_, err := m.db.ExecContext(ctx, `INSERT INTO tool_permission_groups(section,permission,custom_rule,updated_at) VALUES(?,?,?,?) ON CONFLICT(section) DO UPDATE SET permission=excluded.permission,custom_rule=excluded.custom_rule,updated_at=excluded.updated_at`, section, mode, raw, now())
	if err != nil {
		return err
	}
	for name, risk := range tools {
		if sectionFor(risk) == section {
			if _, err := m.db.ExecContext(ctx, `UPDATE tool_configs SET permission_override=NULL,updated_at=? WHERE tool_name=?`, now(), name); err != nil {
				return err
			}
		}
	}
	return nil
}
func field(args map[string]any, path string) any {
	if path == "tool.name" {
		return nil
	}
	if path == "tool.risk" {
		return nil
	}
	var v any = args
	for _, p := range strings.Split(strings.TrimPrefix(path, "args."), ".") {
		obj, ok := v.(map[string]any)
		if !ok {
			return nil
		}
		v = obj[p]
	}
	return v
}
func compare(v any, c Condition) bool {
	if c.Operator == "exists" {
		return v != nil
	}
	if c.Operator == "not_exists" {
		return v == nil
	}
	if v == nil {
		return false
	}
	left := fmt.Sprint(v)
	right := c.Value
	l, u := strings.ToLower(left), strings.ToLower(right)
	switch c.Operator {
	case "equals":
		return l == u
	case "not_equals":
		return l != u
	case "contains":
		return strings.Contains(l, u)
	case "not_contains":
		return !strings.Contains(l, u)
	case "starts_with":
		return strings.HasPrefix(l, u)
	case "ends_with":
		return strings.HasSuffix(l, u)
	case "in", "not_in":
		found := false
		for _, x := range strings.Split(u, ",") {
			if strings.TrimSpace(x) == l {
				found = true
			}
		}
		if c.Operator == "not_in" {
			return !found
		}
		return found
	case "greater_than", "less_than":
		a, e1 := strconvFloat(left)
		b, e2 := strconvFloat(right)
		if e1 != nil || e2 != nil {
			return false
		}
		if c.Operator == "greater_than" {
			return a > b
		}
		return a < b
	}
	return false
}
func strconvFloat(s string) (float64, error) { return strconv.ParseFloat(s, 64) }
func evaluate(r Rule, name, risk string, args map[string]any) Action {
	if len(r.Conditions) == 0 {
		return r.Action
	}
	matches := 0
	for _, c := range r.Conditions {
		var v any
		if c.Field == "tool.name" {
			v = name
		} else if c.Field == "tool.risk" {
			v = risk
		} else {
			v = field(args, c.Field)
		}
		if compare(v, c) {
			matches++
		}
	}
	ok := matches == len(r.Conditions)
	if r.Match == "any" {
		ok = matches > 0
	}
	if ok {
		return r.Action
	}
	return r.FallbackAction
}
func (m *Manager) Decide(p ToolPolicy, args map[string]any) Action {
	if p.Permission == Block {
		return ActionBlock
	}
	if p.Permission == Custom {
		return evaluate(p.CustomRule, p.Name, p.Risk, args)
	}
	if p.Permission == RequireApproval {
		return ActionApproval
	}
	return ActionAllow
}
func (m *Manager) LogStart(ctx context.Context, requestID, sessionID, name string, args map[string]any) (string, error) {
	id := uuid()
	raw, _ := json.Marshal(args)
	timestamp := now()
	var clientName sql.NullString
	if sessionID != "" {
		_ = m.db.QueryRowContext(ctx, "SELECT client_name FROM mcp_connections WHERE id=? AND disconnected_at IS NULL", sessionID).Scan(&clientName)
		if !clientName.Valid {
			_ = m.db.QueryRowContext(ctx, "SELECT client_name FROM mcp_connections WHERE id=?", sessionID).Scan(&clientName)
		}
	}
	_, err := m.db.ExecContext(ctx, `INSERT INTO tool_call_logs(id,timestamp,request_id,session_id,tool_name,status,approval,duration_ms,arguments,error,result) VALUES(?,?,?,?,?,'waiting_approval',NULL,NULL,?,NULL,NULL)`, id, timestamp, requestID, nullable(sessionID), name, string(raw))
	if err == nil {
		m.publish("tool_call.created", map[string]any{"id": id, "timestamp": timestamp, "requestId": requestID, "sessionId": sessionID, "clientName": clientName.String, "toolName": name, "status": "waiting_approval", "arguments": string(raw)})
	}
	return id, err
}
func nullable(s string) any {
	if s == "" {
		return nil
	}
	return s
}
func (m *Manager) LogUpdate(ctx context.Context, id, status, approval, errorText, result string, duration int64) error {
	_, err := m.db.ExecContext(ctx, `UPDATE tool_call_logs SET status=?,approval=COALESCE(?,approval),error=?,result=?,duration_ms=? WHERE id=?`, status, nullable(approval), nullable(errorText), nullable(result), duration, id)
	if err == nil {
		var clientName sql.NullString
		_ = m.db.QueryRowContext(ctx, "SELECT c.client_name FROM tool_call_logs l LEFT JOIN mcp_connections c ON c.id=l.session_id WHERE l.id=?", id).Scan(&clientName)
		m.publish("tool_call.updated", map[string]any{"id": id, "clientName": clientName.String, "status": status, "approval": approval, "error": errorText, "result": result, "durationMs": duration})
	}
	return err
}
func (m *Manager) Logs(ctx context.Context, limit int) ([]map[string]any, error) {
	if limit < 1 || limit > 200 {
		limit = 50
	}
	rows, err := m.db.QueryContext(ctx, `SELECT l.id,l.timestamp,l.request_id,l.session_id,c.client_name,l.tool_name,l.status,l.approval,l.duration_ms,l.arguments,l.error,l.result FROM tool_call_logs l LEFT JOIN mcp_connections c ON c.id=l.session_id ORDER BY l.timestamp DESC,l.id DESC LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []map[string]any{}
	for rows.Next() {
		var id, ts, name, status string
		var req, sess, client, approval, args, e, result sql.NullString
		var duration sql.NullInt64
		if err := rows.Scan(&id, &ts, &req, &sess, &client, &name, &status, &approval, &duration, &args, &e, &result); err != nil {
			return nil, err
		}
		out = append(out, map[string]any{"id": id, "timestamp": ts, "requestId": req.String, "sessionId": sess.String, "clientName": client.String, "toolName": name, "status": status, "approval": approval.String, "durationMs": duration.Int64, "arguments": args.String, "error": e.String, "result": result.String})
	}
	return out, rows.Err()
}
func uuid() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	b[6] = (b[6] & 15) | 64
	b[8] = (b[8] & 63) | 128
	h := hex.EncodeToString(b)
	return h[:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:]
}
func (m *Manager) RequestApproval(ctx context.Context, tool string, args map[string]any, risk, sessionID, requestID, reason string, ttl time.Duration) (bool, string, error) {
	if ttl <= 0 {
		ttl = 10 * time.Minute
	}
	a := Approval{ID: uuid(), Tool: tool, Args: args, Risk: risk, Status: "pending", CreatedAt: now(), UpdatedAt: now(), SessionID: sessionID, RequestID: requestID, Reason: reason}
	p := &pending{Approval: a, done: make(chan bool, 1)}
	m.mu.Lock()
	m.approvals[a.ID] = p
	m.mu.Unlock()
	m.publish("approval.created", a)
	timer := time.NewTimer(ttl)
	defer timer.Stop()
	select {
	case ok := <-p.done:
		if ok {
			return true, "approved", nil
		}
		return false, p.Status, nil
	case <-ctx.Done():
		m.finish(a.ID, "cancelled", false)
		return false, "cancelled", ctx.Err()
	case <-timer.C:
		m.finish(a.ID, "expired", false)
		return false, "expired", nil
	}
}
func (m *Manager) finish(id, status string, approved bool) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	p := m.approvals[id]
	if p == nil || p.Status != "pending" {
		return false
	}
	p.Status = status
	p.UpdatedAt = now()
	p.done <- approved
	m.finished = append(m.finished, p.Approval)
	delete(m.approvals, id)
	m.publish("approval.updated", p.Approval)
	if len(m.finished) > 200 {
		m.finished = append([]Approval(nil), m.finished[len(m.finished)-200:]...)
	}
	return true
}
func (m *Manager) Approve(id string, yes bool) bool {
	status := "denied"
	if yes {
		status = "approved"
	}
	return m.finish(id, status, yes)
}
func (m *Manager) ListApprovals() []Approval {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := append([]Approval{}, m.finished...)
	for _, p := range m.approvals {
		out = append(out, p.Approval)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt > out[j].CreatedAt })
	return out
}
func (m *Manager) ClearApprovals() { m.mu.Lock(); defer m.mu.Unlock(); m.finished = nil }
func (m *Manager) Exposed(ctx context.Context, name string) (bool, error) {
	p, e := m.Policy(ctx, name, "low")
	return p.Exposed, e
}

// RootCommandRuleMatch reports whether an exact enabled root command rule exists.
func (m *Manager) RootCommandRuleMatch(ctx context.Context, args map[string]any) bool {
	command, _ := args["command"].(string)
	values, ok := args["args"].([]any)
	if !ok {
		return false
	}
	list := make([]string, 0, len(values))
	for _, value := range values {
		item, ok := value.(string)
		if !ok {
			return false
		}
		list = append(list, item)
	}
	var raw string
	if err := m.db.QueryRowContext(ctx, `SELECT value FROM workspace_prefs WHERE key='root-command-config'`).Scan(&raw); err != nil {
		return false
	}
	var config struct {
		Rules []struct {
			Command string   `json:"command"`
			Args    []string `json:"args"`
			Enabled bool     `json:"enabled"`
		} `json:"rules"`
	}
	if json.Unmarshal([]byte(raw), &config) != nil {
		return false
	}
	matches := 0
	for _, rule := range config.Rules {
		if rule.Enabled && filepath.Base(rule.Command) == command && len(rule.Args) == len(list) {
			equal := true
			for i := range list {
				if rule.Args[i] != list[i] {
					equal = false
					break
				}
			}
			if equal {
				matches++
			}
		}
	}
	return matches == 1
}
