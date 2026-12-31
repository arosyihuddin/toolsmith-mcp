package mcp

import (
	"bytes"
	"encoding/json"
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
	if len(listBody.Result.Tools) != 4 {
		t.Fatalf("expected 4 tools, got %d", len(listBody.Result.Tools))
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
