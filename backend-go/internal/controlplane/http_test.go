package controlplane

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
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
	for _, tool := range body.Tools {
		if tool.Name == "server__read" {
			t.Fatal("disabled upstream tool remained in policy catalog")
		}
	}
}
