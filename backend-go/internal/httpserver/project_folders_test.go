package httpserver

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/arosyihuddin/toolsmith-mcp/backend-go/internal/database"
	"github.com/arosyihuddin/toolsmith-mcp/backend-go/internal/events"
)

// folderFixture returns an authenticated caller, the allowed home root and a
// directory outside every allowed root.
func folderFixture(t *testing.T) (func(method, target, body, token string) (*httptest.ResponseRecorder, map[string]any), string, string) {
	t.Helper()
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	home, outside := filepath.Join(base, "home"), filepath.Join(base, "outside")
	for _, dir := range []string{home, outside} {
		if err := os.Mkdir(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("TOOLSMITH_DEFAULT_CWD", "")
	t.Setenv("TOOLSMITH_PROJECT_ROOTS", "")
	t.Setenv("TOOLSMITH_API_TOKEN", "folder-test-token")
	store, err := database.OpenPath(context.Background(), filepath.Join(base, "db.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	handler := NewHandlerWithStore(t.TempDir(), store, events.New())
	t.Cleanup(func() { handler.Close(); store.Close() })
	call := func(method, target, body, token string) (*httptest.ResponseRecorder, map[string]any) {
		req := httptest.NewRequest(method, target, strings.NewReader(body))
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		out := map[string]any{}
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		return rec, out
	}
	return call, home, outside
}

func createBody(root, name string, create bool) string {
	data, _ := json.Marshal(map[string]any{"root": root, "name": name, "create": create})
	return string(data)
}

func TestFolderBrowse(t *testing.T) {
	call, home, outside := folderFixture(t)
	for _, name := range []string{"beta", "Alpha", ".hidden"} {
		if err := os.Mkdir(filepath.Join(home, name), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(home, "file.txt"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	linked := os.Symlink(outside, filepath.Join(home, "escape")) == nil

	rec, out := call(http.MethodGet, "/api/folders", "", "folder-test-token")
	if rec.Code != 200 || out["path"] != home || out["parent"] != nil {
		t.Fatalf("browse: %d %s", rec.Code, rec.Body)
	}
	names := []string{}
	for _, entry := range out["entries"].([]any) {
		names = append(names, entry.(map[string]any)["name"].(string))
	}
	if strings.Join(names, ",") != "Alpha,beta" {
		t.Fatalf("entries: %v", names)
	}
	if _, out = call(http.MethodGet, "/api/folders?hidden=1&path=~", "", "folder-test-token"); len(out["entries"].([]any)) != 3 {
		t.Fatalf("hidden entries: %v", out)
	}
	if _, out = call(http.MethodGet, "/api/folders?path=~/beta", "", "folder-test-token"); out["parent"] != home {
		t.Fatalf("parent: %v", out)
	}
	cases := map[string]int{outside: 403, home + "/../outside": 403, "relative": 400, filepath.Join(home, "missing"): 404, filepath.Join(home, "file.txt"): 400}
	if linked {
		cases[filepath.Join(home, "escape")] = 403
	}
	for path, want := range cases {
		query := url.Values{"path": {path}}
		if rec, _ = call(http.MethodGet, "/api/folders?"+query.Encode(), "", "folder-test-token"); rec.Code != want {
			t.Errorf("%s: got %d want %d (%s)", path, rec.Code, want, rec.Body)
		}
	}
	if rec, _ = call(http.MethodGet, "/api/folders", "", "wrong"); rec.Code != 401 {
		t.Fatalf("auth: %d", rec.Code)
	}
	if rec, _ = call(http.MethodPost, "/api/folders", "{}", "folder-test-token"); rec.Code != 405 {
		t.Fatalf("method: %d", rec.Code)
	}
}

func TestProjectCreate(t *testing.T) {
	call, home, outside := folderFixture(t)
	post := func(body string) (*httptest.ResponseRecorder, map[string]any) {
		return call(http.MethodPost, "/api/projects", body, "folder-test-token")
	}

	rec, out := post(createBody(home, "new-project", true))
	target := filepath.Join(home, "new-project")
	if rec.Code != 201 || out["createdFolder"] != true || out["project"].(map[string]any)["root"] != target {
		t.Fatalf("create: %d %s", rec.Code, rec.Body)
	}
	if info, err := os.Stat(target); err != nil || !info.IsDir() {
		t.Fatalf("folder missing: %v", err)
	}
	id := out["project"].(map[string]any)["id"].(string)
	if rec, _ = call(http.MethodGet, "/api/projects/"+id, "", "folder-test-token"); rec.Code != 200 {
		t.Fatalf("detail: %d %s", rec.Code, rec.Body)
	}
	if rec, _ = post(createBody(home, "new-project", true)); rec.Code != 409 {
		t.Fatalf("duplicate: %d %s", rec.Code, rec.Body)
	}
	if _, err := os.Stat(target); err != nil {
		t.Fatal("duplicate request removed the folder")
	}

	if err := os.Mkdir(filepath.Join(home, "existing"), 0o755); err != nil {
		t.Fatal(err)
	}
	if rec, out = post(createBody(home, "existing", true)); rec.Code != 201 || out["createdFolder"] != false {
		t.Fatalf("reuse folder: %d %s", rec.Code, rec.Body)
	}
	if err := os.WriteFile(filepath.Join(home, "plain"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if rec, _ = post(createBody(home, "plain", true)); rec.Code != 409 {
		t.Fatalf("file clash: %d", rec.Code)
	}

	for _, name := range []string{"", ".", "..", "../x", "a/b", `a\b`, "/abs", "a\x00b", strings.Repeat("a", 256)} {
		if rec, _ = post(createBody(home, name, true)); rec.Code != 400 {
			t.Errorf("name %q: got %d", name, rec.Code)
		}
	}
	if rec, _ = post(createBody(outside, "x", true)); rec.Code != 403 {
		t.Fatalf("outside root: %d", rec.Code)
	}
	if rec, _ = post(createBody(home+"/../outside", "x", true)); rec.Code != 403 {
		t.Fatalf("traversal root: %d", rec.Code)
	}
	if rec, _ = post(createBody(outside, "", false)); rec.Code != 403 {
		t.Fatalf("outside existing: %d", rec.Code)
	}
	if rec, _ = post(createBody(filepath.Join(home, "missing"), "x", true)); rec.Code != 404 {
		t.Fatalf("missing parent: %d", rec.Code)
	}
	if os.Symlink(outside, filepath.Join(home, "escape")) == nil {
		if rec, _ = post(createBody(filepath.Join(home, "escape"), "x", true)); rec.Code != 403 {
			t.Fatalf("symlink parent: %d", rec.Code)
		}
		if rec, _ = post(createBody(home, "escape", true)); rec.Code != 409 {
			t.Fatalf("symlink target: %d", rec.Code)
		}
	}
	if entries, err := os.ReadDir(outside); err != nil || len(entries) != 0 {
		t.Fatalf("outside was written: %v %v", entries, err)
	}
	if rec, _ = post("{"); rec.Code != 400 {
		t.Fatalf("bad JSON: %d", rec.Code)
	}
	if rec, _ = call(http.MethodPost, "/api/projects", createBody(home, "noauth", true), ""); rec.Code != 401 {
		t.Fatalf("auth: %d", rec.Code)
	}
	if _, err := os.Stat(filepath.Join(home, "noauth")); err == nil {
		t.Fatal("unauthenticated request created a folder")
	}
}
