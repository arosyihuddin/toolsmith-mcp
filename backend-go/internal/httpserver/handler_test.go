package httpserver

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/arosyihuddin/toolsmith-mcp/backend-go/internal/database"
	"github.com/arosyihuddin/toolsmith-mcp/backend-go/internal/events"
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
