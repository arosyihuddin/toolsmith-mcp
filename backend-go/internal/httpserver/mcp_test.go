package httpserver

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/arosyihuddin/toolsmith-mcp/backend-go/internal/cli"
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
	if len(listed.Result.Tools) != 72 {
		t.Fatalf("expected 72 tools, got %d: %s", len(listed.Result.Tools), list.Body.String())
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
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("status=%d, want 401", rec.Code)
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

func TestMCPRouteAcceptsConfigAPITokenAndScopedOAuthAccessToken(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	configPath := filepath.Join(root, "config.yml")
	if err := os.WriteFile(configPath, []byte("security:\n  api_token: api-token-from-config\noauth:\n  public_url: https://toolsmith-dev.arosyihuddin.com\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	previousToken, hadToken := os.LookupEnv("TOOLSMITH_API_TOKEN")
	_ = os.Unsetenv("TOOLSMITH_API_TOKEN")
	t.Cleanup(func() {
		if hadToken {
			_ = os.Setenv("TOOLSMITH_API_TOKEN", previousToken)
		} else {
			_ = os.Unsetenv("TOOLSMITH_API_TOKEN")
		}
	})
	t.Setenv("MCP_HTTP_PATH", "/mcp")
	previousPublicURL, hadPublicURL := os.LookupEnv("MCP_PUBLIC_URL")
	_ = os.Unsetenv("MCP_PUBLIC_URL")
	t.Cleanup(func() {
		if hadPublicURL {
			_ = os.Setenv("MCP_PUBLIC_URL", previousPublicURL)
		} else {
			_ = os.Unsetenv("MCP_PUBLIC_URL")
		}
	})
	if err := cli.ApplyConfig(configPath); err != nil {
		t.Fatal(err)
	}
	if got := os.Getenv("TOOLSMITH_API_TOKEN"); got != "api-token-from-config" {
		t.Fatalf("API token from config not applied: %q", got)
	}

	store, err := database.OpenPath(ctx, filepath.Join(root, "control-plane.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	handler := NewHandlerWithStore(root, store, events.New())
	defer handler.Close()

	const oauthToken = "oauth-access-token-for-mcp-test"
	hash := sha256.Sum256([]byte(oauthToken))
	resource := "https://toolsmith-dev.arosyihuddin.com/mcp"
	_, err = store.DB().ExecContext(ctx, `INSERT INTO oauth_tokens(token_hash,client_id,token_type,scopes,resource,expires_at,created_at) VALUES(?,?,'access',?,?,?,?)`, hex.EncodeToString(hash[:]), "test-client", `["mcp:tools"]`, resource, time.Now().Unix()+300, time.Now().Unix())
	if err != nil {
		t.Fatal(err)
	}

	call := func(token string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:48766/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"ping"}`))
		req.Header.Set("Authorization", "Bearer "+token)
		req.RemoteAddr = "127.0.0.1:43122"
		req.Header.Set("X-Forwarded-Host", "toolsmith-dev.arosyihuddin.com")
		req.Header.Set("X-Forwarded-Proto", "https")
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		return rec
	}
	if got := call(oauthToken); got.Code != http.StatusOK {
		t.Fatalf("valid OAuth access token status=%d body=%s", got.Code, got.Body.String())
	}
	untrusted := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:48766/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"ping"}`))
	untrusted.Header.Set("Authorization", "Bearer "+oauthToken)
	untrusted.RemoteAddr = "198.51.100.10:43122"
	untrusted.Header.Set("X-Forwarded-Host", "attacker.example")
	untrusted.Header.Set("X-Forwarded-Proto", "https")
	untrustedResponse := httptest.NewRecorder()
	handler.ServeHTTP(untrustedResponse, untrusted)
	if untrustedResponse.Code != http.StatusOK {
		t.Fatalf("untrusted forwarded headers should be ignored when public_url is configured: status=%d", untrustedResponse.Code)
	}
	spoofed := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:48766/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"ping"}`))
	spoofed.Header.Set("Authorization", "Bearer "+oauthToken)
	spoofed.RemoteAddr = "127.0.0.1:43122"
	spoofed.Header.Set("X-Forwarded-Host", "attacker.example")
	spoofed.Header.Set("X-Forwarded-Proto", "https")
	spoofedResponse := httptest.NewRecorder()
	handler.ServeHTTP(spoofedResponse, spoofed)
	if spoofedResponse.Code != http.StatusUnauthorized {
		t.Fatalf("mismatched trusted forwarded host status=%d, want 401", spoofedResponse.Code)
	}
	if got := call("api-token-from-config"); got.Code != http.StatusOK {
		t.Fatalf("config API token status=%d body=%s", got.Code, got.Body.String())
	}
	if got := call("invalid-token"); got.Code != http.StatusUnauthorized {
		t.Fatalf("invalid token status=%d, want 401", got.Code)
	}
}

func TestMCPRouteRejectsOAuthWithWrongScopeResourceOrExpiry(t *testing.T) {
	ctx := context.Background()
	store, err := database.OpenPath(ctx, filepath.Join(t.TempDir(), "oauth.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	t.Setenv("TOOLSMITH_API_TOKEN", "")
	t.Setenv("MCP_HTTP_PATH", "/mcp")
	t.Setenv("MCP_PUBLIC_URL", "")
	handler := NewHandlerWithStore(t.TempDir(), store, events.New())
	defer handler.Close()

	insert := func(token, scopes, resource string, expiry int64) {
		t.Helper()
		hash := sha256.Sum256([]byte(token))
		_, insertErr := store.DB().ExecContext(ctx, `INSERT INTO oauth_tokens(token_hash,client_id,token_type,scopes,resource,expires_at,created_at) VALUES(?,?,'access',?,?,?,?)`, hex.EncodeToString(hash[:]), "test-client", scopes, resource, expiry, time.Now().Unix())
		if insertErr != nil {
			t.Fatal(insertErr)
		}
	}
	insert("wrong-scope", `["profile"]`, "http://127.0.0.1:48766/mcp", time.Now().Unix()+300)
	insert("wrong-resource", `["mcp:tools"]`, "http://127.0.0.1:48767/mcp", time.Now().Unix()+300)
	insert("expired-token", `["mcp:tools"]`, "http://127.0.0.1:48766/mcp", time.Now().Unix()-1)

	for _, token := range []string{"wrong-scope", "wrong-resource", "expired-token"} {
		req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:48766/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"ping"}`))
		req.Header.Set("Authorization", "Bearer "+token)
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusUnauthorized {
			t.Errorf("token %q status=%d, want 401", token, rec.Code)
		}
	}
}
