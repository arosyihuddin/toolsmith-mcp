package controlplane

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/arosyihuddin/toolsmith-mcp/backend-go/internal/database"
	"github.com/arosyihuddin/toolsmith-mcp/backend-go/internal/events"
)

func testManager(t *testing.T) (*Manager, *database.Store) {
	t.Helper()
	s, e := database.OpenPath(context.Background(), filepath.Join(t.TempDir(), "control-plane.db"))
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() { _ = s.Close() })
	return New(s.DB()), s
}
func TestPolicyDefaultsOverridesExposureAndCustomRules(t *testing.T) {
	m, _ := testManager(t)
	ctx := context.Background()
	for name, risk := range map[string]string{"read": "low", "write": "high", "bash": "high", "keyboard_shortcut": "medium", "mouse_click": "medium", "brave_container_new_tab": "medium", "browser_upload_file": "medium"} {
		p, e := m.Policy(ctx, name, risk)
		if e != nil {
			t.Fatal(e)
		}
		if name == "read" && p.Permission != Allow {
			t.Fatalf("read default=%s", p.Permission)
		}
		if (name == "write" || name == "bash") && p.Permission != RequireApproval {
			t.Fatalf("%s default=%s", name, p.Permission)
		}
		if (name == "keyboard_shortcut" || name == "mouse_click" || name == "brave_container_new_tab") && p.Permission != Allow {
			t.Fatalf("%s default=%s", name, p.Permission)
		}
		if name == "browser_upload_file" && (!p.AlwaysAsk || p.Permission != RequireApproval) {
			t.Fatalf("always ask policy mismatch: %#v", p)
		}
	}
	exposed := false
	blocked := Block
	if e := m.SetTool(ctx, "write", &exposed, &blocked, nil); e != nil {
		t.Fatal(e)
	}
	p, e := m.Policy(ctx, "write", "high")
	if e != nil {
		t.Fatal(e)
	}
	if p.Exposed || p.Permission != Block {
		t.Fatalf("policy override not applied: %#v", p)
	}
	rule := Rule{Version: 1, Match: "all", Conditions: []Condition{{Field: "args.path", Operator: "starts_with", Value: "/tmp/"}}, Action: ActionAllow, FallbackAction: ActionApproval}
	custom := Custom
	m.SetTool(ctx, "write", nil, &custom, &rule)
	p, e = m.Policy(ctx, "write", "high")
	if e != nil {
		t.Fatal(e)
	}
	if m.Decide(p, map[string]any{"path": "/tmp/a"}) != ActionAllow || m.Decide(p, map[string]any{"path": "/etc/passwd"}) != ActionApproval {
		t.Fatal("custom rule evaluation mismatch")
	}
}
func TestApprovalLifecycleAndTimeout(t *testing.T) {
	m, _ := testManager(t)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	done := make(chan bool, 1)
	go func() {
		ok, status, _ := m.RequestApproval(ctx, "write", map[string]any{"path": "a"}, "high", "s1", "42", "test", time.Second)
		done <- ok && status == "approved"
	}()
	var a Approval
	for i := 0; i < 50; i++ {
		items := m.ListApprovals()
		if len(items) > 0 {
			a = items[0]
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if a.ID == "" {
		t.Fatal("approval was not created")
	}
	if !m.Approve(a.ID, true) {
		t.Fatal("approval decision failed")
	}
	select {
	case ok := <-done:
		if !ok {
			t.Fatal("approval not delivered")
		}
	case <-ctx.Done():
		t.Fatal("approval did not unblock tool")
	}
	if m.Approve(a.ID, false) {
		t.Fatal("finished approval changed twice")
	}
	go func() {
		_, _, _ = m.RequestApproval(ctx, "bash", map[string]any{}, "high", "", "43", "timeout", 20*time.Millisecond)
	}()
	time.Sleep(50 * time.Millisecond)
	found := false
	for _, item := range m.ListApprovals() {
		if item.Tool == "bash" && item.Status == "expired" {
			found = true
		}
	}
	if !found {
		t.Fatal("approval timeout not recorded")
	}
}
func TestApprovalAPIAndCallLogPersistence(t *testing.T) {
	m, s := testManager(t)
	api := NewAPI(m, "secret", map[string]string{"write": "high"}, map[string]map[string]bool{"write": {"path": true}})
	req := httptest.NewRequest(http.MethodGet, "/api/approvals", nil)
	req.Header.Set("Authorization", "Bearer secret")
	rec := httptest.NewRecorder()
	api.ServeHTTP(rec, req)
	if rec.Code != 200 {
		t.Fatalf("approval API status %d", rec.Code)
	}
	if _, e := s.DB().Exec(`INSERT INTO mcp_connections(id,transport,auth,connected_at,last_activity_at,client_name) VALUES('session','http','token','2027-01-01T00:00:00Z','2027-01-01T00:00:00Z','Test Agent')`); e != nil {
		t.Fatal(e)
	}
	id, e := m.LogStart(context.Background(), "7", "session", "write", map[string]any{"path": "x"})
	if e != nil {
		t.Fatal(e)
	}
	if e = m.LogUpdate(context.Background(), id, "success", "approved", "", "{\"ok\":true}", 5); e != nil {
		t.Fatal(e)
	}
	rows, e := m.Logs(context.Background(), 10)
	if e != nil || len(rows) != 1 {
		t.Fatalf("logs=%v err=%v", rows, e)
	}
	if rows[0]["toolName"] != "write" || rows[0]["status"] != "success" || rows[0]["approval"] != "approved" || rows[0]["clientName"] != "Test Agent" {
		t.Fatalf("unexpected log: %#v", rows[0])
	}
	var count int
	if e = s.DB().QueryRow("SELECT count(*) FROM tool_call_logs").Scan(&count); e != nil || count != 1 {
		t.Fatalf("persisted log count=%d err=%v", count, e)
	}
}
func TestAPIRejectsUnauthorizedAndInvalidRule(t *testing.T) {
	m, _ := testManager(t)
	api := NewAPI(m, "secret", map[string]string{"write": "high"}, map[string]map[string]bool{"write": {"path": true}})
	req := httptest.NewRequest(http.MethodPatch, "/api/tools/write", strings.NewReader(`{"permission":"custom","customRule":{"version":1,"match":"all","conditions":[],"action":"allow","fallbackAction":"allow"}}`))
	rec := httptest.NewRecorder()
	api.ServeHTTP(rec, req)
	if rec.Code != 401 {
		t.Fatalf("unauthorized status=%d", rec.Code)
	}
	req = httptest.NewRequest(http.MethodPatch, "/api/tools/write", strings.NewReader(`{"permission":"custom","customRule":{"version":1,"match":"all","conditions":[],"action":"allow","fallbackAction":"allow"}}`))
	req.Header.Set("Authorization", "Bearer secret")
	rec = httptest.NewRecorder()
	api.ServeHTTP(rec, req)
	if rec.Code != 200 {
		t.Fatalf("valid custom rule status=%d body=%s", rec.Code, rec.Body.String())
	}
	var body map[string]any
	if e := json.Unmarshal(rec.Body.Bytes(), &body); e != nil {
		t.Fatal(e)
	}
}

func TestSectionPolicyResetsOnlyMatchingToolOverrides(t *testing.T) {
	m, _ := testManager(t)
	ctx := context.Background()
	blocked := Block
	trueValue := true
	if err := m.SetTool(ctx, "write", nil, &blocked, nil); err != nil {
		t.Fatal(err)
	}
	if err := m.SetTool(ctx, "read", nil, &blocked, nil); err != nil {
		t.Fatal(err)
	}
	if err := m.SetSection(ctx, EditDelete, Allow, nil, map[string]string{"read": "low", "write": "high", "bash": "high", "fs_find": "low"}); err != nil {
		t.Fatal(err)
	}
	write, err := m.Policy(ctx, "write", "high")
	if err != nil {
		t.Fatal(err)
	}
	if write.Permission != Allow || write.PermissionOverride != nil {
		t.Fatalf("edit/delete override not reset: %#v", write)
	}
	read, err := m.Policy(ctx, "read", "low")
	if err != nil {
		t.Fatal(err)
	}
	if read.Permission != Block {
		t.Fatalf("read-only override unexpectedly reset: %#v", read)
	}
	if err := m.SetTool(ctx, "read", &trueValue, nil, nil); err != nil {
		t.Fatal(err)
	}
	read, err = m.Policy(ctx, "read", "low")
	if err != nil || !read.Exposed {
		t.Fatalf("exposure update failed: %#v err=%v", read, err)
	}
}

func TestControlPlanePublishesDashboardEvents(t *testing.T) {
	store, err := database.OpenPath(context.Background(), filepath.Join(t.TempDir(), "events.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	bus := events.New()
	defer bus.Shutdown()
	ch, unsubscribe := bus.SubscribeDashboard()
	defer unsubscribe()
	m := New(store.DB(), bus)
	if _, err := m.LogStart(context.Background(), "9", "", "read", map[string]any{"path": "x"}); err != nil {
		t.Fatal(err)
	}
	select {
	case event := <-ch:
		if event.Type != "tool_call.created" {
			t.Fatalf("event=%#v", event)
		}
	case <-time.After(time.Second):
		t.Fatal("tool_call.created was not published")
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan struct{})
	go func() {
		_, _, _ = m.RequestApproval(ctx, "write", map[string]any{}, "high", "", "10", "test", time.Second)
		close(done)
	}()
	select {
	case event := <-ch:
		if event.Type != "approval.created" {
			t.Fatalf("event=%#v", event)
		}
	case <-time.After(time.Second):
		t.Fatal("approval.created was not published")
	}
	cancel()
	<-done
	select {
	case event := <-ch:
		if event.Type != "approval.updated" {
			t.Fatalf("event=%#v", event)
		}
	case <-time.After(time.Second):
		t.Fatal("approval.updated was not published")
	}
}

func TestCustomRuleRejectsUnknownArgumentField(t *testing.T) {
	m, _ := testManager(t)
	api := NewAPI(m, "secret", map[string]string{"write": "high"}, map[string]map[string]bool{"write": {"path": true}})
	req := httptest.NewRequest(http.MethodPatch, "/api/tools/write", strings.NewReader(`{"permission":"custom","customRule":{"version":1,"match":"all","conditions":[{"field":"args.notAField","operator":"exists"}],"action":"allow","fallbackAction":"require_approval"}}`))
	req.Header.Set("Authorization", "Bearer secret")
	rec := httptest.NewRecorder()
	api.ServeHTTP(rec, req)
	if rec.Code != 400 {
		t.Fatalf("unknown custom field accepted: status=%d body=%s", rec.Code, rec.Body.String())
	}
}

func TestRootCommandRuleMatchRequiresOneExactEnabledRule(t *testing.T) {
	ctx := context.Background()
	store, err := database.OpenPath(ctx, filepath.Join(t.TempDir(), "root-rules.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	manager := New(store.DB())
	config := `{"rules":[{"command":"systemctl","args":["restart","sshd.service"],"enabled":true},{"command":"reboot","args":["now"],"enabled":false}]}`
	if _, err := store.DB().Exec(`INSERT INTO workspace_prefs(key,value,updated_at) VALUES('root-command-config',?,'now')`, config); err != nil {
		t.Fatal(err)
	}
	if !manager.RootCommandRuleMatch(ctx, map[string]any{"command": "systemctl", "args": []any{"restart", "sshd.service"}}) {
		t.Fatal("exact enabled root rule did not match")
	}
	if manager.RootCommandRuleMatch(ctx, map[string]any{"command": "systemctl", "args": []any{"restart", "other.service"}}) {
		t.Fatal("non-exact args matched")
	}
	if manager.RootCommandRuleMatch(ctx, map[string]any{"command": "reboot", "args": []any{"now"}}) {
		t.Fatal("disabled rule matched")
	}
}
