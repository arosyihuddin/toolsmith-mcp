package httpserver

import (
	"archive/zip"
	"bytes"
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"github.com/arosyihuddin/toolsmith-mcp/backend-go/internal/managedprocess"
	"github.com/arosyihuddin/toolsmith-mcp/backend-go/internal/processutil"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/arosyihuddin/toolsmith-mcp/backend-go/internal/controlplane"
	"github.com/arosyihuddin/toolsmith-mcp/backend-go/internal/database"
	"github.com/arosyihuddin/toolsmith-mcp/backend-go/internal/events"
	coremcp "github.com/arosyihuddin/toolsmith-mcp/backend-go/internal/mcp"
)

func TestConsoleExtraSkillsCRUDAndProjectOverrides(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("TOOLSMITH_DATA_DIR", dir)
	store, e := database.OpenPath(context.Background(), filepath.Join(dir, "db.sqlite"))
	if e != nil {
		t.Fatal(e)
	}
	defer store.Close()
	_, _ = store.DB().Exec(`INSERT INTO projects(id,name,root,created_at,updated_at) VALUES('11111111-1111-4111-8111-111111111111','p','/tmp',CURRENT_TIMESTAMP,CURRENT_TIMESTAMP)`)
	api := newConsoleExtraAPI(store.DB(), nil, events.New(), "x")
	call := func(method, path, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer x")
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		api.ServeHTTP(rec, req)
		return rec
	}
	if rec := call("POST", "/api/skills", `{"name":"review-helper","description":"Review code","body":"Do a careful review."}`); rec.Code != 201 {
		t.Fatalf("create %d %s", rec.Code, rec.Body.String())
	}
	if rec := call("GET", "/api/skills", ""); rec.Code != 200 || !strings.Contains(rec.Body.String(), "review-helper") {
		t.Fatalf("list %d %s", rec.Code, rec.Body.String())
	}
	if rec := call("GET", "/api/skills/review-helper", ""); rec.Code != 200 || !strings.Contains(rec.Body.String(), "Do a careful review.") {
		t.Fatalf("get %d %s", rec.Code, rec.Body.String())
	}
	if rec := call("PATCH", "/api/skills/review-helper", `{"enabledByDefault":false}`); rec.Code != 200 {
		t.Fatalf("patch %d %s", rec.Code, rec.Body.String())
	}
	if rec := call("PUT", "/api/projects/11111111-1111-4111-8111-111111111111/skills/review-helper", `{"enabled":true}`); rec.Code != 200 {
		t.Fatalf("project override %d %s", rec.Code, rec.Body.String())
	}
	if rec := call("GET", "/api/projects/11111111-1111-4111-8111-111111111111/skills", ""); rec.Code != 200 || !strings.Contains(rec.Body.String(), "review-helper") {
		t.Fatalf("project skills %d %s", rec.Code, rec.Body.String())
	}
	if rec := call("PUT", "/api/projects/11111111-1111-4111-8111-111111111111/skills/review-helper", `{"enabled":null}`); rec.Code != 200 || !strings.Contains(rec.Body.String(), `"override":null`) {
		t.Fatalf("clear project override %d %s", rec.Code, rec.Body.String())
	}
	if rec := call("DELETE", "/api/skills/review-helper", ""); rec.Code != 204 {
		t.Fatalf("delete %d %s", rec.Code, rec.Body.String())
	}
}

func TestConsoleExtraCredentialsNeverReturnsPassword(t *testing.T) {
	dir := t.TempDir()
	store, e := database.OpenPath(context.Background(), filepath.Join(dir, "db.sqlite"))
	if e != nil {
		t.Fatal(e)
	}
	defer store.Close()
	t.Setenv("TOOLSMITH_ENCRYPTION_KEY", strings.Repeat("k", 32))
	api := newConsoleExtraAPI(store.DB(), nil, events.New(), "x")
	call := func(method, path, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer x")
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		api.ServeHTTP(rec, req)
		return rec
	}
	created := call("POST", "/api/credentials", `{"name":"example","label":"Example","username":"user@example.com","password":"very-secret","domains":["example.com"]}`)
	if created.Code != 201 || strings.Contains(created.Body.String(), "very-secret") {
		t.Fatalf("create %d %s", created.Code, created.Body.String())
	}
	var v struct {
		Credential map[string]any `json:"credential"`
	}
	_ = json.Unmarshal(created.Body.Bytes(), &v)
	id, _ := v.Credential["id"].(string)
	list := call("GET", "/api/credentials", "")
	if list.Code != 200 || strings.Contains(list.Body.String(), "very-secret") {
		t.Fatalf("list %d %s", list.Code, list.Body.String())
	}
	if rec := call("PATCH", "/api/credentials/"+id, `{"name":"example-two","username":"new@example.com","domains":["example.org"]}`); rec.Code != 200 {
		t.Fatalf("patch %d %s", rec.Code, rec.Body.String())
	}
	if rec := call("PATCH", "/api/credentials/"+id, `{"label":"Renamed label"}`); rec.Code != 200 || !strings.Contains(rec.Body.String(), "Renamed label") {
		t.Fatalf("partial patch %d %s", rec.Code, rec.Body.String())
	}
	if rec := call("DELETE", "/api/credentials/"+id, ""); rec.Code != 200 {
		t.Fatalf("delete %d %s", rec.Code, rec.Body.String())
	}
}

func TestConsoleExtraRootCommandsUpstreamTunnelsAndUnsupportedRoutes(t *testing.T) {
	dir := t.TempDir()
	store, e := database.OpenPath(context.Background(), filepath.Join(dir, "db.sqlite"))
	if e != nil {
		t.Fatal(e)
	}
	defer store.Close()
	registry, e := coremcp.RegisterCoreTools(coremcp.ToolConfig{Workspace: dir, DB: store.DB()})
	if e != nil {
		t.Fatal(e)
	}
	api := newConsoleExtraAPI(store.DB(), registry, events.New(), "x")
	call := func(method, path, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer x")
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		api.ServeHTTP(rec, req)
		return rec
	}
	if rec := call("GET", "/api/root-commands", ""); rec.Code != 200 || !strings.Contains(rec.Body.String(), "passwordConfigured") {
		t.Fatalf("root get %d %s", rec.Code, rec.Body.String())
	}
	if rec := call("PUT", "/api/root-commands", `{"rules":[{"command":"shutdown","args":["now"],"enabled":false}]}`); rec.Code != 200 {
		t.Fatalf("root put %d %s", rec.Code, rec.Body.String())
	}
	if rec := call("PUT", "/api/root-commands/password", `{"clearPassword":true}`); rec.Code != 200 || !strings.Contains(rec.Body.String(), `"passwordConfigured":false`) {
		t.Fatalf("root password clear %d %s", rec.Code, rec.Body.String())
	}
	if rec := call("GET", "/api/upstream", ""); rec.Code != 200 || !strings.Contains(rec.Body.String(), "servers") {
		t.Fatalf("upstream list %d %s", rec.Code, rec.Body.String())
	}
	createdUpstream := call("POST", "/api/upstream", `{"name":"disabled-test","transport":"stdio","command":"echo","args":[],"enabled":false}`)
	if createdUpstream.Code != 201 {
		t.Fatalf("upstream create %d %s", createdUpstream.Code, createdUpstream.Body.String())
	}
	var upstreamBody struct {
		Server map[string]any `json:"server"`
	}
	_ = json.Unmarshal(createdUpstream.Body.Bytes(), &upstreamBody)
	upstreamID, _ := upstreamBody.Server["id"].(string)
	if rec := call("GET", "/api/upstream/"+upstreamID, ""); rec.Code != 200 || !strings.Contains(rec.Body.String(), "tools") {
		t.Fatalf("upstream detail %d %s", rec.Code, rec.Body.String())
	}
	if rec := call("PATCH", "/api/upstream/"+upstreamID, `{"name":"disabled-renamed"}`); rec.Code != 200 {
		t.Fatalf("upstream update %d %s", rec.Code, rec.Body.String())
	}
	if rec := call("POST", "/api/upstream/"+upstreamID+"/test", `{"name":"bad","transport":"bad"}`); rec.Code != 400 {
		t.Fatalf("upstream test validation %d %s", rec.Code, rec.Body.String())
	}
	if rec := call("DELETE", "/api/upstream/"+upstreamID, ""); rec.Code != 200 {
		t.Fatalf("upstream delete %d %s", rec.Code, rec.Body.String())
	}
	if rec := call("GET", "/api/tunnels", ""); rec.Code != 200 || !strings.Contains(rec.Body.String(), "tunnels") {
		t.Fatalf("tunnel list %d %s", rec.Code, rec.Body.String())
	}
	if rec := call("GET", "/api/tunnels/status", ""); rec.Code != 200 || !strings.Contains(rec.Body.String(), `"installed"`) || !strings.Contains(rec.Body.String(), `"available"`) {
		t.Fatalf("tunnel status %d %s", rec.Code, rec.Body.String())
	}
	if rec := call("GET", "/api/processes", ""); rec.Code != 200 || !strings.Contains(rec.Body.String(), `"scope":"toolsmith-managed"`) {
		t.Fatalf("process list %d %s", rec.Code, rec.Body.String())
	}
	if rec := call("GET", "/api/processes/memory", ""); rec.Code != 200 || !strings.Contains(rec.Body.String(), `"supported"`) {
		t.Fatalf("process memory %d %s", rec.Code, rec.Body.String())
	}
	if rec := call("POST", "/api/processes/leftovers/stop", `{"pid":1}`); rec.Code != 400 {
		t.Fatalf("leftover safety %d %s", rec.Code, rec.Body.String())
	}
	if rec := call("DELETE", "/api/processes/not-found", ""); rec.Code != 404 {
		t.Fatalf("stop missing process %d %s", rec.Code, rec.Body.String())
	}
	if rec := call("GET", "/api/remote-desktop", ""); rec.Code != 200 || !strings.Contains(rec.Body.String(), `"minVersion":"2.5.1"`) || !strings.Contains(rec.Body.String(), `"viewPath":"/api/remote-desktop/view/"`) {
		t.Fatalf("remote desktop status %d %s", rec.Code, rec.Body.String())
	}
	if rec := call("POST", "/api/remote-desktop/view-ticket", "{}"); rec.Code != 200 || !strings.Contains(rec.Body.String(), `"expiresInSeconds":60`) {
		t.Fatalf("remote desktop ticket %d %s", rec.Code, rec.Body.String())
	}
}

func TestConsoleExtraRejectsUnauthenticatedRequests(t *testing.T) {
	api := newConsoleExtraAPI(nil, nil, nil, "secret")
	rec := httptest.NewRecorder()
	api.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/skills", nil))
	if rec.Code != 401 {
		t.Fatalf("status=%d", rec.Code)
	}
	_ = os.Unsetenv("TOOLSMITH_DATA_DIR")
}

func TestConsoleExtraSkillDiscoverImportAndUpload(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("TOOLSMITH_DATA_DIR", filepath.Join(dir, "data"))
	store, e := database.OpenPath(context.Background(), filepath.Join(dir, "db.sqlite"))
	if e != nil {
		t.Fatal(e)
	}
	defer store.Close()
	api := newConsoleExtraAPI(store.DB(), nil, events.New(), "x")
	call := func(method, path, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer x")
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		api.ServeHTTP(rec, req)
		return rec
	}
	source := filepath.Join(dir, "external", "outside-skill")
	if e = os.MkdirAll(source, 0700); e != nil {
		t.Fatal(e)
	}
	if e = os.WriteFile(filepath.Join(source, "SKILL.md"), []byte("---\nname: outside-skill\ndescription: Discovered skill\n---\n\nBody\n"), 0600); e != nil {
		t.Fatal(e)
	}
	if rec := call("GET", "/api/skills/discover?root="+filepath.Dir(source), ""); rec.Code != 200 || !strings.Contains(rec.Body.String(), "outside-skill") {
		t.Fatalf("discover %d %s", rec.Code, rec.Body.String())
	}
	if rec := call("POST", "/api/skills/import", `{"paths":["`+source+`"]}`); rec.Code != 200 || !strings.Contains(rec.Body.String(), "outside-skill") {
		t.Fatalf("import %d %s", rec.Code, rec.Body.String())
	}
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	f, e := zw.Create("zip-skill/SKILL.md")
	if e != nil {
		t.Fatal(e)
	}
	_, _ = f.Write([]byte("---\nname: zip-skill\ndescription: Uploaded skill\n---\n\nZip body\n"))
	if e = zw.Close(); e != nil {
		t.Fatal(e)
	}
	body, _ := json.Marshal(map[string]any{"filename": "zip-skill.zip", "data": base64.StdEncoding.EncodeToString(buf.Bytes())})
	if rec := call("POST", "/api/skills/upload", string(body)); rec.Code != 201 || !strings.Contains(rec.Body.String(), "zip-skill") {
		t.Fatalf("upload %d %s", rec.Code, rec.Body.String())
	}
}

func TestConsoleExtraUpstreamToolPolicyPatch(t *testing.T) {
	dir := t.TempDir()
	store, e := database.OpenPath(context.Background(), filepath.Join(dir, "db.sqlite"))
	if e != nil {
		t.Fatal(e)
	}
	defer store.Close()
	policy := controlplane.New(store.DB(), events.New())
	api := newConsoleExtraAPI(store.DB(), nil, events.New(), "x", policy)
	_, e = store.DB().Exec(`INSERT INTO upstream_servers(id,name,transport,enabled,status,timeout_ms,created_at,updated_at) VALUES('11111111-1111-4111-8111-111111111111','test','stdio',0,'down',30000,CURRENT_TIMESTAMP,CURRENT_TIMESTAMP)`)
	if e != nil {
		t.Fatal(e)
	}
	_, e = store.DB().Exec(`INSERT INTO upstream_tools(server_id,name,exposed_name,description,input_schema,annotations,exposed,updated_at) VALUES('11111111-1111-4111-8111-111111111111','list','server__list','list','{}','{}',1,CURRENT_TIMESTAMP)`)
	if e != nil {
		t.Fatal(e)
	}
	req := httptest.NewRequest("PATCH", "/api/upstream/11111111-1111-4111-8111-111111111111/tools/list", strings.NewReader(`{"exposed":false,"permission":"blocked"}`))
	req.Header.Set("Authorization", "Bearer x")
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	api.ServeHTTP(rec, req)
	if rec.Code != 200 {
		t.Fatalf("patch %d %s", rec.Code, rec.Body.String())
	}
	var exposed int
	var permission sql.NullString
	if e = store.DB().QueryRow(`SELECT exposed FROM upstream_tools WHERE server_id=? AND name='list'`, "11111111-1111-4111-8111-111111111111").Scan(&exposed); e != nil || exposed != 0 {
		t.Fatalf("exposed=%d err=%v", exposed, e)
	}
	if e = store.DB().QueryRow(`SELECT permission_override FROM tool_configs WHERE tool_name='server__list'`).Scan(&permission); e != nil || !permission.Valid || permission.String != "blocked" {
		t.Fatalf("permission=%v err=%v", permission, e)
	}
}

func TestRemoteDesktopViewerTicketIsOneTimeAndCookieScoped(t *testing.T) {
	remoteTickets = remoteTicketStore{tickets: map[string]time.Time{}, sessions: map[string]time.Time{}}
	ticket := remoteTickets.issue()
	req := httptest.NewRequest(http.MethodGet, remoteViewPrefix+"/?ticket="+ticket, nil)
	rec := httptest.NewRecorder()
	if !remoteViewerGate(rec, req) || rec.Code != http.StatusSeeOther {
		t.Fatalf("ticket exchange status=%d", rec.Code)
	}
	cookies := rec.Result().Cookies()
	if len(cookies) != 1 || cookies[0].Name != remoteViewCookie || cookies[0].Path != remoteViewPrefix || !cookies[0].HttpOnly {
		t.Fatalf("viewer cookie=%#v", cookies)
	}
	second := httptest.NewRecorder()
	if !remoteViewerGate(second, req) || second.Code != http.StatusForbidden {
		t.Fatalf("ticket must be one-time, status=%d", second.Code)
	}
	viewer := httptest.NewRequest(http.MethodGet, remoteViewPrefix+"/", nil)
	viewer.AddCookie(cookies[0])
	if remoteViewerGate(httptest.NewRecorder(), viewer) {
		t.Fatal("valid viewer session should pass gate")
	}
	other := httptest.NewRequest(http.MethodGet, "/api/credentials", nil)
	other.AddCookie(cookies[0])
	if remoteViewerGate(httptest.NewRecorder(), other) {
		t.Fatal("viewer cookie must not authorize unrelated API paths")
	}
}

func TestProcessAPIListsAndStopsRegisteredCommandProcesses(t *testing.T) {
	cmd := exec.Command("sleep", "30")
	processutil.ConfigureGroup(cmd)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	managed := managedprocess.Register(events.New(), cmd.Process.Pid, "bash", "dashboard process fixture", t.TempDir())
	if managed == nil {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		t.Fatal("process registration failed")
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	api := newConsoleExtraAPI(nil, nil, events.New(), "secret")
	req := httptest.NewRequest(http.MethodGet, "/api/processes", nil)
	req.Header.Set("Authorization", "Bearer secret")
	rec := httptest.NewRecorder()
	api.ServeHTTP(rec, req)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), managed.ID()) || !strings.Contains(rec.Body.String(), "dashboard process fixture") {
		t.Fatalf("process list %d %s", rec.Code, rec.Body.String())
	}
	req = httptest.NewRequest(http.MethodDelete, "/api/processes/"+managed.ID(), nil)
	req.Header.Set("Authorization", "Bearer secret")
	rec = httptest.NewRecorder()
	api.ServeHTTP(rec, req)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"stopped":true`) {
		t.Fatalf("process stop %d %s", rec.Code, rec.Body.String())
	}
	if err := <-done; err == nil {
		t.Fatal("expected terminated process exit")
	}
}
