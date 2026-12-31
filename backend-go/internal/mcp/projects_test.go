package mcp

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"github.com/arosyihuddin/toolsmith-mcp/backend-go/internal/database"
)

func TestProjectToolsCRUDAndSearchOnTemporaryDatabase(t *testing.T) {
	ctx := context.Background()
	workspace := t.TempDir()
	store, err := database.OpenPath(ctx, filepath.Join(t.TempDir(), "project.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	registry, err := RegisterCoreTools(ToolConfig{Workspace: workspace, DB: store.DB()})
	if err != nil {
		t.Fatal(err)
	}
	call := func(name string, args map[string]any) any {
		t.Helper()
		value, e := registry.Call(ctx, name, args)
		if e != nil {
			t.Fatalf("%s: %v", name, e)
		}
		return value
	}
	call("project_summary", map[string]any{"text": "Toolsmith project summary with Go backend migration"})
	call("project_todo", map[string]any{"action": "add", "title": "Port browser tools"})
	call("project_handoff", map[string]any{"summary": "Finished project tools; next port browser tools", "next": []any{"Port browser tools"}, "files": []any{}, "done": []any{"Project tools"}})
	search := call("project_search", map[string]any{"query": "browser tools"}).(map[string]any)
	if len(search["items"].([]map[string]any)) == 0 {
		t.Fatal("expected FTS result for handoff/todo")
	}
	contextValue := call("project_context", map[string]any{}).(map[string]any)
	if contextValue["project"].(map[string]string)["root"] != workspace {
		t.Fatalf("wrong project context: %#v", contextValue["project"])
	}
	if len(contextValue["openTodos"].([]map[string]string)) != 1 {
		t.Fatalf("expected one open todo: %#v", contextValue["openTodos"])
	}
	list := call("project_list", map[string]any{}).(map[string]any)
	if len(list["projects"].([]map[string]string)) != 1 {
		t.Fatalf("expected one project: %#v", list)
	}
}

func TestProjectTodoRejectsInvalidAction(t *testing.T) {
	store, err := database.OpenPath(context.Background(), filepath.Join(t.TempDir(), "project.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	registry, err := RegisterCoreTools(ToolConfig{Workspace: t.TempDir(), DB: store.DB()})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = registry.Call(context.Background(), "project_todo", map[string]any{"action": "explode"}); err == nil {
		t.Fatal("invalid action should fail")
	}
}

func TestProjectSummaryAndHandoffRedactSecrets(t *testing.T) {
	ctx := context.Background()
	workspace := t.TempDir()
	store, err := database.OpenPath(ctx, filepath.Join(t.TempDir(), "redact.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	registry, err := RegisterCoreTools(ToolConfig{Workspace: workspace, DB: store.DB()})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = registry.Call(ctx, "project_summary", map[string]any{"text": "api_key=secret-value-12345 and Bearer abcdefghijklmnop"}); err != nil {
		t.Fatal(err)
	}
	if _, err = registry.Call(ctx, "project_handoff", map[string]any{"summary": "Token note: api_token=secret-token-9999", "done": []any{"password=super-secret-123"}}); err != nil {
		t.Fatal(err)
	}
	value, err := registry.Call(ctx, "project_context", map[string]any{})
	if err != nil {
		t.Fatal(err)
	}
	encoded, _ := json.Marshal(value)
	text := string(encoded)
	for _, secret := range []string{"secret-value-12345", "abcdefghijklmnop", "secret-token-9999", "super-secret-123"} {
		if strings.Contains(text, secret) {
			t.Fatalf("secret %q was not redacted: %s", secret, text)
		}
	}
}
