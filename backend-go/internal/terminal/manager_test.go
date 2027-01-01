//go:build !windows

package terminal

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
	"github.com/arosyihuddin/toolsmith-mcp/backend-go/internal/events"
	"github.com/arosyihuddin/toolsmith-mcp/backend-go/internal/managedprocess"
	"github.com/gorilla/websocket"
)

func testManager(t *testing.T) *Manager {
	t.Helper()
	t.Setenv("SHELL", "/bin/sh")
	t.Setenv("TOOLSMITH_SCOPE_COMMANDS", "0")
	t.Setenv("TOOLSMITH_TERMINAL_IDLE_TIMEOUT_MS", "0")
	m := NewManager("test-token")
	t.Cleanup(m.DisposeAll)
	return m
}
func TestTerminalCreateScopeInputResizeAndDispose(t *testing.T) {
	m := testManager(t)
	root := t.TempDir()
	nested := filepath.Join(root, "project")
	if err := os.Mkdir(nested, 0700); err != nil {
		t.Fatal(err)
	}
	info, err := m.Create(nested, "test", "project", root)
	if err != nil {
		t.Fatal(err)
	}
	if info.Scope != "project" || info.WorkspaceRoot != root || info.Status != "running" {
		t.Fatalf("info=%+v", info)
	}
	if !m.resize(info.ID, 100, 40) {
		t.Fatal("valid resize failed")
	}
	if m.resize(info.ID, 2, 2) || m.resize(info.ID, 301, 40) {
		t.Fatal("invalid resize accepted")
	}
	if !m.input(info.ID, "stty -echo; printf 'PTY_MARKER\\n'\n") {
		t.Fatal("terminal input failed")
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		m.mu.RLock()
		output := m.items[info.ID].output
		m.mu.RUnlock()
		if strings.Contains(output, "PTY_MARKER") {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	m.mu.RLock()
	output := m.items[info.ID].output
	m.mu.RUnlock()
	if !strings.Contains(output, "PTY_MARKER") {
		t.Fatalf("PTY output missing: %q", output)
	}
	if !m.Dispose(info.ID) {
		t.Fatal("terminal was not disposed")
	}
}
func TestTerminalProjectBoundary(t *testing.T) {
	m := testManager(t)
	root := t.TempDir()
	outside := t.TempDir()
	if _, err := m.Create(outside, "bad", "project", root); err == nil {
		t.Fatal("project terminal escaped workspace root")
	}
	if _, err := m.Create(root, "bad", "project", ""); err == nil {
		t.Fatal("project terminal without workspace root accepted")
	}
}
func TestTerminalAPIAuthAndWebSocketProtocol(t *testing.T) {
	m := testManager(t)
	info, err := m.Create(t.TempDir(), "socket-test", "general", "")
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/api/terminals", m.ServeAPI)
	mux.HandleFunc("/api/terminal/socket", m.ServeSocket)
	server := httptest.NewServer(mux)
	defer server.Close()
	req, _ := http.NewRequest(http.MethodGet, server.URL+"/api/terminals", nil)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusUnauthorized {
		t.Fatalf("unauthorized status=%d", res.StatusCode)
	}
	req, _ = http.NewRequest(http.MethodGet, server.URL+"/api/terminals", nil)
	req.Header.Set("Authorization", "Bearer test-token")
	res, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	var listed struct {
		Terminals []Info `json:"terminals"`
	}
	if err := json.NewDecoder(res.Body).Decode(&listed); err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if len(listed.Terminals) != 1 || listed.Terminals[0].ID != info.ID {
		t.Fatalf("list=%+v", listed)
	}
	wsURL := "ws" + strings.TrimPrefix(server.URL, "http") + "/api/terminal/socket?id=" + info.ID
	header := http.Header{"Authorization": []string{"Bearer test-token"}}
	conn, _, err := websocket.DefaultDialer.Dial(wsURL, header)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	_ = conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	var snapshot map[string]any
	if err := conn.ReadJSON(&snapshot); err != nil {
		t.Fatal(err)
	}
	if snapshot["type"] != "snapshot" {
		t.Fatalf("snapshot=%v", snapshot)
	}
	if err := conn.WriteJSON(map[string]any{"type": "resize", "cols": 100, "rows": 40}); err != nil {
		t.Fatal(err)
	}
	if err := conn.WriteJSON(map[string]any{"type": "input", "data": "stty -echo; printf 'SOCKET_MARKER\\n'\n"}); err != nil {
		t.Fatal(err)
	}
	found := false
	for i := 0; i < 10; i++ {
		var msg map[string]any
		if err := conn.ReadJSON(&msg); err != nil {
			t.Fatal(err)
		}
		if msg["type"] == "output" && strings.Contains(msg["data"].(string), "SOCKET_MARKER") {
			found = true
			break
		}
	}
	if !found {
		t.Fatal("websocket did not deliver terminal output")
	}
}
func TestTerminalAPICreateDelete(t *testing.T) {
	m := testManager(t)
	call := func(method, path, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer test-token")
		rec := httptest.NewRecorder()
		m.ServeAPI(rec, req)
		return rec
	}
	created := call(http.MethodPost, "/api/terminals", `{"cwd":"/tmp","title":"API","scope":"general"}`)
	if created.Code != 201 {
		t.Fatalf("create status=%d body=%s", created.Code, created.Body.String())
	}
	var body struct {
		Terminal Info `json:"terminal"`
	}
	if err := json.Unmarshal(created.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	deleted := call(http.MethodDelete, "/api/terminals/"+body.Terminal.ID, "")
	if deleted.Code != 200 || !strings.Contains(deleted.Body.String(), `"disposed":true`) {
		t.Fatalf("delete=%d %s", deleted.Code, deleted.Body.String())
	}
}

func TestSystemdScopedTerminalCommand(t *testing.T) {
	env := []string{"PATH=/usr/bin", "SHELL=/bin/fish", "XDG_RUNTIME_DIR=/run/user/1000"}
	direct := buildScopedCommand("/bin/fish", []string{"-i"}, "Terminal", env, false)
	if direct.command != "/bin/fish" || len(direct.args) != 1 || direct.args[0] != "-i" {
		t.Fatalf("direct=%+v", direct)
	}
	scoped := buildScopedCommand("/bin/fish", []string{"-i"}, "Build shell", env, true)
	if scoped.command != "systemd-run" || scoped.unit == "" || !strings.HasPrefix(scoped.unit, "toolsmith-cmd-") || !strings.Contains(strings.Join(scoped.args, " "), "--scope") || !strings.Contains(strings.Join(scoped.args, " "), "Build shell: -i") {
		t.Fatalf("scoped=%+v", scoped)
	}
	joined := strings.Join(scoped.env, "\n")
	if !strings.Contains(joined, "DBUS_SESSION_BUS_ADDRESS=unix:path=/run/user/1000/bus") {
		t.Fatalf("missing user bus env: %s", joined)
	}
}

func TestTerminalIdleCleanupAfterDisconnect(t *testing.T) {
	t.Setenv("SHELL", "/bin/sh")
	t.Setenv("TOOLSMITH_SCOPE_COMMANDS", "0")
	t.Setenv("TOOLSMITH_TERMINAL_IDLE_TIMEOUT_MS", "50")
	m := NewManager("test-token")
	defer m.DisposeAll()
	info, err := m.Create(t.TempDir(), "idle", "general", "")
	if err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	m.items[info.ID].lastDetached = time.Now().Add(-time.Second)
	m.mu.Unlock()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if _, ok := m.Get(info.ID); !ok {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("idle terminal was not cleaned up")
}

func TestTerminalMetadataPersistsAcrossManagerRestartAndIsOwnerScoped(t *testing.T) {
	t.Setenv("SHELL", "/bin/sh")
	t.Setenv("TOOLSMITH_SCOPE_COMMANDS", "0")
	t.Setenv("TOOLSMITH_TERMINAL_IDLE_TIMEOUT_MS", "0")
	store, err := database.OpenPath(context.Background(), filepath.Join(t.TempDir(), "terminals.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	first := NewManagerWithDB("owner-token", store.DB())
	info, err := first.Create(t.TempDir(), "persistent", "general", "")
	if err != nil {
		t.Fatal(err)
	}
	if !first.input(info.ID, "stty -echo; printf 'PERSIST_MARKER\\n'\n") {
		t.Fatal("terminal input failed")
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if got, ok := first.Get(info.ID); ok {
			_ = got
		}
		first.mu.RLock()
		output := first.items[info.ID].output
		first.mu.RUnlock()
		if strings.Contains(output, "PERSIST_MARKER") {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	first.DisposeAll()
	second := NewManagerWithDB("owner-token", store.DB())
	defer second.DisposeAll()
	got, ok := second.Get(info.ID)
	if !ok || got.Status != "exited" || got.ExitCode == nil {
		t.Fatalf("restored terminal=%+v ok=%v", got, ok)
	}
	second.mu.RLock()
	output := second.items[info.ID].output
	second.mu.RUnlock()
	if !strings.Contains(output, "PERSIST_MARKER") {
		t.Fatalf("persisted output missing: %q", output)
	}
	other := NewManagerWithDB("different-owner", store.DB())
	defer other.DisposeAll()
	if _, ok := other.Get(info.ID); ok {
		t.Fatal("terminal leaked to another owner")
	}
}

func TestTerminalRegistersAndFinishesManagedProcess(t *testing.T) {
	t.Setenv("SHELL", "/bin/sh")
	t.Setenv("TOOLSMITH_SCOPE_COMMANDS", "0")
	t.Setenv("TOOLSMITH_TERMINAL_IDLE_TIMEOUT_MS", "0")
	bus := events.New()
	m := NewManagerWithDB("test-token", nil, bus)
	defer m.DisposeAll()
	info, err := m.Create(t.TempDir(), "managed-terminal-fixture", "general", "")
	if err != nil {
		t.Fatal(err)
	}
	var processID string
	for _, item := range managedprocess.Snapshots() {
		if item["source"] == "terminal" && item["label"] == "managed-terminal-fixture" && item["status"] == "running" {
			processID = item["id"].(string)
		}
	}
	if processID == "" {
		t.Fatalf("terminal missing from managed registry: %#v", managedprocess.Snapshots())
	}
	if !m.Dispose(info.ID) {
		t.Fatal("terminal dispose failed")
	}
	deadline := time.Now().Add(2 * time.Second)
	status := ""
	for time.Now().Before(deadline) {
		for _, item := range managedprocess.Snapshots() {
			if item["id"] == processID {
				status = item["status"].(string)
			}
		}
		if status == "stopped" || status == "exited" {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if status != "stopped" && status != "exited" {
		t.Fatalf("terminal process lifecycle status=%s", status)
	}
}
