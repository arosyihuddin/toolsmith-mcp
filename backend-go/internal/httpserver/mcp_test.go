package httpserver

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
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

func TestRealExtensionWebSocketOAuthHandshakeOnLocalDevServer(t *testing.T) {
	store, err := database.OpenPath(context.Background(), filepath.Join(t.TempDir(), "extension-ws.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	t.Setenv("TOOLSMITH_API_TOKEN", "")
	t.Setenv("MCP_PUBLIC_URL", "https://toolsmith.example")
	t.Setenv("MCP_HTTP_PATH", "/mcp")

	handler := NewHandlerWithStore(t.TempDir(), store, events.New())
	server := httptest.NewServer(handler)
	defer server.Close()
	defer handler.Close()
	resource := server.URL + "/mcp"
	token := "real-extension-oauth-token"
	hash := sha256.Sum256([]byte(token))
	_, err = store.DB().ExecContext(context.Background(), `INSERT INTO oauth_tokens(token_hash,client_id,token_type,scopes,resource,expires_at,created_at) VALUES(?,?,'access',?,?,?,?)`, hex.EncodeToString(hash[:]), "extension-client", `["mcp:tools"]`, resource, time.Now().Unix()+300, time.Now().Unix())
	if err != nil {
		t.Fatal(err)
	}

	wsURL := "ws" + strings.TrimPrefix(server.URL, "http") + "/browser/ws"
	conn, response, err := websocket.DefaultDialer.Dial(wsURL, nil)
	if err != nil {
		if response != nil {
			t.Fatalf("extension WebSocket upgrade failed: status=%d", response.StatusCode)
		}
		t.Fatal(err)
	}
	defer conn.Close()

	// Exact first-message shape sent by browser-control.js in the
	// installed Toolsmith extension.
	if err := conn.WriteJSON(map[string]any{
		"type": "auth", "token": token, "clientId": "browser_extension_e2e",
		"label": "Chrome di Linux", "version": "0.4.2",
	}); err != nil {
		t.Fatal(err)
	}
	var auth map[string]any
	if err := conn.ReadJSON(&auth); err != nil {
		t.Fatal(err)
	}
	if auth["type"] != "auth_ok" {
		t.Fatalf("extension OAuth auth response=%v", auth)
	}
	if err := conn.WriteJSON(map[string]any{"type": "ping"}); err != nil {
		t.Fatal(err)
	}
	var pong map[string]any
	if err := conn.ReadJSON(&pong); err != nil {
		t.Fatal(err)
	}
	if pong["type"] != "pong" {
		t.Fatalf("extension keepalive response=%v", pong)
	}
	if clients := handler.browser.ListClients(); len(clients) != 1 || clients[0].ClientID != "browser_extension_e2e" || clients[0].Label != "Chrome di Linux" {
		t.Fatalf("extension was not registered: %+v", clients)
	}
}

func TestExtensionOAuthDiscoveryRegistrationAndWebSocketHandshake(t *testing.T) {
	store, err := database.OpenPath(context.Background(), filepath.Join(t.TempDir(), "extension-oauth.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	t.Setenv("TOOLSMITH_API_TOKEN", "")
	t.Setenv("MCP_PUBLIC_URL", "")
	t.Setenv("MCP_HTTP_PATH", "/mcp")
	t.Setenv("TOOLSMITH_OAUTH_USERNAME", "extension-admin")
	t.Setenv("TOOLSMITH_OAUTH_PASSWORD", "extension-test-password")
	uiDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(uiDir, "index.html"), []byte("<!doctype html><html><head></head><body>Toolsmith UI</body></html>"), 0o600); err != nil {
		t.Fatal(err)
	}
	handler := NewHandlerWithStore(uiDir, store, events.New())
	server := httptest.NewServer(handler)
	defer server.Close()
	defer handler.Close()
	client := server.Client()

	// Exact discovery request made by background.js discoverServer().
	discoveryResponse, err := client.Get(server.URL + "/.well-known/oauth-authorization-server")
	if err != nil {
		t.Fatal(err)
	}
	var discovery map[string]any
	if discoveryResponse.Header.Get("Content-Type") != "application/json; charset=utf-8" {
		t.Fatalf("discovery content type=%q", discoveryResponse.Header.Get("Content-Type"))
	}
	if err := json.NewDecoder(discoveryResponse.Body).Decode(&discovery); err != nil {
		discoveryResponse.Body.Close()
		t.Fatalf("discovery is not JSON: %v", err)
	}
	discoveryResponse.Body.Close()
	if discovery["registration_endpoint"] != server.URL+"/oauth/register" || discovery["authorization_endpoint"] != server.URL+"/oauth/authorize" || discovery["token_endpoint"] != server.URL+"/oauth/token" || discovery["revocation_endpoint"] != server.URL+"/oauth/revoke" {
		t.Fatalf("discovery endpoints=%v", discovery)
	}
	protectedResponse, err := client.Get(server.URL + "/.well-known/oauth-protected-resource")
	if err != nil {
		t.Fatal(err)
	}
	var protected map[string]any
	if err := json.NewDecoder(protectedResponse.Body).Decode(&protected); err != nil {
		protectedResponse.Body.Close()
		t.Fatalf("protected-resource discovery is not JSON: %v", err)
	}
	protectedResponse.Body.Close()
	if protected["resource"] != server.URL+"/mcp" {
		t.Fatalf("protected-resource metadata=%v", protected)
	}

	// Exact dynamic client registration body sent by the extension.
	redirectURI := "https://extension.chromiumapp.org/oauth"
	registrationBody := `{"client_name":"Toolsmith Extension","redirect_uris":["` + redirectURI + `"],"grant_types":["authorization_code","refresh_token"],"response_types":["code"],"token_endpoint_auth_method":"none","scope":"mcp:tools"}`
	registrationResponse, err := client.Post(server.URL+"/oauth/register", "application/json", strings.NewReader(registrationBody))
	if err != nil {
		t.Fatal(err)
	}
	var registration struct {
		ClientID  string   `json:"client_id"`
		Grants    []string `json:"grant_types"`
		Redirects []string `json:"redirect_uris"`
	}
	if registrationResponse.StatusCode != http.StatusCreated {
		body, _ := io.ReadAll(registrationResponse.Body)
		registrationResponse.Body.Close()
		t.Fatalf("registration status=%d body=%s", registrationResponse.StatusCode, body)
	}
	if err := json.NewDecoder(registrationResponse.Body).Decode(&registration); err != nil {
		registrationResponse.Body.Close()
		t.Fatal(err)
	}
	registrationResponse.Body.Close()
	if registration.ClientID == "" || !containsString(registration.Grants, "authorization_code") || len(registration.Redirects) != 1 || registration.Redirects[0] != redirectURI {
		t.Fatalf("registration=%+v", registration)
	}

	// The UI calls /admin/session and then posts the authorization form.
	sessionResponse, err := client.Get(server.URL + "/admin/session")
	if err != nil {
		t.Fatal(err)
	}
	var session map[string]any
	if err := json.NewDecoder(sessionResponse.Body).Decode(&session); err != nil {
		sessionResponse.Body.Close()
		t.Fatalf("admin session is not JSON: %v", err)
	}
	sessionResponse.Body.Close()
	if session["configured"] != true || session["authenticated"] != false {
		t.Fatalf("admin session=%v", session)
	}

	verifier := strings.Repeat("v", 43)
	challengeDigest := sha256.Sum256([]byte(verifier))
	challenge := base64.RawURLEncoding.EncodeToString(challengeDigest[:])
	state := "extension-oauth-state"
	resource := server.URL + "/mcp"
	params := url.Values{
		"response_type": {"code"}, "client_id": {registration.ClientID}, "redirect_uri": {redirectURI},
		"scope": {"mcp:tools"}, "state": {state}, "code_challenge": {challenge},
		"code_challenge_method": {"S256"}, "resource": {resource},
	}
	authorizeURL := server.URL + "/oauth/authorize?" + params.Encode()
	pageResponse, err := client.Get(authorizeURL)
	if err != nil {
		t.Fatal(err)
	}
	page, err := io.ReadAll(pageResponse.Body)
	pageResponse.Body.Close()
	if err != nil || pageResponse.StatusCode != http.StatusOK {
		t.Fatalf("authorize page status=%d err=%v", pageResponse.StatusCode, err)
	}
	marker := `name="toolsmith-oauth-csrf" content="`
	start := strings.Index(string(page), marker)
	if start < 0 {
		t.Fatalf("OAuth page is missing its CSRF meta tag: %s", page)
	}
	start += len(marker)
	end := strings.Index(string(page)[start:], `"`)
	if end < 0 {
		t.Fatal("OAuth CSRF meta tag is malformed")
	}
	csrf := string(page)[start : start+end]
	form := url.Values{}
	for key, values := range params {
		form[key] = values
	}
	form.Set("_oauth_csrf", csrf)
	form.Set("username", "extension-admin")
	form.Set("password", "extension-test-password")
	form.Set("decision", "approve")
	noRedirect := *client
	noRedirect.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	authorizeResponse, err := noRedirect.PostForm(server.URL+"/oauth/authorize", form)
	if err != nil {
		t.Fatal(err)
	}
	location, err := url.Parse(authorizeResponse.Header.Get("Location"))
	if authorizeResponse.StatusCode != http.StatusFound || err != nil {
		body, _ := io.ReadAll(authorizeResponse.Body)
		authorizeResponse.Body.Close()
		t.Fatalf("authorize submit status=%d location=%q body=%s", authorizeResponse.StatusCode, authorizeResponse.Header.Get("Location"), body)
	}
	authorizeResponse.Body.Close()
	if location.Query().Get("state") != state || location.Query().Get("code") == "" {
		t.Fatalf("OAuth callback location=%s", location)
	}

	// Exchange the authorization code exactly as background.js does.
	tokenForm := url.Values{"grant_type": {"authorization_code"}, "code": {location.Query().Get("code")}, "redirect_uri": {redirectURI}, "client_id": {registration.ClientID}, "code_verifier": {verifier}, "resource": {resource}}
	tokenResponse, err := client.PostForm(server.URL+"/oauth/token", tokenForm)
	if err != nil {
		t.Fatal(err)
	}
	var tokens oauthTokenResponse
	if err := json.NewDecoder(tokenResponse.Body).Decode(&tokens); err != nil {
		tokenResponse.Body.Close()
		t.Fatalf("token response is not JSON: %v", err)
	}
	tokenResponse.Body.Close()
	if tokenResponse.StatusCode != http.StatusOK || tokens.AccessToken == "" || tokens.RefreshToken == "" || tokens.Scope != "mcp:tools" {
		t.Fatalf("OAuth token response status=%d fields missing", tokenResponse.StatusCode)
	}

	// Exact first auth message sent by browser-control.js.
	wsURL := "ws" + strings.TrimPrefix(server.URL, "http") + "/browser/ws"
	conn, response, err := websocket.DefaultDialer.Dial(wsURL, nil)
	if err != nil {
		if response != nil {
			t.Fatalf("WebSocket upgrade status=%d", response.StatusCode)
		}
		t.Fatal(err)
	}
	defer conn.Close()
	if err := conn.WriteJSON(map[string]any{"type": "auth", "token": tokens.AccessToken, "clientId": "browser_extension_exact", "label": "Chrome di Linux", "version": "0.7.3"}); err != nil {
		t.Fatal(err)
	}
	var auth map[string]any
	if err := conn.ReadJSON(&auth); err != nil {
		t.Fatal(err)
	}
	if auth["type"] != "auth_ok" {
		t.Fatalf("auth response=%v", auth)
	}
	if err := conn.WriteJSON(map[string]any{"type": "ping"}); err != nil {
		t.Fatal(err)
	}
	var pong map[string]any
	if err := conn.ReadJSON(&pong); err != nil {
		t.Fatal(err)
	}
	if pong["type"] != "pong" {
		t.Fatalf("keepalive response=%v", pong)
	}
}

func TestUnknownProtocolRoutesNeverReturnSPAHTML(t *testing.T) {
	uiDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(uiDir, "index.html"), []byte("<html>SPA fallback</html>"), 0o600); err != nil {
		t.Fatal(err)
	}
	handler := NewHandler(uiDir)
	for _, path := range []string{"/.well-known/unknown", "/oauth/unknown", "/api/unknown", "/browser/unknown"} {
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, path, nil))
		if recorder.Code != http.StatusNotFound || !strings.Contains(recorder.Header().Get("Content-Type"), "application/json") {
			t.Errorf("%s: status=%d content-type=%q body=%q", path, recorder.Code, recorder.Header().Get("Content-Type"), recorder.Body.String())
		}
	}
}
