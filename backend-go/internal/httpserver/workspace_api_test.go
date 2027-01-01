package httpserver

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/arosyihuddin/toolsmith-mcp/backend-go/internal/database"
)

func TestWorkspaceAPIFileManagerAndEditorContract(t *testing.T) {
	dir := t.TempDir()
	home := filepath.Join(dir, "home")
	if err := os.Mkdir(home, 0700); err != nil {
		t.Fatal(err)
	}
	store, err := database.OpenPath(context.Background(), filepath.Join(dir, "db.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	api := newWorkspaceAPI(store.DB())
	api.home = home
	call := func(method, path, body string, headers map[string]string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer workspace-test")
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		rec := httptest.NewRecorder()
		api.ServeHTTP(rec, req)
		return rec
	}
	// Handler auth is configured-token based; use the same token as this isolated test.
	old := os.Getenv("TOOLSMITH_API_TOKEN")
	_ = os.Setenv("TOOLSMITH_API_TOKEN", "workspace-test")
	defer os.Setenv("TOOLSMITH_API_TOKEN", old)
	if rec := call(http.MethodPost, "/api/workspace/create", `{"path":"notes.txt","type":"file"}`, nil); rec.Code != 201 {
		t.Fatalf("create: %d %s", rec.Code, rec.Body.String())
	}
	if rec := call(http.MethodPut, "/api/workspace/file?path=notes.txt", "hello", map[string]string{"Content-Type": "text/plain"}); rec.Code != 200 {
		t.Fatalf("write: %d %s", rec.Code, rec.Body.String())
	}
	if rec := call(http.MethodGet, "/api/workspace/file?path=notes.txt", "", nil); rec.Code != 200 || !strings.Contains(rec.Body.String(), "hello") {
		t.Fatalf("read: %d %s", rec.Code, rec.Body.String())
	}
	if rec := call(http.MethodGet, "/api/workspace/preview?path=notes.txt", "", nil); rec.Code != 200 || rec.Body.String() != "hello" {
		t.Fatalf("preview: %d %s", rec.Code, rec.Body.String())
	}
	if rec := call(http.MethodGet, "/api/workspace?path=.", "", nil); rec.Code != 200 || !strings.Contains(rec.Body.String(), "notes.txt") {
		t.Fatalf("list: %d %s", rec.Code, rec.Body.String())
	}
	if rec := call(http.MethodPost, "/api/workspace/pins", `{"path":"notes.txt","name":"notes.txt"}`, nil); rec.Code != 200 {
		t.Fatalf("pin before rename: %d %s", rec.Code, rec.Body.String())
	}
	if rec := call(http.MethodPost, "/api/workspace/rename", `{"path":"notes.txt","newName":"renamed.txt"}`, nil); rec.Code != 200 {
		t.Fatalf("rename: %d %s", rec.Code, rec.Body.String())
	}
	if rec := call(http.MethodGet, "/api/workspace/state", "", nil); rec.Code != 200 || !strings.Contains(rec.Body.String(), "renamed.txt") {
		t.Fatalf("rewritten pin: %d %s", rec.Code, rec.Body.String())
	}
	if rec := call(http.MethodPost, "/api/workspace/duplicate", `{"path":"renamed.txt"}`, nil); rec.Code != 201 {
		t.Fatalf("duplicate: %d %s", rec.Code, rec.Body.String())
	}
	if rec := call(http.MethodGet, "/api/workspace/stat?path=renamed.txt", "", nil); rec.Code != 200 {
		t.Fatalf("stat: %d %s", rec.Code, rec.Body.String())
	}
	if rec := call(http.MethodGet, "/api/workspace/download?path=renamed.txt", "", nil); rec.Code != 200 || rec.Body.String() != "hello" {
		t.Fatalf("download: %d %q", rec.Code, rec.Body.String())
	}
	if rec := call(http.MethodDelete, "/api/workspace?path=renamed.txt", "", nil); rec.Code != 200 {
		t.Fatalf("delete: %d %s", rec.Code, rec.Body.String())
	}
	if rec := call(http.MethodGet, "/api/workspace?path=../", "", nil); rec.Code != 400 {
		t.Fatalf("traversal: %d %s", rec.Code, rec.Body.String())
	}
	outside := filepath.Join(dir, "outside")
	if err := os.Mkdir(outside, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(home, "link")); err != nil {
		t.Fatal(err)
	}
	if rec := call(http.MethodGet, "/api/workspace?path=link", "", nil); rec.Code != 400 {
		t.Fatalf("symlink path: %d %s", rec.Code, rec.Body.String())
	}
}

func TestWorkspaceAPIStateAndProfileContract(t *testing.T) {
	dir := t.TempDir()
	store, err := database.OpenPath(context.Background(), filepath.Join(dir, "db.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	old := os.Getenv("TOOLSMITH_API_TOKEN")
	_ = os.Setenv("TOOLSMITH_API_TOKEN", "workspace-test")
	defer os.Setenv("TOOLSMITH_API_TOKEN", old)
	api := newWorkspaceAPI(store.DB())
	call := func(method, path, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer workspace-test")
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		api.ServeHTTP(rec, req)
		return rec
	}
	if rec := call(http.MethodGet, "/api/profile", ""); rec.Code != 200 || !strings.Contains(rec.Body.String(), "displayName") {
		t.Fatalf("profile get: %d %s", rec.Code, rec.Body.String())
	}
	if rec := call(http.MethodPut, "/api/profile", `{"displayName":"Rosik","avatarColor":"info"}`); rec.Code != 200 || !strings.Contains(rec.Body.String(), "Rosik") {
		t.Fatalf("profile update: %d %s", rec.Code, rec.Body.String())
	}
	if rec := call(http.MethodPost, "/api/workspace/pins", `{"path":"~/repo","name":"repo"}`); rec.Code != 200 {
		t.Fatalf("pin: %d %s", rec.Code, rec.Body.String())
	}
	if rec := call(http.MethodPost, "/api/workspace/favorites", `{"path":"~/repo","name":"repo","type":"directory"}`); rec.Code != 200 {
		t.Fatalf("favorite: %d %s", rec.Code, rec.Body.String())
	}
	if rec := call(http.MethodPost, "/api/workspace/recents", `{"path":"~/repo","name":"repo"}`); rec.Code != 200 {
		t.Fatalf("recent: %d %s", rec.Code, rec.Body.String())
	}
	if rec := call(http.MethodPut, "/api/workspace/prefs", `{"key":"view","value":"grid"}`); rec.Code != 200 {
		t.Fatalf("pref: %d %s", rec.Code, rec.Body.String())
	}
	if rec := call(http.MethodPut, "/api/workspace/editor-session", `{"root":"~/repo","tabs":["a.go"],"activePath":"a.go"}`); rec.Code != 200 {
		t.Fatalf("editor session: %d %s", rec.Code, rec.Body.String())
	}
	if rec := call(http.MethodGet, "/api/workspace/state", ""); rec.Code != 200 || !strings.Contains(rec.Body.String(), "pins") || !strings.Contains(rec.Body.String(), "favorites") {
		t.Fatalf("state: %d %s", rec.Code, rec.Body.String())
	}
	if rec := call(http.MethodGet, "/api/workspace/editor-session?root=~/repo", ""); rec.Code != 200 || !strings.Contains(rec.Body.String(), "a.go") {
		t.Fatalf("editor session get: %d %s", rec.Code, rec.Body.String())
	}
}
