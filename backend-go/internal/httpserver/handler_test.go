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
