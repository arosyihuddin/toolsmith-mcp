package mcp

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	browserclient "github.com/arosyihuddin/toolsmith-mcp/backend-go/internal/browser"
	"github.com/arosyihuddin/toolsmith-mcp/backend-go/internal/database"
)

type browserFakeSocket struct {
	mu       sync.Mutex
	messages [][]byte
	closed   bool
}

func (s *browserFakeSocket) Send(data []byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return errors.New("closed")
	}
	s.messages = append(s.messages, append([]byte(nil), data...))
	return nil
}
func (s *browserFakeSocket) Close(int, string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.closed = true
	return nil
}
func (s *browserFakeSocket) last() map[string]any {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out map[string]any
	if len(s.messages) > 0 {
		_ = json.Unmarshal(s.messages[len(s.messages)-1], &out)
	}
	return out
}
func TestBrowserCatalogAndDispatchPayload(t *testing.T) {
	manager := browserclient.NewManager("token", nil)
	manager.SetTimeouts(time.Second, time.Second)
	socket := &browserFakeSocket{}
	request := httptest.NewRequest("GET", "http://127.0.0.1:48765/browser/ws", nil)
	manager.Attach(socket, request)
	manager.HandleMessage(socket, []byte(`{"type":"auth","token":"token","clientId":"fake","label":"Fake"}`), context.Background())
	registry, err := RegisterCoreTools(ToolConfig{Workspace: t.TempDir(), Browser: manager})
	if err != nil {
		t.Fatal(err)
	}
	names := map[string]bool{}
	for _, tool := range registry.List() {
		names[tool.Name] = true
	}
	for _, name := range []string{"browser_tab_list", "browser_tab_new", "browser_tab_close", "browser_done", "browser_tab_select", "browser_navigate", "browser_snapshot", "browser_inspect_dom", "browser_click", "browser_handle_dialog", "browser_upload_file", "browser_downloads", "browser_hover", "browser_drag", "browser_type", "browser_press_key", "browser_screenshot", "browser_back", "browser_forward", "browser_reload", "browser_scroll", "browser_select_option", "browser_wait_for", "browser_get_text", "browser_list_credentials", "browser_fill_credential", "browser_wait"} {
		if !names[name] {
			t.Errorf("missing browser tool %s", name)
		}
	}
	done := make(chan error, 1)
	go func() {
		value, err := registry.Call(context.Background(), "browser_navigate", map[string]any{"url": "https://example.com/path", "tabId": float64(12), "client": "Fake"})
		if err == nil && value.(map[string]any)["ok"] != true {
			err = errors.New("unexpected browser result")
		}
		done <- err
	}()
	var command map[string]any
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		command = socket.last()
		if command["method"] == "navigate" {
			break
		}
		time.Sleep(time.Millisecond)
	}
	if command["method"] != "navigate" {
		t.Fatalf("command=%v", command)
	}
	params := command["params"].(map[string]any)
	if params["url"] != "https://example.com/path" || params["tabId"] != float64(12) {
		t.Fatalf("params=%v", params)
	}
	reply, _ := json.Marshal(map[string]any{"type": "result", "id": command["id"], "ok": true, "result": map[string]any{"ok": true}})
	manager.HandleMessage(socket, reply, context.Background())
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if _, err = registry.Call(context.Background(), "browser_navigate", map[string]any{"url": "file:///etc/passwd"}); err == nil {
		t.Fatal("non-web URL was accepted")
	}
}
func TestBrowserTypeUsesFiveMinuteExtensionTimeout(t *testing.T) {
	if browserTypeCommandTimeout != 5*time.Minute {
		t.Fatalf("browser_type timeout=%s, want %s", browserTypeCommandTimeout, 5*time.Minute)
	}
	manager := browserclient.NewManager("token", nil)
	// A deliberately short manager default proves browser_type overrides the
	// generic extension-command timeout rather than inheriting it.
	manager.SetTimeouts(25*time.Millisecond, time.Second)
	socket := &browserFakeSocket{}
	manager.Attach(socket, httptest.NewRequest("GET", "http://127.0.0.1/browser/ws", nil))
	manager.HandleMessage(socket, []byte(`{"type":"auth","token":"token","clientId":"type-client","label":"Type Browser"}`), context.Background())
	registry, err := RegisterCoreTools(ToolConfig{Workspace: t.TempDir(), Browser: manager})
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		_, callErr := registry.Call(context.Background(), "browser_type", map[string]any{"ref": "e1", "text": "prompt panjang", "client": "Type Browser"})
		done <- callErr
	}()
	deadline := time.Now().Add(time.Second)
	var command map[string]any
	for time.Now().Before(deadline) {
		command = socket.last()
		if command["method"] == "type" {
			break
		}
		time.Sleep(time.Millisecond)
	}
	if command["method"] != "type" {
		t.Fatalf("browser_type command=%v", command)
	}
	time.Sleep(50 * time.Millisecond) // past the manager's 25ms default
	select {
	case err := <-done:
		t.Fatalf("browser_type did not use its extended timeout: %v", err)
	default:
	}
	reply, _ := json.Marshal(map[string]any{"type": "result", "id": command["id"], "ok": true, "result": map[string]any{"ok": true}})
	manager.HandleMessage(socket, reply, context.Background())
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestBrowserTabNewDispatchesExtensionTabsNew(t *testing.T) {
	manager := browserclient.NewManager("token", nil)
	manager.SetTimeouts(time.Second, time.Second)
	socket := &browserFakeSocket{}
	manager.Attach(socket, httptest.NewRequest("GET", "http://127.0.0.1/browser/ws", nil))
	manager.HandleMessage(socket, []byte(`{"type":"auth","token":"token","clientId":"new-tab-client"}`), context.Background())
	registry, err := RegisterCoreTools(ToolConfig{Workspace: t.TempDir(), Browser: manager})
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		_, callErr := registry.Call(context.Background(), "browser_tab_new", map[string]any{"url": "https://example.com"})
		done <- callErr
	}()
	deadline := time.Now().Add(time.Second)
	var command map[string]any
	for time.Now().Before(deadline) {
		command = socket.last()
		if command["method"] == "tabs.new" {
			break
		}
		time.Sleep(time.Millisecond)
	}
	if command["method"] != "tabs.new" {
		t.Fatalf("expected tabs.new extension command, got %#v", command)
	}
	params, _ := command["params"].(map[string]any)
	if params["url"] != "https://example.com" {
		t.Fatalf("tabs.new params=%v", params)
	}
	reply, _ := json.Marshal(map[string]any{"type": "result", "id": command["id"], "ok": true, "result": map[string]any{"id": 123}})
	manager.HandleMessage(socket, reply, context.Background())
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestBrowserUploadFileBlocksSecretsAndOutsideWorkspace(t *testing.T) {
	workspace := t.TempDir()
	if err := os.WriteFile(filepath.Join(workspace, "ok.txt"), []byte("safe"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := browserUploadFiles(ToolConfig{Workspace: workspace}, []any{"ok.txt"}); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(workspace, ".env"), []byte("secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := browserUploadFiles(ToolConfig{Workspace: workspace}, []any{".env"}); err == nil {
		t.Fatal(".env upload should be blocked")
	}
	if _, err := browserUploadFiles(ToolConfig{Workspace: workspace}, []any{"../outside.txt"}); err == nil {
		t.Fatal("outside workspace upload should be blocked")
	}
}

func encryptBrowserTestSecret(t *testing.T, key, plain string) string {
	t.Helper()
	block, err := aes.NewCipher([]byte(key)[:32])
	if err != nil {
		t.Fatal(err)
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		t.Fatal(err)
	}
	iv := make([]byte, gcm.NonceSize())
	if _, err = rand.Read(iv); err != nil {
		t.Fatal(err)
	}
	sealed := gcm.Seal(nil, iv, []byte(plain), nil)
	tag := sealed[len(sealed)-gcm.Overhead():]
	data := sealed[:len(sealed)-gcm.Overhead()]
	return base64.StdEncoding.EncodeToString(iv) + "." + base64.StdEncoding.EncodeToString(tag) + "." + base64.StdEncoding.EncodeToString(data)
}
func TestBrowserCredentialsAreMaskedAndOnlySentToExtension(t *testing.T) {
	ctx := context.Background()
	store, err := database.OpenPath(ctx, filepath.Join(t.TempDir(), "credentials.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	key := "0123456789abcdef0123456789abcdef"
	t.Setenv("TOOLSMITH_ENCRYPTION_KEY", key)
	now := time.Now().UTC().Format(time.RFC3339Nano)
	_, err = store.DB().ExecContext(ctx, "INSERT INTO browser_credentials(id,name,label,username_secret,password_secret,domains,hide_username,created_at,updated_at) VALUES(?,?,?,?,?,?,?,?,?)", "id-1", "account", "Example", encryptBrowserTestSecret(t, key, "person@example.com"), encryptBrowserTestSecret(t, key, "password-secret-value"), `["example.com"]`, true, now, now)
	if err != nil {
		t.Fatal(err)
	}
	manager := browserclient.NewManager("token", store.DB())
	manager.SetTimeouts(time.Second, time.Second)
	socket := &browserFakeSocket{}
	manager.Attach(socket, httptest.NewRequest("GET", "http://127.0.0.1:48765/browser/ws", nil))
	manager.HandleMessage(socket, []byte(`{"type":"auth","token":"token","clientId":"credentials","label":"Credential Browser"}`), ctx)
	registry, err := RegisterCoreTools(ToolConfig{Workspace: t.TempDir(), DB: store.DB(), Browser: manager})
	if err != nil {
		t.Fatal(err)
	}
	listed, err := registry.Call(ctx, "browser_list_credentials", map[string]any{})
	if err != nil {
		t.Fatal(err)
	}
	encoded, _ := json.Marshal(listed)
	if strings.Contains(string(encoded), "password-secret-value") || !strings.Contains(string(encoded), "p***@example.com") {
		t.Fatalf("credential listing leaked or failed to mask username: %s", encoded)
	}
	done := make(chan error, 1)
	go func() {
		_, callErr := registry.Call(ctx, "browser_fill_credential", map[string]any{"credential": "account", "ref": "[ref=e2]", "usernameRef": "e1", "submit": true, "tabId": float64(7), "client": "Credential Browser"})
		done <- callErr
	}()
	var command map[string]any
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		command = socket.last()
		if command["method"] == "fill_credential" {
			break
		}
		time.Sleep(time.Millisecond)
	}
	if command["method"] != "fill_credential" {
		t.Fatalf("command=%v", command)
	}
	params := command["params"].(map[string]any)
	secret := params["secret"].(map[string]any)
	if secret["password"] != "password-secret-value" || secret["username"] != "person@example.com" || params["ref"] != "e2" || params["usernameRef"] != "e1" || params["maskUsername"] != true {
		t.Fatalf("credential command params=%v", params)
	}
	reply, _ := json.Marshal(map[string]any{"type": "result", "id": command["id"], "ok": true, "result": map[string]any{"filled": true}})
	manager.HandleMessage(socket, reply, ctx)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}
