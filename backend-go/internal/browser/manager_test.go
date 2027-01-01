package browser

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/arosyihuddin/toolsmith-mcp/backend-go/internal/database"
)

type fakeSocket struct {
	mu        sync.Mutex
	sent      [][]byte
	closed    bool
	closeCode int
}

func (s *fakeSocket) Send(data []byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return errors.New("closed")
	}
	s.sent = append(s.sent, append([]byte(nil), data...))
	return nil
}
func (s *fakeSocket) Close(code int, _ string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.closed = true
	s.closeCode = code
	return nil
}
func (s *fakeSocket) isClosed() bool { s.mu.Lock(); defer s.mu.Unlock(); return s.closed }
func (s *fakeSocket) messages() []map[string]any {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]map[string]any, 0, len(s.sent))
	for _, raw := range s.sent {
		var v map[string]any
		_ = json.Unmarshal(raw, &v)
		out = append(out, v)
	}
	return out
}
func auth(t *testing.T, m *Manager, s *fakeSocket, request *http.Request, id, token string) {
	t.Helper()
	m.Attach(s, request)
	raw, _ := json.Marshal(map[string]any{"type": "auth", "token": token, "clientId": id, "label": "Chrome", "version": "0.6.0"})
	m.HandleMessage(s, raw, context.Background())
}

func TestAuthFirstMessageAndPingPong(t *testing.T) {
	m := NewManager("test-token", nil)
	m.SetTimeouts(time.Second, time.Second)
	s := &fakeSocket{}
	req := httptest.NewRequest("GET", "http://127.0.0.1:48765/browser/ws", nil)
	m.Attach(s, req)
	m.HandleMessage(s, []byte(`{"type":"ping"}`), context.Background())
	msgs := s.messages()
	if len(msgs) != 1 || msgs[0]["type"] != "pong" {
		t.Fatalf("ping response=%v", msgs)
	}
	m.HandleMessage(s, []byte(`{"type":"auth","token":"bad","clientId":"c1"}`), context.Background())
	if !s.isClosed() || s.closeCode != 1008 {
		t.Fatalf("invalid auth close=%v code=%d", s.closed, s.closeCode)
	}
	if len(m.ListClients()) != 0 {
		t.Fatal("invalid client registered")
	}
}
func TestDispatchCorrelationAndClientSelection(t *testing.T) {
	m := NewManager("token", nil)
	m.SetTimeouts(time.Second, time.Second)
	s := &fakeSocket{}
	req := httptest.NewRequest("GET", "http://127.0.0.1:48765/browser/ws", nil)
	auth(t, m, s, req, "client-1", "token")
	if got := s.messages()[0]["type"]; got != "auth_ok" {
		t.Fatalf("auth response=%v", got)
	}
	done := make(chan error, 1)
	go func() {
		value, err := m.Dispatch(context.Background(), "tabs.list", map[string]any{"active": true}, DispatchOptions{Client: "Chrome"})
		if err == nil && value.(map[string]any)["tabs"] != "ok" {
			err = errors.New("wrong correlated result")
		}
		done <- err
	}()
	var command map[string]any
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		msgs := s.messages()
		if len(msgs) > 1 {
			command = msgs[1]
			break
		}
		time.Sleep(time.Millisecond)
	}
	if command == nil || command["type"] != "command" || command["method"] != "tabs.list" {
		t.Fatalf("command=%v", command)
	}
	reply, _ := json.Marshal(map[string]any{"type": "result", "id": command["id"], "ok": true, "result": map[string]any{"tabs": "ok"}})
	m.HandleMessage(s, reply, context.Background())
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}
func TestDispatchTimeoutAndDisconnectCleanup(t *testing.T) {
	m := NewManager("token", nil)
	m.SetTimeouts(25*time.Millisecond, time.Second)
	s := &fakeSocket{}
	req := httptest.NewRequest("GET", "http://127.0.0.1:48765/browser/ws", nil)
	auth(t, m, s, req, "c1", "token")
	_, err := m.Dispatch(context.Background(), "snapshot", nil, DispatchOptions{})
	if err == nil {
		t.Fatal("expected command timeout")
	}
	if len(m.clients["c1"].pending) != 0 {
		t.Fatal("timed out command was not cleaned")
	}
	m.SetTimeouts(time.Second, time.Second)
	done := make(chan error, 1)
	go func() { _, err := m.Dispatch(context.Background(), "snapshot", nil, DispatchOptions{}); done <- err }()
	for len(s.messages()) < 2 {
		time.Sleep(time.Millisecond)
	}
	m.HandleClose(s)
	if err := <-done; err == nil {
		t.Fatal("disconnect should reject pending command")
	}
	if len(m.ListClients()) != 0 {
		t.Fatal("disconnected client remains registered")
	}
}
func TestReconnectReplacesOldSocketAndAuthTimeout(t *testing.T) {
	m := NewManager("token", nil)
	m.SetTimeouts(time.Second, 20*time.Millisecond)
	req := httptest.NewRequest("GET", "http://127.0.0.1:48765/browser/ws", nil)
	old := &fakeSocket{}
	auth(t, m, old, req, "same", "token")
	newer := &fakeSocket{}
	auth(t, m, newer, req, "same", "token")
	if !old.isClosed() {
		t.Fatal("old socket was not closed on reconnect")
	}
	m.HandleClose(old)
	if len(m.ListClients()) != 1 || m.ListClients()[0].ClientID != "same" {
		t.Fatal("old close removed replacement client")
	}
	unauth := &fakeSocket{}
	m.Attach(unauth, req)
	time.Sleep(40 * time.Millisecond)
	if !unauth.isClosed() {
		t.Fatal("unauthenticated socket did not time out")
	}
	m.HandleClose(unauth)
}
func TestOAuthAccessTokenUsesSameHashScopeExpiryAndResource(t *testing.T) {
	ctx := context.Background()
	store, err := database.OpenPath(ctx, t.TempDir()+"/oauth.db")
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	token := "oauth-access-token"
	hash := sha256.Sum256([]byte(token))
	_, err = store.DB().ExecContext(ctx, "INSERT INTO oauth_tokens(token_hash,client_id,token_type,scopes,resource,expires_at,created_at) VALUES(?,?,'access',?,?,?,?)", hex.EncodeToString(hash[:]), "client", `["mcp:tools"]`, `http://127.0.0.1:48765/mcp`, time.Now().Unix()+60, time.Now().Unix())
	if err != nil {
		t.Fatal(err)
	}
	m := NewManager("", store.DB())
	s := &fakeSocket{}
	req := httptest.NewRequest("GET", "http://127.0.0.1:48765/browser/ws", nil)
	auth(t, m, s, req, "oauth-client", token)
	if s.closed || len(m.ListClients()) != 1 {
		t.Fatal("valid OAuth extension token was rejected")
	}
}

func TestExtensionOAuthHandshakeUsesLocalDevResource(t *testing.T) {
	ctx := context.Background()
	store, err := database.OpenPath(ctx, t.TempDir()+"/oauth-local-dev.db")
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	// Dev config may retain the remote public URL. A direct loopback
	// extension connection must still validate against its local MCP URL,
	// exactly as the TypeScript public-origin resolver does.
	t.Setenv("MCP_PUBLIC_URL", "https://toolsmith.example")
	t.Setenv("MCP_HTTP_PATH", "/mcp")
	token := "extension-oauth-access-token"
	hash := sha256.Sum256([]byte(token))
	_, err = store.DB().ExecContext(ctx, "INSERT INTO oauth_tokens(token_hash,client_id,token_type,scopes,resource,expires_at,created_at) VALUES(?,?,'access',?,?,?,?)", hex.EncodeToString(hash[:]), "extension-client", `["mcp:tools"]`, "http://127.0.0.1:48766/mcp", time.Now().Unix()+300, time.Now().Unix())
	if err != nil {
		t.Fatal(err)
	}

	manager := NewManager("", store.DB())
	manager.SetTimeouts(time.Second, time.Second)
	socket := &fakeSocket{}
	request := httptest.NewRequest("GET", "http://127.0.0.1:48766/browser/ws", nil)
	request.RemoteAddr = "127.0.0.1:53124"
	auth(t, manager, socket, request, "browser_extension_test", token)

	messages := socket.messages()
	if socket.isClosed() || len(messages) != 1 || messages[0]["type"] != "auth_ok" {
		t.Fatalf("extension OAuth handshake failed: closed=%v messages=%v", socket.isClosed(), messages)
	}
	clients := manager.ListClients()
	if len(clients) != 1 || clients[0].ClientID != "browser_extension_test" {
		t.Fatalf("extension was not registered after auth: %+v", clients)
	}
	manager.HandleClose(socket)
}

func TestExtensionOAuthHandshakeRejectsInvalidScopeResourceAndExpiry(t *testing.T) {
	ctx := context.Background()
	store, err := database.OpenPath(ctx, t.TempDir()+"/oauth-reject.db")
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	t.Setenv("MCP_PUBLIC_URL", "https://toolsmith.example")
	t.Setenv("MCP_HTTP_PATH", "/mcp")

	insert := func(token, scopes, resource string, expiry int64) {
		t.Helper()
		hash := sha256.Sum256([]byte(token))
		_, insertErr := store.DB().ExecContext(ctx, "INSERT INTO oauth_tokens(token_hash,client_id,token_type,scopes,resource,expires_at,created_at) VALUES(?,?,'access',?,?,?,?)", hex.EncodeToString(hash[:]), "extension-client", scopes, resource, expiry, time.Now().Unix())
		if insertErr != nil {
			t.Fatal(insertErr)
		}
	}
	now := time.Now().Unix()
	insert("wrong-scope-extension", `["profile"]`, "http://127.0.0.1:48766/mcp", now+300)
	insert("wrong-resource-extension", `["mcp:tools"]`, "http://127.0.0.1:48767/mcp", now+300)
	insert("expired-extension", `["mcp:tools"]`, "http://127.0.0.1:48766/mcp", now-1)

	for _, token := range []string{"wrong-scope-extension", "wrong-resource-extension", "expired-extension"} {
		t.Run(token, func(t *testing.T) {
			manager := NewManager("", store.DB())
			manager.SetTimeouts(time.Second, time.Second)
			socket := &fakeSocket{}
			request := httptest.NewRequest("GET", "http://127.0.0.1:48766/browser/ws", nil)
			request.RemoteAddr = "127.0.0.1:53124"
			auth(t, manager, socket, request, "browser_extension_test", token)
			messages := socket.messages()
			if !socket.isClosed() || len(messages) != 1 || messages[0]["type"] != "auth_error" {
				t.Fatalf("invalid OAuth credential was not rejected: closed=%v messages=%v", socket.isClosed(), messages)
			}
			if len(manager.ListClients()) != 0 {
				t.Fatal("invalid OAuth client was registered")
			}
		})
	}
}
