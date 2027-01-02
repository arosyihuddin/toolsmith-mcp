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
	"github.com/gorilla/websocket"
)

func TestHealthHandler(t *testing.T) {
	handler := NewHandler(t.TempDir())
	request := httptest.NewRequest(http.MethodGet, "/health", nil)
	response := httptest.NewRecorder()

	handler.ServeHTTP(response, request)

	if response.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d", response.Code, http.StatusOK)
	}
	if got := response.Header().Get("Content-Type"); got != "application/json; charset=utf-8" {
		t.Fatalf("Content-Type = %q, want application/json; charset=utf-8", got)
	}

	var body struct {
		Status string `json:"status"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode health response: %v", err)
	}
	if body.Status != "ok" {
		t.Fatalf("health status = %q, want ok", body.Status)
	}
}

func TestHealthHandlerRejectsUnsupportedMethod(t *testing.T) {
	handler := NewHandler(t.TempDir())
	request := httptest.NewRequest(http.MethodPost, "/health", nil)
	response := httptest.NewRecorder()

	handler.ServeHTTP(response, request)

	if response.Code != http.StatusMethodNotAllowed {
		t.Fatalf("status = %d, want %d", response.Code, http.StatusMethodNotAllowed)
	}
	if got := response.Header().Get("Allow"); got != "GET, HEAD" {
		t.Fatalf("Allow = %q, want GET, HEAD", got)
	}
}

func TestStaticHandlerServesExistingFile(t *testing.T) {
	uiDir := t.TempDir()
	content := []byte("body { color: black; }")
	if err := os.WriteFile(filepath.Join(uiDir, "app.css"), content, 0o600); err != nil {
		t.Fatal(err)
	}

	handler := NewHandler(uiDir)
	request := httptest.NewRequest(http.MethodGet, "/app.css", nil)
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)

	if response.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d", response.Code, http.StatusOK)
	}
	if got := response.Body.String(); got != string(content) {
		t.Fatalf("body = %q, want %q", got, content)
	}
}

func TestStaticHandlerFallsBackToIndexHTML(t *testing.T) {
	uiDir := t.TempDir()
	const document = "<!doctype html><html><body>SPA entry</body></html>"
	if err := os.WriteFile(filepath.Join(uiDir, "index.html"), []byte(document), 0o600); err != nil {
		t.Fatal(err)
	}

	handler := NewHandler(uiDir)
	request := httptest.NewRequest(http.MethodGet, "/settings/profile", nil)
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)

	if response.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d", response.Code, http.StatusOK)
	}
	if got := response.Body.String(); got != document {
		t.Fatalf("body = %q, want SPA index document", got)
	}
	if got := response.Header().Get("Content-Type"); got != "text/html; charset=utf-8" {
		t.Fatalf("Content-Type = %q, want text/html; charset=utf-8", got)
	}
}

func TestStaticHandlerServesRootWithCurrentSvelteFallback(t *testing.T) {
	uiDir := t.TempDir()
	const document = "<html>legacy Svelte fallback</html>"
	if err := os.WriteFile(filepath.Join(uiDir, "200.html"), []byte(document), 0o600); err != nil {
		t.Fatal(err)
	}

	handler := NewHandler(uiDir)
	request := httptest.NewRequest(http.MethodGet, "/", nil)
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)

	if response.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d", response.Code, http.StatusOK)
	}
	if got := response.Body.String(); got != document {
		t.Fatalf("body = %q, want 200.html fallback at root", got)
	}
}

func TestStaticHandlerPrefersIndexHTML(t *testing.T) {
	uiDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(uiDir, "index.html"), []byte("index"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(uiDir, "200.html"), []byte("svelte fallback"), 0o600); err != nil {
		t.Fatal(err)
	}

	handler := NewHandler(uiDir)
	request := httptest.NewRequest(http.MethodGet, "/some/client/route", nil)
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)

	if got := response.Body.String(); got != "index" {
		t.Fatalf("body = %q, want index.html to take precedence", got)
	}
}

func TestStaticHandlerUsesCurrentSvelteFallback(t *testing.T) {
	uiDir := t.TempDir()
	const document = "<html>legacy Svelte fallback</html>"
	if err := os.WriteFile(filepath.Join(uiDir, "200.html"), []byte(document), 0o600); err != nil {
		t.Fatal(err)
	}

	handler := NewHandler(uiDir)
	request := httptest.NewRequest(http.MethodGet, "/oauth/authorize", nil)
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)

	if response.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d", response.Code, http.StatusOK)
	}
	if got := response.Body.String(); got != document {
		t.Fatalf("body = %q, want 200.html fallback", got)
	}
}

func TestStaticHandlerDoesNotFallbackForMissingAsset(t *testing.T) {
	uiDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(uiDir, "index.html"), []byte("<html>SPA</html>"), 0o600); err != nil {
		t.Fatal(err)
	}

	handler := NewHandler(uiDir)
	request := httptest.NewRequest(http.MethodGet, "/_app/missing.js", nil)
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)

	if response.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want %d", response.Code, http.StatusNotFound)
	}
}

func TestStoreBackedRoutesAreMounted(t *testing.T) {
	store, err := database.OpenPath(context.Background(), filepath.Join(t.TempDir(), "control-plane.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	t.Setenv("TOOLSMITH_API_TOKEN", "events-test-token")
	handler := NewHandlerWithStore(t.TempDir(), store, events.New())

	brain := httptest.NewRecorder()
	handler.ServeHTTP(brain, httptest.NewRequest(http.MethodGet, "/brain/v1/watch", nil))
	if brain.Code != http.StatusMethodNotAllowed {
		t.Fatalf("Brain watch GET status=%d, want 405", brain.Code)
	}
	if got := brain.Header().Get("Allow"); got != http.MethodPost {
		t.Fatalf("Brain watch Allow=%q, want POST", got)
	}

	dashboard := httptest.NewRecorder()
	handler.ServeHTTP(dashboard, httptest.NewRequest(http.MethodGet, "/api/events", nil))
	if dashboard.Code != http.StatusUnauthorized {
		t.Fatalf("dashboard event unauthenticated status=%d, want 401", dashboard.Code)
	}
}

func TestDashboardEndpointUsesBearerAPIKeyAndConsoleSnapshotShape(t *testing.T) {
	t.Setenv("TOOLSMITH_API_TOKEN", "console-instance-token")
	store, err := database.OpenPath(context.Background(), filepath.Join(t.TempDir(), "dashboard.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.DB().Close()
	handler := NewHandlerWithStore(t.TempDir(), store, events.New())
	defer handler.Close()

	request := httptest.NewRequest(http.MethodGet, "/api/dashboard", nil)
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusUnauthorized {
		t.Fatalf("missing bearer status=%d, want 401", response.Code)
	}

	request = httptest.NewRequest(http.MethodGet, "/api/dashboard", nil)
	request.Header.Set("Authorization", "Bearer wrong-token")
	response = httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusUnauthorized {
		t.Fatalf("wrong bearer status=%d, want 401", response.Code)
	}

	request = httptest.NewRequest(http.MethodGet, "/api/dashboard", nil)
	request.Header.Set("Authorization", "Bearer console-instance-token")
	response = httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("dashboard status=%d body=%s", response.Code, response.Body.String())
	}
	if response.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("cache-control=%q", response.Header().Get("Cache-Control"))
	}
	var body struct {
		Host struct {
			System struct {
				CPU    map[string]any `json:"cpu"`
				Memory map[string]any `json:"memory"`
			} `json:"system"`
			Service map[string]any `json:"service"`
		} `json:"host"`
		ToolCount      int            `json:"toolCount"`
		ToolRiskCounts map[string]int `json:"toolRiskCounts"`
		ApprovalCount  int            `json:"approvalCount"`
		ToolCallsToday int64          `json:"toolCallsToday"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body.ToolCount == 0 || body.Host.System.CPU["logical_cores"] == nil || body.Host.System.Memory["total_bytes"] == nil || body.Host.Service["transport"] != "http" {
		t.Fatalf("incomplete console dashboard payload: %s", response.Body.String())
	}
	if _, ok := body.ToolRiskCounts["low"]; !ok {
		t.Fatalf("missing risk counts: %v", body.ToolRiskCounts)
	}
}

func TestDashboardEndpointRejectsNonGet(t *testing.T) {
	t.Setenv("TOOLSMITH_API_TOKEN", "console-instance-token")
	store, err := database.OpenPath(context.Background(), filepath.Join(t.TempDir(), "dashboard.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.DB().Close()
	handler := NewHandlerWithStore(t.TempDir(), store, events.New())
	defer handler.Close()
	request := httptest.NewRequest(http.MethodPost, "/api/dashboard", nil)
	request.Header.Set("Authorization", "Bearer console-instance-token")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusMethodNotAllowed {
		t.Fatalf("status=%d, want 405", response.Code)
	}
}

func TestDashboardAPIServesProjectsAndPaginatedLogs(t *testing.T) {
	t.Setenv("TOOLSMITH_API_TOKEN", "console-instance-token")
	store, err := database.OpenPath(context.Background(), filepath.Join(t.TempDir(), "dashboard.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.DB().Close()
	if _, err := store.DB().Exec(`INSERT INTO projects(id,name,root,summary,created_at,updated_at) VALUES('p1','Demo','/tmp/demo','summary','2026-01-01','2026-01-01')`); err != nil {
		t.Fatal(err)
	}
	if _, err := store.DB().Exec(`INSERT INTO tool_call_logs(id,timestamp,tool_name,status) VALUES('l1','2026-12-31T10:00:00.000Z','system_info','success')`); err != nil {
		t.Fatal(err)
	}
	handler := NewHandlerWithStore(t.TempDir(), store, events.New())
	defer handler.Close()
	request := func(path string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.Header.Set("Authorization", "Bearer console-instance-token")
		res := httptest.NewRecorder()
		handler.ServeHTTP(res, req)
		return res
	}
	projects := request("/api/projects")
	if projects.Code != http.StatusOK || !strings.Contains(projects.Body.String(), `"name":"Demo"`) {
		t.Fatalf("projects response %d: %s", projects.Code, projects.Body.String())
	}
	logs := request("/api/logs?page=1&pageSize=10")
	if logs.Code != http.StatusOK || !strings.Contains(logs.Body.String(), `"toolName":"system_info"`) || !strings.Contains(logs.Body.String(), `"total":1`) {
		t.Fatalf("logs response %d: %s", logs.Code, logs.Body.String())
	}
}

func TestConfigAPITokenAuthenticatesAllHTTPAPIConsumers(t *testing.T) {
	const expectedToken = "config-fallback-token-for-test"
	configPath := filepath.Join(t.TempDir(), "config.yml")
	if err := os.WriteFile(configPath, []byte("security:\n  api_token: "+expectedToken+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TOOLSMITH_CONFIG", configPath)
	t.Setenv("TOOLSMITH_API_TOKEN", "")

	store, err := database.OpenPath(context.Background(), filepath.Join(t.TempDir(), "config-token.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	handler := NewHandlerWithStore(t.TempDir(), store, events.New())
	defer handler.Close()

	paths := []string{"/api/dashboard", "/api/projects", "/api/logs", "/api/tools", "/api/approvals", "/api/terminals"}
	for _, path := range paths {
		t.Run(path, func(t *testing.T) {
			request := httptest.NewRequest(http.MethodGet, path, nil)
			request.Header.Set("Authorization", "Bearer "+expectedToken)
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, request)
			if response.Code == http.StatusUnauthorized || response.Code == http.StatusServiceUnavailable {
				t.Fatalf("configured token was not accepted by %s (status %d)", path, response.Code)
			}
		})
	}

	server := httptest.NewServer(handler)
	defer server.Close()
	request, err := http.NewRequest(http.MethodGet, server.URL+"/api/server/overview", nil)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Authorization", "Bearer "+expectedToken)
	response, err := server.Client().Do(request)
	if err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	if response.StatusCode == http.StatusUnauthorized || response.StatusCode == http.StatusServiceUnavailable {
		t.Fatalf("configured token was not accepted by server-mode API (status %d)", response.StatusCode)
	}

	wsURL := "ws" + strings.TrimPrefix(server.URL, "http") + "/browser/ws"
	conn, _, err := websocket.DefaultDialer.Dial(wsURL, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if err := conn.WriteJSON(map[string]any{"type": "auth", "token": expectedToken, "clientId": "config-token-test"}); err != nil {
		t.Fatal(err)
	}
	var auth map[string]any
	if err := conn.ReadJSON(&auth); err != nil {
		t.Fatal(err)
	}
	if auth["type"] != "auth_ok" {
		t.Fatalf("browser extension rejected configured token: %v", auth["type"])
	}

	mcpBody := `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-03-26","clientInfo":{"name":"config-test","version":"1"}}}`
	mcpRequest, err := http.NewRequest(http.MethodPost, server.URL+"/mcp", strings.NewReader(mcpBody))
	if err != nil {
		t.Fatal(err)
	}
	mcpRequest.Header.Set("Authorization", "Bearer "+expectedToken)
	mcpRequest.Header.Set("Content-Type", "application/json")
	mcpResponse, err := server.Client().Do(mcpRequest)
	if err != nil {
		t.Fatal(err)
	}
	mcpResponse.Body.Close()
	if mcpResponse.StatusCode == http.StatusUnauthorized {
		t.Fatal("MCP rejected configured token")
	}
}

func TestConfiguredAPITokenPrefersEnvironmentAndFailsClosedOnInvalidConfig(t *testing.T) {
	configPath := filepath.Join(t.TempDir(), "config.yml")
	if err := os.WriteFile(configPath, []byte("security:\n  api_token: config-value\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TOOLSMITH_CONFIG", configPath)
	t.Setenv("TOOLSMITH_API_TOKEN", "environment-value")
	if got := configuredAPIToken(); got != "environment-value" {
		t.Fatal("environment token did not take precedence")
	}
	t.Setenv("TOOLSMITH_API_TOKEN", "")
	if got := configuredAPIToken(); got != "config-value" {
		t.Fatal("config token fallback was not loaded")
	}
	if err := os.WriteFile(configPath, []byte("security: [invalid"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := configuredAPIToken(); got != "" {
		t.Fatal("invalid config must not produce an API token")
	}
}

func TestBrainProjectRoutesRequireAPITokenAndExposePairingState(t *testing.T) {
	t.Setenv("TOOLSMITH_API_TOKEN", "brain-console-test-token")
	store, err := database.OpenPath(context.Background(), filepath.Join(t.TempDir(), "brain-console.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	project := "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"
	now := "2027-01-01T00:00:00Z"
	if _, err := store.DB().Exec(`INSERT INTO projects(id,name,root,created_at,updated_at) VALUES(?,?,?,?,?)`, project, "brain-test", t.TempDir(), now, now); err != nil {
		t.Fatal(err)
	}
	app := NewHandlerWithStore(t.TempDir(), store, events.New())
	defer app.Close()
	call := func(method, action, body, token string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, "/api/projects/"+project+"/brain/"+action, strings.NewReader(body))
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		rec := httptest.NewRecorder()
		app.ServeHTTP(rec, req)
		return rec
	}
	if got := call(http.MethodGet, "status", "", ""); got.Code != http.StatusUnauthorized {
		t.Fatalf("unauthorized status=%d body=%s", got.Code, got.Body.String())
	}
	created := call(http.MethodPost, "hub", `{"confirm":true,"categories":["knowledge","decision"]}`, "brain-console-test-token")
	if created.Code != http.StatusOK {
		t.Fatalf("hub status=%d body=%s", created.Code, created.Body.String())
	}
	status := call(http.MethodGet, "status", "", "brain-console-test-token")
	if status.Code != http.StatusOK || !strings.Contains(status.Body.String(), `"mode":"hub"`) {
		t.Fatalf("status=%d body=%s", status.Code, status.Body.String())
	}
	review := call(http.MethodGet, "review", "", "brain-console-test-token")
	if review.Code != http.StatusOK || !strings.Contains(review.Body.String(), `"notes":[]`) || !strings.Contains(review.Body.String(), `"activity":[]`) {
		t.Fatalf("review=%d body=%s", review.Code, review.Body.String())
	}
	preview := call(http.MethodPost, "preview", `{"categories":["summary","knowledge"]}`, "brain-console-test-token")
	if preview.Code != http.StatusOK || !strings.Contains(preview.Body.String(), `"local"`) || !strings.Contains(preview.Body.String(), `"counts"`) {
		t.Fatalf("preview=%d body=%s", preview.Code, preview.Body.String())
	}
}

func TestConsoleProjectDetailAPIContract(t *testing.T) {
	t.Setenv("TOOLSMITH_API_TOKEN", "console-instance-token")
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "AGENTS.md"), []byte("# Agent instructions\nUse Go."), 0o600); err != nil {
		t.Fatal(err)
	}
	store, err := database.OpenPath(context.Background(), filepath.Join(t.TempDir(), "project-detail.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	const projectID = "11111111-1111-4111-8111-111111111111"
	if _, err := store.DB().Exec(`INSERT INTO projects(id,name,root,summary,summary_updated_by,summary_updated_at,last_agent,last_active_at,created_at,updated_at) VALUES(?,?,?,?,?,?,?,?,?,?)`, projectID, "toolsmith-mcp", root, "Project summary", "agent-a", "2027-01-01T00:00:00Z", "agent-a", "2027-01-01T00:00:00Z", "2026-12-01T00:00:00Z", "2027-01-01T00:00:00Z"); err != nil {
		t.Fatal(err)
	}
	if _, err := store.DB().Exec(`INSERT INTO project_notes(id,project_id,kind,agent,summary,done,next,files,pinned,created_at,updated_at) VALUES(?,?,?,?,?,?,?,?,?,?,?)`, "note-1", projectID, "handoff", "agent-a", "Handoff summary", `["done item"]`, `["next item"]`, `["backend-go/main.go"]`, 1, "2027-01-01T00:00:00Z", "2027-01-01T00:00:00Z"); err != nil {
		t.Fatal(err)
	}
	if _, err := store.DB().Exec(`INSERT INTO project_todos(id,project_id,title,status,position,updated_by,created_at,updated_at) VALUES(?,?,?,?,?,?,?,?)`, "todo-1", projectID, "Fix detail API", "in_progress", 2, "agent-a", "2027-01-01T00:00:00Z", "2027-01-01T00:00:00Z"); err != nil {
		t.Fatal(err)
	}
	if _, err := store.DB().Exec(`INSERT INTO project_todos(id,project_id,title,status,position,created_at,updated_at) VALUES(?,?,?,?,?,?,?)`, "todo-2", projectID, "Already done", "completed", 1, "2026-12-31T00:00:00Z", "2026-12-31T00:00:00Z"); err != nil {
		t.Fatal(err)
	}
	if _, err := store.DB().Exec(`INSERT INTO project_activity(id,project_id,session_id,agent,action,detail,path,created_at) VALUES(?,?,?,?,?,?,?,?)`, "activity-1", projectID, "session-1", "toolsmith-go", "edit", "updated handler", "backend-go/main.go", "2027-01-01T00:00:00Z"); err != nil {
		t.Fatal(err)
	}
	handler := NewHandlerWithStore(t.TempDir(), store, events.New())
	defer handler.Close()
	request := func(method, path, token string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, nil)
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		res := httptest.NewRecorder()
		handler.ServeHTTP(res, req)
		return res
	}
	response := request(http.MethodGet, "/api/projects/"+projectID, "console-instance-token")
	if response.Code != http.StatusOK {
		t.Fatalf("detail status=%d body=%s", response.Code, response.Body.String())
	}
	if got := response.Header().Get("Content-Type"); !strings.HasPrefix(got, "application/json") {
		t.Fatalf("content type=%q", got)
	}
	var body struct {
		Project struct {
			ID        string `json:"id"`
			Name      string `json:"name"`
			Summary   string `json:"summary"`
			OpenTodos int    `json:"openTodos"`
			Notes     int    `json:"notes"`
		} `json:"project"`
		RepoDocs []struct {
			File      string `json:"file"`
			Content   string `json:"content"`
			Truncated bool   `json:"truncated"`
		} `json:"repoDocs"`
		Notes []struct {
			ID     string   `json:"id"`
			Done   []string `json:"done"`
			Next   []string `json:"next"`
			Files  []string `json:"files"`
			Pinned bool     `json:"pinned"`
		} `json:"notes"`
		Todos []struct {
			ID        string `json:"id"`
			ProjectID string `json:"projectId"`
			Status    string `json:"status"`
			Position  int    `json:"position"`
		} `json:"todos"`
		Activity []struct {
			ID        string `json:"id"`
			ProjectID string `json:"projectId"`
			SessionID string `json:"sessionId"`
			Agent     string `json:"agent"`
			Path      string `json:"path"`
		} `json:"activity"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body.Project.ID != projectID || body.Project.Name != "toolsmith-mcp" || body.Project.Summary != "Project summary" || body.Project.OpenTodos != 1 || body.Project.Notes != 1 {
		t.Fatalf("project view mismatch: %+v", body.Project)
	}
	if len(body.RepoDocs) != 1 || body.RepoDocs[0].File != "AGENTS.md" || !strings.Contains(body.RepoDocs[0].Content, "Use Go.") || body.RepoDocs[0].Truncated {
		t.Fatalf("repo docs mismatch: %+v", body.RepoDocs)
	}
	if len(body.Notes) != 1 || body.Notes[0].ID != "note-1" || !body.Notes[0].Pinned || len(body.Notes[0].Done) != 1 || len(body.Notes[0].Next) != 1 || len(body.Notes[0].Files) != 1 {
		t.Fatalf("notes mismatch: %+v", body.Notes)
	}
	if len(body.Todos) != 2 || body.Todos[0].ID != "todo-2" || body.Todos[1].ProjectID != projectID || body.Todos[1].Status != "in_progress" || body.Todos[1].Position != 2 {
		t.Fatalf("todos mismatch: %+v", body.Todos)
	}
	if len(body.Activity) != 1 || body.Activity[0].ProjectID != projectID || body.Activity[0].SessionID != "session-1" || body.Activity[0].Agent != "toolsmith" || body.Activity[0].Path != "backend-go/main.go" {
		t.Fatalf("activity mismatch: %+v", body.Activity)
	}
	activityResponse := request(http.MethodGet, "/api/projects/"+projectID+"/activity", "console-instance-token")
	if activityResponse.Code != http.StatusOK || !strings.Contains(activityResponse.Body.String(), `"agent":"toolsmith"`) || strings.Contains(activityResponse.Body.String(), `"agent":"toolsmith-go"`) {
		t.Fatalf("activity presentation status=%d body=%s", activityResponse.Code, activityResponse.Body.String())
	}
	if got := request(http.MethodGet, "/api/projects/"+projectID, "").Code; got != http.StatusUnauthorized {
		t.Fatalf("unauthenticated status=%d", got)
	}
	if got := request(http.MethodGet, "/api/projects/99999999-9999-4999-8999-999999999999", "console-instance-token").Code; got != http.StatusNotFound {
		t.Fatalf("missing project status=%d", got)
	}
	if got := request(http.MethodPut, "/api/projects/"+projectID, "console-instance-token").Code; got != http.StatusMethodNotAllowed {
		t.Fatalf("unsupported method status=%d", got)
	}
}
