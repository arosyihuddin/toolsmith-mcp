package httpserver

import (
	"bytes"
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

func TestMCPRouteInitializeToolsListAndRead(t *testing.T) {
	workspace := t.TempDir()
	if err := os.WriteFile(filepath.Join(workspace, "sample.txt"), []byte("phase one"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TOOLSMITH_API_TOKEN", "test-token")
	t.Setenv("TOOLSMITH_DEFAULT_CWD", workspace)
	handler := NewHandler(t.TempDir())

	request := func(payload string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/mcp", bytes.NewBufferString(payload))
		req.Header.Set("Authorization", "Bearer test-token")
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		return rec
	}

	initialize := request(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-03-26","clientInfo":{"name":"phase1-test","version":"1"}}}`)
	if initialize.Code != http.StatusOK {
		t.Fatalf("initialize status=%d body=%s", initialize.Code, initialize.Body.String())
	}
	var initialized map[string]any
	if err := json.Unmarshal(initialize.Body.Bytes(), &initialized); err != nil {
		t.Fatal(err)
	}
	if initialized["error"] != nil || initialized["result"] == nil {
		t.Fatalf("initialize failed: %s", initialize.Body.String())
	}

	list := request(`{"jsonrpc":"2.0","id":2,"method":"tools/list","params":{}}`)
	var listed struct {
		Result struct {
			Tools []struct {
				Name string `json:"name"`
			} `json:"tools"`
		} `json:"result"`
	}
	if err := json.Unmarshal(list.Body.Bytes(), &listed); err != nil {
		t.Fatal(err)
	}
	if len(listed.Result.Tools) != 56 {
		t.Fatalf("expected 56 tools, got %d: %s", len(listed.Result.Tools), list.Body.String())
	}

	read := request(`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"read","arguments":{"path":"sample.txt"}}}`)
	var called map[string]any
	if err := json.Unmarshal(read.Body.Bytes(), &called); err != nil {
		t.Fatal(err)
	}
	if called["error"] != nil || called["result"] == nil {
		t.Fatalf("read call failed: %s", read.Body.String())
	}
}

func TestMCPRouteFailsClosedWithoutToken(t *testing.T) {
	t.Setenv("TOOLSMITH_API_TOKEN", "")
	handler := NewHandler(t.TempDir())
	req := httptest.NewRequest(http.MethodPost, "/mcp", bytes.NewBufferString(`{"jsonrpc":"2.0","id":1,"method":"ping"}`))
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("status=%d, want 503", rec.Code)
	}
}

func TestBrowserWebSocketAuthAndMCPDispatch(t *testing.T) {
	store, err := database.OpenPath(context.Background(), filepath.Join(t.TempDir(), "browser.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	t.Setenv("TOOLSMITH_API_TOKEN", "browser-test-token")
	handler := NewHandlerWithStore(t.TempDir(), store, events.New())
	server := httptest.NewServer(handler)
	defer server.Close()
	wsURL := "ws" + strings.TrimPrefix(server.URL, "http") + "/browser/ws"
	conn, _, err := websocket.DefaultDialer.Dial(wsURL, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if err = conn.WriteJSON(map[string]any{"type": "auth", "token": "browser-test-token", "clientId": "test-extension", "label": "Fake Extension", "version": "0.6.0"}); err != nil {
		t.Fatal(err)
	}
	var auth map[string]any
	if err = conn.ReadJSON(&auth); err != nil {
		t.Fatal(err)
	}
	if auth["type"] != "auth_ok" {
		t.Fatalf("auth response=%v", auth)
	}
	if err = conn.WriteJSON(map[string]any{"type": "ping"}); err != nil {
		t.Fatal(err)
	}
	var pong map[string]any
	if err = conn.ReadJSON(&pong); err != nil {
		t.Fatal(err)
	}
	if pong["type"] != "pong" {
		t.Fatalf("ping response=%v", pong)
	}
	initBody := `{"jsonrpc":"2.0","id":41,"method":"initialize","params":{"protocolVersion":"2025-03-26","clientInfo":{"name":"Fake MCP Client","title":"Test Agent","version":"1.2.3","icons":[{"src":"https://example.com/icon.png"}]}}}`
	initReq, _ := http.NewRequest(http.MethodPost, server.URL+"/mcp", strings.NewReader(initBody))
	initReq.Header.Set("Authorization", "Bearer browser-test-token")
	initReq.Header.Set("Content-Type", "application/json")
	initReq.Header.Set("Mcp-Session-Id", "browser-test-session")
	initResponse, initErr := server.Client().Do(initReq)
	if initErr != nil {
		t.Fatal(initErr)
	}
	_ = initResponse.Body.Close()
	result := make(chan map[string]any, 1)
	go func() {
		body := `{"jsonrpc":"2.0","id":42,"method":"tools/call","params":{"name":"browser_tab_list","arguments":{}}}`
		request, _ := http.NewRequest(http.MethodPost, server.URL+"/mcp", strings.NewReader(body))
		request.Header.Set("Authorization", "Bearer browser-test-token")
		request.Header.Set("Content-Type", "application/json")
		request.Header.Set("Mcp-Session-Id", "browser-test-session")
		response, requestErr := server.Client().Do(request)
		if requestErr != nil {
			result <- map[string]any{"error": requestErr.Error()}
			return
		}
		defer response.Body.Close()
		var payload map[string]any
		_ = json.NewDecoder(response.Body).Decode(&payload)
		result <- payload
	}()
	var command map[string]any
	if err = conn.ReadJSON(&command); err != nil {
		t.Fatal(err)
	}
	if command["type"] != "command" || command["method"] != "tabs.list" || command["id"] == nil {
		t.Fatalf("command=%v", command)
	}
	caller, ok := command["caller"].(map[string]any)
	if !ok || caller["name"] != "Fake MCP Client" || caller["icon"] != "https://example.com/icon.png" {
		t.Fatalf("caller identity=%v", command["caller"])
	}
	if err = conn.WriteJSON(map[string]any{"type": "result", "id": command["id"], "ok": true, "result": []any{map[string]any{"id": 12, "title": "Test tab"}}}); err != nil {
		t.Fatal(err)
	}
	response := <-result
	if response["error"] != nil {
		t.Fatalf("MCP response=%v", response)
	}
	rpcResult := response["result"].(map[string]any)
	contents := rpcResult["content"].([]any)
	var output map[string]any
	if err = json.Unmarshal([]byte(contents[0].(map[string]any)["text"].(string)), &output); err != nil {
		t.Fatal(err)
	}
	if output["tabs"] == nil {
		t.Fatalf("browser tool output=%v", output)
	}
}
