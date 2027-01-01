package controlplane

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/arosyihuddin/toolsmith-mcp/backend-go/internal/database"
)

func TestAPIDiscoversAndRemovesDynamicUpstreamTools(t *testing.T) {
	ctx := context.Background()
	store, err := database.OpenPath(ctx, filepath.Join(t.TempDir(), "api.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	manager := New(store.DB())
	api := NewAPI(manager, "secret", map[string]string{"local": "low"}, map[string]map[string]bool{"local": {}})
	if _, err := store.DB().Exec(`INSERT INTO upstream_servers(id,name,transport,url,headers,read_roots,write_roots,timeout_ms,enabled,status,created_at,updated_at) VALUES('server','Server','streamable-http','http://127.0.0.1:1234','{}','[]','[]',3000,1,'connected','now','now')`); err != nil {
		t.Fatal(err)
	}
	if _, err := store.DB().Exec(`INSERT INTO upstream_tools(server_id,name,exposed_name,description,input_schema,annotations,exposed,updated_at) VALUES('server','read','server__read','Read','{"type":"object","properties":{"path":{"type":"string"}}}','{"readOnlyHint":true}',1,'now')`); err != nil {
		t.Fatal(err)
	}
	request := func() *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, "/api/tools", nil)
		req.Header.Set("Authorization", "Bearer secret")
		rec := httptest.NewRecorder()
		api.ServeHTTP(rec, req)
		return rec
	}
	rec := request()
	if rec.Code != 200 {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	var body struct {
		Tools []ToolPolicy `json:"tools"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	found := false
	for _, tool := range body.Tools {
		if tool.Name == "server__read" {
			found = true
			if tool.Risk != "low" {
				t.Fatalf("risk=%q", tool.Risk)
			}
			if tool.Group != "Server" || tool.Category != "upstream" || tool.Description != "Read" || len(tool.InputFields) != 1 || tool.InputFields[0].Path != "path" {
				t.Fatalf("upstream metadata mismatch: %+v", tool)
			}
		}
	}
	if !found {
		t.Fatalf("dynamic upstream tool missing from policy catalog: %s", rec.Body.String())
	}
	if _, err := store.DB().Exec(`UPDATE upstream_servers SET enabled=0 WHERE id='server'`); err != nil {
		t.Fatal(err)
	}
	rec = request()
	if rec.Code != 200 {
		t.Fatal(rec.Body.String())
	}
	body.Tools = nil
	_ = json.Unmarshal(rec.Body.Bytes(), &body)
	found = false
	for _, tool := range body.Tools {
		if tool.Name == "server__read" {
			found = true
			if tool.Category != "upstream" || tool.Group != "Server" {
				t.Fatalf("disabled cached upstream metadata lost: %+v", tool)
			}
		}
	}
	if !found {
		t.Fatal("cached upstream tool disappeared when server was disabled")
	}
}

func TestToolCatalogCompatibilityFieldsPersistAcrossPatch(t *testing.T) {
	ctx := context.Background()
	store, err := database.OpenPath(ctx, filepath.Join(t.TempDir(), "catalog.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	manager := New(store.DB())
	api := NewAPI(manager, "secret", map[string]string{"browser_snapshot": "low"})
	api.SetCatalogMetadata(map[string]ToolMetadata{
		"browser_snapshot": {
			Group: "Browser", Category: "browser_automation", Description: "Capture an accessibility-style snapshot of the page.",
			InputFields: []InputField{{Path: "tabId", Type: "integer", Required: false, Description: "Browser tab ID."}},
		},
	})
	request := func(method, path, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer secret")
		rec := httptest.NewRecorder()
		api.ServeHTTP(rec, req)
		return rec
	}
	assertTool := func(raw []byte) {
		var response map[string]any
		if err := json.Unmarshal(raw, &response); err != nil {
			t.Fatal(err)
		}
		tool, ok := response["tool"].(map[string]any)
		if !ok {
			items, found := response["tools"].([]any)
			if !found || len(items) != 1 {
				t.Fatalf("missing tool: %s", raw)
			}
			tool, ok = items[0].(map[string]any)
		}
		if !ok {
			t.Fatalf("invalid tool response: %s", raw)
		}
		for key, want := range map[string]string{"group": "Browser", "category": "browser_automation", "description": "Capture an accessibility-style snapshot of the page."} {
			if got := tool[key]; got != want {
				t.Errorf("%s=%v, want %q", key, got, want)
			}
		}
		if fields, ok := tool["inputFields"].([]any); !ok || len(fields) != 1 {
			t.Errorf("inputFields missing or invalid: %#v", tool["inputFields"])
		}
		if _, ok := tool["sectionCustomRule"].(map[string]any); !ok {
			t.Errorf("sectionCustomRule missing: %#v", tool["sectionCustomRule"])
		}
	}
	get := request(http.MethodGet, "/api/tools", "")
	if get.Code != http.StatusOK {
		t.Fatalf("GET status=%d body=%s", get.Code, get.Body.String())
	}
	assertTool(get.Body.Bytes())
	patch := request(http.MethodPatch, "/api/tools/browser_snapshot", `{"exposed":false}`)
	if patch.Code != http.StatusOK {
		t.Fatalf("PATCH status=%d body=%s", patch.Code, patch.Body.String())
	}
	assertTool(patch.Body.Bytes())
}

func TestStaticCatalogContainsCompleteBunMetadata(t *testing.T) {
	valid := map[string]bool{"system_diagnostics": true, "desktop_automation": true, "browser_automation": true, "files_search": true, "code_development": true, "terminal_execution": true, "network_tunnels": true, "agent_workflow": true, "upstream": true}
	if len(bunToolCatalog) != 72 {
		t.Fatalf("static catalog has %d entries, want 72", len(bunToolCatalog))
	}
	for name, metadata := range bunToolCatalog {
		if metadata.Group == "" || metadata.Description == "" {
			t.Errorf("%s missing group/description: %+v", name, metadata)
		}
		if !valid[metadata.Category] {
			t.Errorf("%s has invalid category %q", name, metadata.Category)
		}
	}
}
