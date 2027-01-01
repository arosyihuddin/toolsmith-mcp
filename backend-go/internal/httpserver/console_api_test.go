package httpserver

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/arosyihuddin/toolsmith-mcp/backend-go/internal/database"
	"github.com/arosyihuddin/toolsmith-mcp/backend-go/internal/events"
)

type consoleCall func(method, target, body string, want int) map[string]any

func consoleFixture(t *testing.T) (consoleCall, *database.Store) {
	t.Helper()
	t.Setenv("TOOLSMITH_API_TOKEN", "console-test-token")
	store, err := database.OpenPath(context.Background(), filepath.Join(t.TempDir(), "console.db"))
	if err != nil {
		t.Fatal(err)
	}
	handler := NewHandlerWithStore(t.TempDir(), store, events.New())
	t.Cleanup(func() { handler.Close(); store.Close() })
	return func(method, target, body string, want int) map[string]any {
		t.Helper()
		req := httptest.NewRequest(method, target, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer console-test-token")
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != want {
			t.Fatalf("%s %s: got %d want %d (%s)", method, target, rec.Code, want, rec.Body)
		}
		out := map[string]any{}
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		return out
	}, store
}

func mustExec(t *testing.T, store *database.Store, query string, args ...any) {
	t.Helper()
	if _, err := store.DB().Exec(query, args...); err != nil {
		t.Fatal(err)
	}
}

func TestDashboardCPUSamplerUsesPreviousRequestSample(t *testing.T) {
	var sampler dashboardCPUSampler
	if got := sampler.usagePercent(cpuTicks{total: 100, idle: 60}); got != 0 {
		t.Fatalf("first sample usage = %v, want 0", got)
	}
	if got := sampler.usagePercent(cpuTicks{total: 200, idle: 110}); got != 50 {
		t.Fatalf("second sample usage = %v, want 50", got)
	}
	if got := sampler.usagePercent(cpuTicks{total: 300, idle: 110}); got != 100 {
		t.Fatalf("fully busy sample usage = %v, want 100", got)
	}
	if got := sampler.usagePercent(cpuTicks{total: 400, idle: 220}); got != 0 {
		t.Fatalf("idle sample usage = %v, want 0", got)
	}
	// Counter reset or inconsistent idle ticks must never produce invalid values.
	for _, sample := range []cpuTicks{{total: 10, idle: 5}, {total: 500, idle: 600}} {
		if got := sampler.usagePercent(sample); got < 0 || got > 100 {
			t.Fatalf("usage after invalid sample = %v, want range [0,100]", got)
		}
	}
}

func TestDashboardTelemetryAndApprovals(t *testing.T) {
	call, _ := consoleFixture(t)
	out := call("GET", "/api/dashboard", "", 200)
	host := out["host"].(map[string]any)
	system := host["system"].(map[string]any)
	for _, key := range []string{"os", "cpu", "memory", "gpu", "disk", "desktop", "display", "runtime", "network"} {
		if system[key] == nil {
			t.Errorf("system.%s missing", key)
		}
	}
	if host["service"].(map[string]any)["version"] == nil {
		t.Error("service.version missing")
	}
	risks := out["toolRiskCounts"].(map[string]any)
	for _, risk := range []string{"low", "medium", "high", "isolated"} {
		if _, ok := risks[risk]; !ok {
			t.Errorf("toolRiskCounts.%s missing", risk)
		}
	}
	if list, ok := call("GET", "/api/approvals", "", 200)["approvals"].([]any); !ok || len(list) != 0 {
		t.Error("approvals must be an empty array")
	}
}

func TestLogPagination(t *testing.T) {
	call, store := consoleFixture(t)
	for i, name := range []string{"read_a", "readXa", "write"} {
		mustExec(t, store, "INSERT INTO tool_call_logs(id,timestamp,tool_name,status,arguments) VALUES(?,?,?,?,?)", name, "2027-01-01T00:00:0"+string(rune('0'+i))+".000Z", name, "success", "needle")
	}
	count := func(out map[string]any) int { return len(out["logs"].([]any)) }

	legacy := call("GET", "/api/logs?limit=2", "", 200)
	if count(legacy) != 2 || legacy["total"] != nil {
		t.Fatalf("legacy form: %v", legacy)
	}
	out := call("GET", "/api/logs?page=99&pageSize=2", "", 200)
	if out["page"] != 2.0 || out["pages"] != 2.0 || out["total"] != 3.0 || count(out) != 1 {
		t.Fatalf("clamped page: %v", out)
	}
	// "_" is literal, and arguments are not searched.
	if out = call("GET", "/api/logs?page=1&q=d_a", "", 200); count(out) != 1 {
		t.Fatalf("escaped search: %v", out)
	}
	if out = call("GET", "/api/logs?page=1&q=needle", "", 200); count(out) != 0 || out["pages"] != 1.0 {
		t.Fatalf("empty search: %v", out)
	}
	if out = call("GET", "/api/logs?page=1&status=bogus", "", 200); count(out) != 3 {
		t.Fatalf("unknown status: %v", out)
	}
}

func TestLogIncludesMCPClientIdentity(t *testing.T) {
	call, store := consoleFixture(t)
	mustExec(t, store, "INSERT INTO mcp_connections(id,transport,auth,connected_at,last_activity_at,client_name) VALUES('known-session','http','token','2027-01-01T00:00:00Z','2027-01-01T00:00:00Z','Cursor Agent')")
	mustExec(t, store, "INSERT INTO tool_call_logs(id,timestamp,session_id,tool_name,status) VALUES('known','2027-01-01T00:01:00Z','known-session','read','success')")
	mustExec(t, store, "INSERT INTO tool_call_logs(id,timestamp,session_id,tool_name,status) VALUES('unknown','2027-01-01T00:00:00Z','missing-session','grep','success')")
	out := call("GET", "/api/logs?page=1&pageSize=10", "", 200)
	logs := out["logs"].([]any)
	if len(logs) != 2 {
		t.Fatalf("logs: %v", out)
	}
	known := logs[0].(map[string]any)
	if known["id"] != "known" || known["clientName"] != "Cursor Agent" {
		t.Fatalf("known client identity missing: %v", known)
	}
	unknown := logs[1].(map[string]any)
	if unknown["id"] != "unknown" || unknown["clientName"] != nil {
		t.Fatalf("unknown identity must remain unknown: %v", unknown)
	}
}

func TestConnectionHistory(t *testing.T) {
	call, store := consoleFixture(t)
	for _, row := range [][]any{{"a", "2027-01-01T00:00:00Z", nil, "Claude"}, {"b", "2027-01-02T00:00:00Z", "2027-01-02T01:00:00Z", "Other"}} {
		mustExec(t, store, "INSERT INTO mcp_connections(id,transport,auth,connected_at,last_activity_at,disconnected_at,client_name) VALUES(?,'http','token',?,?,?,?)", row[0], row[1], row[1], row[2], row[3])
	}
	out := call("GET", "/api/mcp/connections?pageSize=1&page=2", "", 200)
	if out["total"] != 2.0 || out["pages"] != 2.0 || out["connections"].([]any)[0].(map[string]any)["id"] != "a" {
		t.Fatalf("page 2: %v", out)
	}
	if out = call("GET", "/api/mcp/connections?active=1&query=claude", "", 200); out["total"] != 1.0 {
		t.Fatalf("filter: %v", out)
	}
	call("POST", "/api/mcp/connections", "{}", 405)
}

func TestShortcutCRUD(t *testing.T) {
	call, _ := consoleFixture(t)
	created := call("POST", "/api/shortcuts", `{"name":"Terminal","keys":"Super + Enter"}`, 201)["shortcut"].(map[string]any)
	if created["keys"] != "super+enter" {
		t.Fatalf("keys: %v", created)
	}
	call("POST", "/api/shortcuts", `{"name":"terminal","keys":"ctrl+t"}`, 409)
	call("POST", "/api/shortcuts", `{"name":"Bad","keys":"nope+nope"}`, 400)
	call("POST", "/api/shortcuts", `{"keys":"ctrl+t"}`, 400)
	path := "/api/shortcuts/" + created["id"].(string)
	if out := call("PATCH", path, `{"name":"Term"}`, 200)["shortcut"].(map[string]any); out["keys"] != "super+enter" || out["name"] != "Term" {
		t.Fatalf("patch: %v", out)
	}
	if list := call("GET", "/api/shortcuts", "", 200)["shortcuts"].([]any); len(list) != 1 {
		t.Fatalf("list: %v", list)
	}
	call("DELETE", path, "", 200)
	call("DELETE", path, "", 404)
}

func TestProjectWrites(t *testing.T) {
	call, store := consoleFixture(t)
	root := t.TempDir()
	const id = "11111111-1111-4111-8111-111111111111"
	mustExec(t, store, "INSERT INTO projects(id,name,root,created_at,updated_at) VALUES(?,'demo',?,'2027-01-01','2027-01-01')", id, root)
	base := "/api/projects/" + id

	call("POST", base+"/agents-md", "", 400)
	project := call("PATCH", base, `{"name":"Baru","summary":"isi ringkas"}`, 200)["project"].(map[string]any)
	if project["name"] != "Baru" || project["summaryUpdatedBy"] != "Console" {
		t.Fatalf("update: %v", project)
	}
	call("PATCH", base, `{"name":" "}`, 400)

	if err := os.WriteFile(filepath.Join(root, "AGENTS.md"), []byte("# Aturan\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	call("POST", base+"/agents-md", "", 200)
	call("POST", base+"/agents-md", "", 200)
	data, _ := os.ReadFile(filepath.Join(root, "AGENTS.md"))
	if !strings.HasPrefix(string(data), "# Aturan\n") || strings.Count(string(data), "isi ringkas") != 1 {
		t.Fatalf("AGENTS.md: %q", data)
	}

	todo := call("POST", base+"/todos", `{"title":"satu"}`, 201)["todo"].(map[string]any)
	todoPath := base + "/todos/" + todo["id"].(string)
	call("POST", base+"/todos", `{"title":"x","status":"nope"}`, 400)
	if out := call("PATCH", todoPath, `{"status":"completed"}`, 200)["todo"].(map[string]any); out["title"] != "satu" || out["status"] != "completed" {
		t.Fatalf("todo patch: %v", out)
	}
	call("DELETE", todoPath, "", 204)
	call("DELETE", todoPath, "", 404)

	note := call("POST", base+"/notes", `{"summary":"catatan","next":["a"]}`, 201)["note"].(map[string]any)
	notePath := base + "/notes/" + note["id"].(string)
	if out := call("PATCH", notePath, `{"pinned":true}`, 200)["note"].(map[string]any); out["pinned"] != true || out["summary"] != "catatan" || len(out["next"].([]any)) != 1 {
		t.Fatalf("note patch: %v", out)
	}
	call("DELETE", notePath, "", 204)

	var journal int
	if err := store.DB().QueryRow("SELECT count(*) FROM brain_events WHERE project=?", id).Scan(&journal); err != nil || journal < 7 {
		t.Fatalf("brain journal: %d %v", journal, err)
	}
	mustExec(t, store, "INSERT INTO project_activity(id,project_id,agent,action,detail,created_at) VALUES('act',?,'a','edit','x','2027-01-01')", id)
	if list := call("GET", base+"/activity?limit=1", "", 200)["activity"].([]any); len(list) != 1 {
		t.Fatalf("activity: %v", list)
	}

	mustExec(t, store, "INSERT INTO brain_links(project,brain,replica,mode,categories,state) VALUES(?,?,?,'hub','[\"todo\"]','ready')", id, id, id)
	call("DELETE", base, "", 409)
	mustExec(t, store, "DELETE FROM brain_links")
	call("DELETE", base, "", 204)
	call("GET", base, "", 404)
	if _, err := os.Stat(filepath.Join(root, "AGENTS.md")); err != nil {
		t.Fatal("deleting a project must keep its files")
	}
}

func TestAgentsMdRefusesEscapingSymlink(t *testing.T) {
	call, store := consoleFixture(t)
	root, outside := t.TempDir(), filepath.Join(t.TempDir(), "secret")
	if err := os.WriteFile(outside, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(root, "AGENTS.md")); err != nil {
		t.Skip("symlinks unavailable")
	}
	mustExec(t, store, "INSERT INTO projects(id,name,root,summary,created_at,updated_at) VALUES('p','d',?,'ringkas','n','n')", root)
	call(http.MethodPost, "/api/projects/p/agents-md", "", 409)
	if data, _ := os.ReadFile(outside); string(data) != "keep" {
		t.Fatalf("outside file changed: %q", data)
	}
}

func TestBulkToolSettings(t *testing.T) {
	call, _ := consoleFixture(t)
	find := func(out map[string]any, name string) map[string]any {
		for _, item := range out["tools"].([]any) {
			if tool := item.(map[string]any); tool["name"] == name {
				return tool
			}
		}
		t.Fatalf("tool %s missing", name)
		return nil
	}
	before := find(call("GET", "/api/tools", "", 200), "read")
	out := call("PATCH", "/api/tools/bulk", `{"names":["read"],"permission":"blocked","exposed":false}`, 200)
	if tool := find(out, "read"); tool["exposed"] != false || tool["permission"] != "blocked" {
		t.Fatalf("bulk set: %v", tool)
	}
	out = call("PATCH", "/api/tools/bulk", `{"names":["read"],"permission":null}`, 200)
	if tool := find(out, "read"); tool["permission"] != before["permission"] {
		t.Fatalf("bulk clear: %v want %v", tool, before)
	}
	call("PATCH", "/api/tools/bulk", `{"names":["read","nope"],"exposed":true}`, 404)
	if tool := find(call("GET", "/api/tools", "", 200), "read"); tool["exposed"] != false {
		t.Fatal("rejected bulk request must not change anything")
	}
	call("PATCH", "/api/tools/bulk", `{"names":[]}`, 400)
	call("PATCH", "/api/tools/bulk", `{"names":["read"],"permission":"custom"}`, 400)
}
