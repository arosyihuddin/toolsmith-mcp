package mcp

import (
	"bytes"
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"strings"
	"time"

	"encoding/json"
	"github.com/arosyihuddin/toolsmith-mcp/backend-go/internal/controlplane"
	"github.com/arosyihuddin/toolsmith-mcp/backend-go/internal/database"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestMCPInitializeListAndCall(t *testing.T) {
	registry, err := RegisterCoreTools(ToolConfig{Workspace: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	server := NewServer(registry, "secret")
	call := func(payload string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/mcp", bytes.NewBufferString(payload))
		req.Header.Set("Authorization", "Bearer secret")
		rec := httptest.NewRecorder()
		server.Handler().ServeHTTP(rec, req)
		return rec
	}
	init := call(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-03-26","clientInfo":{"name":"test","version":"1"}}}`)
	if init.Code != 200 {
		t.Fatalf("initialize status: %d", init.Code)
	}
	var initBody map[string]any
	if err := json.Unmarshal(init.Body.Bytes(), &initBody); err != nil {
		t.Fatal(err)
	}
	if initBody["error"] != nil || initBody["result"] == nil {
		t.Fatalf("bad initialize response: %s", init.Body.String())
	}
	list := call(`{"jsonrpc":"2.0","id":2,"method":"tools/list","params":{}}`)
	var listBody struct {
		Result struct {
			Tools []Tool `json:"tools"`
		} `json:"result"`
	}
	if err := json.Unmarshal(list.Body.Bytes(), &listBody); err != nil {
		t.Fatal(err)
	}
	if len(listBody.Result.Tools) != 45 {
		t.Fatalf("expected 45 tools, got %d", len(listBody.Result.Tools))
	}
	read := call(`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"read","arguments":{"path":"go.mod"}}}`)
	if read.Code != 200 {
		t.Fatalf("read status: %d", read.Code)
	}
	var readBody map[string]any
	if err := json.Unmarshal(read.Body.Bytes(), &readBody); err != nil {
		t.Fatal(err)
	}
	if readBody["error"] != nil {
		t.Fatalf("read rpc error: %s", read.Body.String())
	}
}

func TestMCPRejectsUnauthorizedAndBadMethods(t *testing.T) {
	server := NewServer(NewRegistry(), "secret")
	req := httptest.NewRequest(http.MethodPost, "/mcp", bytes.NewBufferString(`{"jsonrpc":"2.0","id":1,"method":"ping"}`))
	rec := httptest.NewRecorder()
	server.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401, got %d", rec.Code)
	}
	req = httptest.NewRequest(http.MethodGet, "/mcp", nil)
	req.Header.Set("Authorization", "Bearer secret")
	rec = httptest.NewRecorder()
	server.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("expected 405, got %d", rec.Code)
	}
}

func TestWriteRequiresAndCompletesLiveApproval(t *testing.T) {
	ctx := context.Background()
	store, err := database.OpenPath(ctx, filepath.Join(t.TempDir(), "control-plane.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	workspace := t.TempDir()
	registry, err := RegisterCoreTools(ToolConfig{Workspace: workspace})
	if err != nil {
		t.Fatal(err)
	}
	manager := controlplane.New(store.DB())
	server := NewServer(registry, "secret", manager)
	api := controlplane.NewAPI(manager, "secret", map[string]string{"read": "low", "write": "high", "bash": "high", "fs_find": "low"})
	payload := `{"jsonrpc":"2.0","id":31,"method":"tools/call","params":{"name":"write","arguments":{"path":"approved.txt","content":"approval passed"}}}`
	req := httptest.NewRequest(http.MethodPost, "/mcp", bytes.NewBufferString(payload))
	req.Header.Set("Authorization", "Bearer secret")
	result := make(chan *httptest.ResponseRecorder, 1)
	go func() { rec := httptest.NewRecorder(); server.Handler().ServeHTTP(rec, req); result <- rec }()
	var approval controlplane.Approval
	for i := 0; i < 100; i++ {
		items := manager.ListApprovals()
		if len(items) > 0 {
			approval = items[0]
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if approval.ID == "" {
		t.Fatal("write did not enter approval flow")
	}
	if approval.Tool != "write" || approval.Status != "pending" {
		t.Fatalf("unexpected approval: %#v", approval)
	}
	approveReq := httptest.NewRequest(http.MethodPost, "/api/approvals/"+approval.ID+"/approve", nil)
	approveReq.Header.Set("Authorization", "Bearer secret")
	approveRec := httptest.NewRecorder()
	api.ServeHTTP(approveRec, approveReq)
	if approveRec.Code != 200 {
		t.Fatalf("approve endpoint status=%d body=%s", approveRec.Code, approveRec.Body.String())
	}
	select {
	case response := <-result:
		if response.Code != 200 || !strings.Contains(response.Body.String(), "bytes_written") {
			t.Fatalf("MCP response=%d %s", response.Code, response.Body.String())
		}
	case <-time.After(2 * time.Second):
		t.Fatal("approved write did not resume")
	}
	data, err := os.ReadFile(filepath.Join(workspace, "approved.txt"))
	if err != nil || string(data) != "approval passed" {
		t.Fatalf("write result=%q err=%v", data, err)
	}
	logs, err := manager.Logs(ctx, 10)
	if err != nil || len(logs) != 1 {
		t.Fatalf("logs=%v err=%v", logs, err)
	}
	if logs[0]["status"] != "success" || logs[0]["toolName"] != "write" {
		t.Fatalf("unexpected final log: %#v", logs[0])
	}
}

func TestMutatingToolFailsClosedWithoutControlPlane(t *testing.T) {
	registry, err := RegisterCoreTools(ToolConfig{Workspace: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	server := NewServer(registry, "secret")
	req := httptest.NewRequest(http.MethodPost, "/mcp", bytes.NewBufferString(`{"jsonrpc":"2.0","id":44,"method":"tools/call","params":{"name":"write","arguments":{"path":"unsafe.txt","content":"no"}}}`))
	req.Header.Set("Authorization", "Bearer secret")
	rec := httptest.NewRecorder()
	server.Handler().ServeHTTP(rec, req)
	if !strings.Contains(rec.Body.String(), "control-plane is unavailable") {
		t.Fatalf("mutating tool did not fail closed: %s", rec.Body.String())
	}
	if _, err := os.Stat(filepath.Join(t.TempDir(), "unsafe.txt")); err == nil {
		t.Fatal("unexpected file creation")
	}
}

func TestSudoExactRootRuleBypassesApproval(t *testing.T) {
	ctx := context.Background()
	store, err := database.OpenPath(ctx, filepath.Join(t.TempDir(), "sudo-policy.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	workspace := t.TempDir()
	config := `{"rules":[{"command":"echo","args":["allowed"],"enabled":true}]}`
	if _, err := store.DB().Exec(`INSERT INTO workspace_prefs(key,value,updated_at) VALUES('root-command-config',?,'now')`, config); err != nil {
		t.Fatal(err)
	}
	registry, err := RegisterCoreTools(ToolConfig{Workspace: workspace, DB: store.DB()})
	if err != nil {
		t.Fatal(err)
	}
	manager := controlplane.New(store.DB())
	server := NewServer(registry, "secret", manager)
	payload := `{"jsonrpc":"2.0","id":77,"method":"tools/call","params":{"name":"sudo_exec","arguments":{"command":"echo","args":["allowed"]}}}`
	req := httptest.NewRequest(http.MethodPost, "/mcp", bytes.NewBufferString(payload))
	req.Header.Set("Authorization", "Bearer secret")
	rec := httptest.NewRecorder()
	server.Handler().ServeHTTP(rec, req)
	if len(manager.ListApprovals()) != 0 {
		t.Fatalf("exact root rule unexpectedly required approval: %#v", manager.ListApprovals())
	}
	if !strings.Contains(rec.Body.String(), "sudo password has not been configured") {
		t.Fatalf("expected safe missing-password error, got %s", rec.Body.String())
	}
}

func TestMCPInitializeRecordsConnectionHistory(t *testing.T) {
	store, err := database.OpenPath(context.Background(), filepath.Join(t.TempDir(), "connections.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	registry, err := RegisterCoreTools(ToolConfig{Workspace: t.TempDir(), DB: store.DB()})
	if err != nil {
		t.Fatal(err)
	}
	server := NewServerWithOAuthDB(registry, "connection-token", store.DB())
	call := func(payload string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/mcp", bytes.NewBufferString(payload))
		req.Header.Set("Authorization", "Bearer connection-token")
		req.Header.Set("Mcp-Session-Id", "connection-session")
		req.Header.Set("User-Agent", "Console Test/1.0")
		req.Header.Set("Origin", "https://console.example.test")
		rec := httptest.NewRecorder()
		server.Handler().ServeHTTP(rec, req)
		return rec
	}
	if rec := call(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","clientInfo":{"name":"Console Test","version":"2.4.1"}}}`); rec.Code != 200 {
		t.Fatalf("initialize status=%d body=%s", rec.Code, rec.Body.String())
	}
	if rec := call(`{"jsonrpc":"2.0","id":2,"method":"ping","params":{}}`); rec.Code != 200 {
		t.Fatalf("ping status=%d", rec.Code)
	}
	var count int
	var client, version, protocol, agent, origin, transport, auth string
	if err := store.DB().QueryRow(`SELECT count(*),max(client_name),max(client_version),max(protocol_version),max(user_agent),max(origin),max(transport),max(auth) FROM mcp_connections`).Scan(&count, &client, &version, &protocol, &agent, &origin, &transport, &auth); err != nil {
		t.Fatal(err)
	}
	if count != 1 || client != "Console Test" || version != "2.4.1" || protocol != "2025-06-18" || agent != "Console Test/1.0" || origin != "https://console.example.test" || transport != "http" || auth != "api_token" {
		t.Fatalf("connection history count=%d client=%q version=%q protocol=%q ua=%q origin=%q transport=%q auth=%q", count, client, version, protocol, agent, origin, transport, auth)
	}
	closeReq := httptest.NewRequest(http.MethodDelete, "/mcp", nil)
	closeReq.Header.Set("Authorization", "Bearer connection-token")
	closeReq.Header.Set("Mcp-Session-Id", "connection-session")
	closed := httptest.NewRecorder()
	server.Handler().ServeHTTP(closed, closeReq)
	if closed.Code != http.StatusOK {
		t.Fatalf("close status=%d", closed.Code)
	}
	var disconnected sql.NullString
	if err := store.DB().QueryRow(`SELECT disconnected_at FROM mcp_connections`).Scan(&disconnected); err != nil || !disconnected.Valid {
		t.Fatalf("disconnected_at=%v err=%v", disconnected, err)
	}
}

func TestMCPInitializeIssuesSessionIDAndReusesConnection(t *testing.T) {
	store, err := database.OpenPath(context.Background(), filepath.Join(t.TempDir(), "session.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	registry, err := RegisterCoreTools(ToolConfig{Workspace: t.TempDir(), DB: store.DB()})
	if err != nil {
		t.Fatal(err)
	}
	server := NewServerWithOAuthDB(registry, "token", store.DB())
	init := httptest.NewRequest(http.MethodPost, "/mcp", bytes.NewBufferString(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","clientInfo":{"name":"Console","version":"1"}}}`))
	init.Header.Set("Authorization", "Bearer token")
	first := httptest.NewRecorder()
	server.Handler().ServeHTTP(first, init)
	if first.Code != 200 {
		t.Fatalf("initialize=%d %s", first.Code, first.Body.String())
	}
	session := first.Header().Get("Mcp-Session-Id")
	if session == "" {
		t.Fatal("Mcp-Session-Id header missing")
	}
	ping := httptest.NewRequest(http.MethodPost, "/mcp", bytes.NewBufferString(`{"jsonrpc":"2.0","id":2,"method":"ping","params":{}}`))
	ping.Header.Set("Authorization", "Bearer token")
	ping.Header.Set("Mcp-Session-Id", session)
	second := httptest.NewRecorder()
	server.Handler().ServeHTTP(second, ping)
	if second.Code != 200 {
		t.Fatalf("ping=%d", second.Code)
	}
	var count int
	if err = store.DB().QueryRow(`SELECT count(*) FROM mcp_connections`).Scan(&count); err != nil || count != 1 {
		t.Fatalf("connection count=%d err=%v", count, err)
	}
}
