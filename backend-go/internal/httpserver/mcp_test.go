package httpserver

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

func TestMCPRouteInitializeToolsListAndRead(t *testing.T) {
	workspace := t.TempDir()
	if err := os.WriteFile(filepath.Join(workspace, "sample.txt"), []byte("phase one"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TOOLSMITH_API_TOKEN", "test-token")
	t.Setenv("TOOLSMITH_DEFAULT_CWD", workspace)
	t.Setenv("TOOLSMITH_GO_ALLOW_WRITE", "")
	t.Setenv("TOOLSMITH_GO_ALLOW_BASH", "")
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
	if len(listed.Result.Tools) != 4 {
		t.Fatalf("expected 4 tools, got %d: %s", len(listed.Result.Tools), list.Body.String())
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
