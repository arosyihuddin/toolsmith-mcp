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
	"time"

	"github.com/arosyihuddin/toolsmith-mcp/backend-go/internal/database"
	"github.com/gorilla/websocket"
)

func TestGoServerTerminalAndServerModeRoutes(t *testing.T) {
	t.Setenv("TOOLSMITH_API_TOKEN", "integration-token")
	t.Setenv("TOOLSMITH_TERMINAL_IDLE_TIMEOUT_MS", "0")
	t.Setenv("SHELL", "/bin/sh")
	t.Setenv("TOOLSMITH_SCOPE_COMMANDS", "0")
	root := t.TempDir()
	ui := filepath.Join(root, "ui")
	if err := os.MkdirAll(ui, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ui, "index.html"), []byte("<!doctype html><title>console</title>"), 0600); err != nil {
		t.Fatal(err)
	}
	store, err := database.OpenPath(context.Background(), filepath.Join(root, "data.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	app := NewHandlerWithStore(ui, store, nil)
	server := httptest.NewServer(app)
	defer func() { server.Close(); app.Close() }()
	req, _ := http.NewRequest(http.MethodPost, server.URL+"/api/terminals", strings.NewReader(`{"cwd":"/tmp","title":"Integration PTY","scope":"general"}`))
	req.Header.Set("Authorization", "Bearer integration-token")
	req.Header.Set("Content-Type", "application/json")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	var created struct {
		Terminal struct {
			ID string `json:"id"`
		} `json:"terminal"`
	}
	if err := json.NewDecoder(res.Body).Decode(&created); err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != 201 || created.Terminal.ID == "" {
		t.Fatalf("create=%d %+v", res.StatusCode, created)
	}
	wsURL := "ws" + strings.TrimPrefix(server.URL, "http") + "/api/terminal/socket?id=" + created.Terminal.ID
	header := http.Header{"Authorization": []string{"Bearer integration-token"}}
	conn, _, err := websocket.DefaultDialer.Dial(wsURL, header)
	if err != nil {
		t.Fatal(err)
	}
	_ = conn.SetReadDeadline(time.Now().Add(3 * time.Second))
	var snapshot map[string]any
	if err := conn.ReadJSON(&snapshot); err != nil {
		t.Fatal(err)
	}
	if snapshot["type"] != "snapshot" {
		t.Fatalf("snapshot=%v", snapshot)
	}
	if err := conn.WriteJSON(map[string]any{"type": "input", "data": "stty -echo; printf 'INTEGRATION_PTY_OK\\n'\n"}); err != nil {
		t.Fatal(err)
	}
	found := false
	for i := 0; i < 5; i++ {
		var msg map[string]any
		if err := conn.ReadJSON(&msg); err != nil {
			t.Fatal(err)
		}
		if msg["type"] == "output" && strings.Contains(msg["data"].(string), "INTEGRATION_PTY_OK") {
			found = true
			break
		}
	}
	conn.Close()
	if !found {
		t.Fatal("PTY output not delivered")
	}
	overview := httptest.NewRecorder()
	app.ServeHTTP(overview, httptest.NewRequest(http.MethodGet, server.URL+"/api/server/overview", nil))
	if overview.Code != http.StatusUnauthorized {
		t.Fatalf("server mode auth=%d", overview.Code)
	}
	req, _ = http.NewRequest(http.MethodGet, server.URL+"/api/server/overview", nil)
	req.Header.Set("Authorization", "Bearer integration-token")
	res, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != 200 {
		t.Fatalf("server mode overview=%d", res.StatusCode)
	}
}
