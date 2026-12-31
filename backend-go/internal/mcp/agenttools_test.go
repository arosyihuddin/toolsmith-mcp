package mcp

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/arosyihuddin/toolsmith-mcp/backend-go/internal/database"
)

func TestAgentToolsSessionGlobAndProjectMemory(t *testing.T) {
	workspace := t.TempDir()
	if err := os.MkdirAll(filepath.Join(workspace, "src", "nested"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(workspace, "src", "nested", "a.go"), []byte("package main"), 0600); err != nil {
		t.Fatal(err)
	}
	store, err := database.OpenPath(context.Background(), filepath.Join(t.TempDir(), "db.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	registry, err := RegisterCoreTools(ToolConfig{Workspace: workspace, DB: store.DB()})
	if err != nil {
		t.Fatal(err)
	}
	matches, err := registry.Call(context.Background(), "glob", map[string]any{"pattern": "src/**/*.go"})
	if err != nil {
		t.Fatal(err)
	}
	if len(matches.(map[string]any)["matches"].([]string)) != 1 {
		t.Fatalf("glob did not match nested file: %#v", matches)
	}
	ctx := context.WithValue(context.Background(), sessionContextKey{}, "session-a")
	if _, err = registry.Call(ctx, "context_notes", map[string]any{"action": "replace", "text": "remember this"}); err != nil {
		t.Fatal(err)
	}
	notes, err := registry.Call(ctx, "context_notes", map[string]any{"action": "read"})
	var noteMap map[string]any
	encodedNotes, _ := json.Marshal(notes)
	_ = json.Unmarshal(encodedNotes, &noteMap)
	if err != nil || noteMap["text"] != "remember this" {
		t.Fatalf("notes=%#v err=%v", notes, err)
	}
	item, err := registry.Call(ctx, "todo", map[string]any{"action": "add", "title": "test task"})
	if err != nil {
		t.Fatal(err)
	}
	if item.(map[string]any)["item"] == nil {
		t.Fatalf("unexpected todo: %#v", item)
	}
	memory, err := registry.Call(context.Background(), "project_memory", map[string]any{"kind": "knowledge", "title": "Go port", "text": "Upstream transport tests pass"})
	if err != nil {
		t.Fatal(err)
	}
	if memory.(map[string]any)["id"] == nil {
		t.Fatalf("unexpected memory: %#v", memory)
	}
	search, err := registry.Call(context.Background(), "project_memory", map[string]any{"query": "Upstream"})
	if err != nil {
		t.Fatal(err)
	}
	if len(search.(map[string]any)["items"].([]map[string]any)) != 1 {
		t.Fatalf("memory search=%#v", search)
	}
	memoryMap := memory.(map[string]any)
	updated, err := registry.Call(context.Background(), "project_memory", map[string]any{"kind": "knowledge", "id": memoryMap["id"], "revision": memoryMap["revision"], "status": "stale"})
	if err != nil {
		t.Fatal(err)
	}
	updatedMap := updated.(map[string]any)
	if updatedMap["status"] != "stale" {
		t.Fatalf("updated memory=%#v", updated)
	}
	deleted, err := registry.Call(context.Background(), "project_memory", map[string]any{"kind": "knowledge", "id": memoryMap["id"], "revision": updatedMap["revision"], "text": nil})
	if err != nil {
		t.Fatal(err)
	}
	if deleted.(map[string]any)["deleted"] != true {
		t.Fatalf("delete result=%#v", deleted)
	}
	var eventCount int
	if err := store.DB().QueryRow(`SELECT count(*) FROM brain_events WHERE project=(SELECT id FROM projects WHERE root=?) AND brain='local'`, workspace).Scan(&eventCount); err != nil || eventCount != 3 {
		t.Fatalf("brain event count=%d err=%v", eventCount, err)
	}
}

func TestGlobPatternMatch(t *testing.T) {
	for _, tc := range []struct {
		pattern, path string
		want          bool
	}{{"src/**/*.go", "src/a.go", true}, {"src/**/*.go", "src/nested/a.go", true}, {"*.go", "src/a.go", false}, {"src/*.go", "src/a.go", true}} {
		if got := globPatternMatch(tc.pattern, tc.path); got != tc.want {
			t.Errorf("globPatternMatch(%q,%q)=%v want %v", tc.pattern, tc.path, got, tc.want)
		}
	}
}

func TestSkillListAndLoad(t *testing.T) {
	workspace := t.TempDir()
	data := t.TempDir()
	t.Setenv("TOOLSMITH_DATA_DIR", data)
	store, err := database.OpenPath(context.Background(), filepath.Join(t.TempDir(), "db.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if _, err := store.DB().Exec(`INSERT INTO skills(name,description,source,has_scripts,enabled_by_default,created_at,updated_at) VALUES('sample','Sample skill','manual',0,1,'now','now')`); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(data, "skills", "sample")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte("---\nname: sample\ndescription: Sample skill\n---\nUse this skill."), 0600); err != nil {
		t.Fatal(err)
	}
	registry, err := RegisterCoreTools(ToolConfig{Workspace: workspace, DB: store.DB()})
	if err != nil {
		t.Fatal(err)
	}
	listed, err := registry.Call(context.Background(), "skill_list", map[string]any{})
	if err != nil {
		t.Fatal(err)
	}
	if len(listed.(map[string]any)["skills"].([]map[string]any)) != 1 {
		t.Fatalf("skills=%#v", listed)
	}
	loaded, err := registry.Call(context.Background(), "skill_load", map[string]any{"name": "sample"})
	if err != nil {
		t.Fatal(err)
	}
	if loaded.(map[string]any)["instructions"] == nil {
		t.Fatalf("loaded=%#v", loaded)
	}
}

func TestProjectMemoryWritesReplicaPendingBrainEvent(t *testing.T) {
	workspace := t.TempDir()
	store, err := database.OpenPath(context.Background(), filepath.Join(t.TempDir(), "replica.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	registry, err := RegisterCoreTools(ToolConfig{Workspace: workspace, DB: store.DB()})
	if err != nil {
		t.Fatal(err)
	}
	project, _, err := ensureProject(context.Background(), store.DB(), workspace, "toolsmith-go")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.DB().Exec(`INSERT INTO brain_links(project,brain,replica,mode,categories,state,cursor) VALUES(?,?,?,?,?,?,0)`, project, "brain-test", "replica-test", "replica", `["knowledge"]`, "connected"); err != nil {
		t.Fatal(err)
	}
	if _, err := registry.Call(context.Background(), "project_memory", map[string]any{"kind": "knowledge", "text": "Shared knowledge", "title": "Shared"}); err != nil {
		t.Fatal(err)
	}
	var pending int
	var brain string
	if err := store.DB().QueryRow(`SELECT pending,brain FROM brain_events WHERE project=?`, project).Scan(&pending, &brain); err != nil {
		t.Fatal(err)
	}
	if pending != 1 || brain != "brain-test" {
		t.Fatalf("pending=%d brain=%q", pending, brain)
	}
}

func TestEvalOutputAndTimeout(t *testing.T) {
	workspace := t.TempDir()
	registry, err := RegisterCoreTools(ToolConfig{Workspace: workspace})
	if err != nil {
		t.Fatal(err)
	}
	out, err := registry.Call(context.Background(), "eval", map[string]any{"language": "python", "code": "print('hello')", "timeout_ms": float64(1000)})
	if err != nil {
		t.Fatal(err)
	}
	if out.(map[string]any)["stdout"] != "hello\n" {
		t.Fatalf("eval output=%#v", out)
	}
	_, err = registry.Call(context.Background(), "eval", map[string]any{"language": "python", "code": "import time; time.sleep(2)", "timeout_ms": float64(100)})
	if err == nil || !strings.Contains(err.Error(), "timed out") {
		t.Fatalf("expected timeout, got %v", err)
	}
}

func TestTunnelTargetMustBeLoopback(t *testing.T) {
	if _, err := validateLoopbackURL("https://example.com"); err == nil {
		t.Fatal("public tunnel target was accepted")
	}
	if _, err := validateLoopbackURL("file:///tmp/x"); err == nil {
		t.Fatal("non-HTTP tunnel target was accepted")
	}
	if got, err := validateLoopbackURL("http://127.0.0.1:3000"); err != nil || got != "http://127.0.0.1:3000" {
		t.Fatalf("got=%q err=%v", got, err)
	}
}

func TestAstGrepAndAtomicEdit(t *testing.T) {
	if _, err := exec.LookPath("ast-grep"); err != nil {
		t.Skip("ast-grep CLI is not installed")
	}
	workspace := t.TempDir()
	file := filepath.Join(workspace, "sample.go")
	original := "package demo\nfunc hello() {}\n"
	if err := os.WriteFile(file, []byte(original), 0600); err != nil {
		t.Fatal(err)
	}
	registry, err := RegisterCoreTools(ToolConfig{Workspace: workspace})
	if err != nil {
		t.Fatal(err)
	}
	pattern := "func $NAME() { $$$ }"
	found, err := registry.Call(context.Background(), "ast_grep", map[string]any{"pattern": pattern, "language": "go"})
	if err != nil {
		t.Fatal(err)
	}
	if len(found.(map[string]any)["matches"].([]any)) != 1 {
		t.Fatalf("ast matches=%#v", found)
	}
	preview, err := registry.Call(context.Background(), "ast_edit", map[string]any{"pattern": pattern, "rewrite": "func $NAME() { println(\"updated\") }", "language": "go"})
	if err != nil {
		t.Fatal(err)
	}
	unchanged, _ := os.ReadFile(file)
	if string(unchanged) != original {
		t.Fatal("ast_edit changed source during default dry run")
	}
	if preview.(map[string]any)["dry_run"] != true {
		t.Fatalf("expected dry run: %#v", preview)
	}
	applied, err := registry.Call(context.Background(), "ast_edit", map[string]any{"pattern": pattern, "rewrite": "func $NAME() { println(\"updated\") }", "language": "go", "dry_run": false})
	if err != nil {
		t.Fatal(err)
	}
	updated, _ := os.ReadFile(file)
	if !strings.Contains(string(updated), "println(\"updated\")") {
		t.Fatalf("rewrite not applied: %s (%#v)", updated, applied)
	}
}
