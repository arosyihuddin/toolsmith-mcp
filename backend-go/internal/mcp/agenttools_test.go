package mcp

import (
	"context"
	"encoding/json"
	"github.com/arosyihuddin/toolsmith-mcp/backend-go/internal/events"
	"github.com/arosyihuddin/toolsmith-mcp/backend-go/internal/managedprocess"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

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
	memoryMap := memory.(map[string]any)
	if memoryMap["author"] != "toolsmith" {
		t.Fatalf("memory display author=%v", memoryMap["author"])
	}
	var persistedAuthor string
	if err := store.DB().QueryRow("SELECT author FROM brain_memory WHERE id=?", memoryMap["id"]).Scan(&persistedAuthor); err != nil {
		t.Fatal(err)
	}
	if persistedAuthor != internalAgentID {
		t.Fatalf("Brain journal author=%q, want internal identity %q", persistedAuthor, internalAgentID)
	}
	search, err := registry.Call(context.Background(), "project_memory", map[string]any{"query": "Upstream"})
	if err != nil {
		t.Fatal(err)
	}
	if len(search.(map[string]any)["items"].([]map[string]any)) != 1 {
		t.Fatalf("memory search=%#v", search)
	}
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
	bus := events.New()
	changes, cancel := bus.SubscribeBrain()
	defer cancel()
	registry, err := RegisterCoreTools(ToolConfig{Workspace: workspace, DB: store.DB(), Bus: bus})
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
	select {
	case change := <-changes:
		if change.Project != project || change.Brain != "brain-test" || change.Source != "local" {
			t.Fatalf("brain change=%+v", change)
		}
	case <-time.After(time.Second):
		t.Fatal("project memory did not publish Brain change")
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
	bundle := t.TempDir()
	astGrep, err := exec.LookPath("ast-grep")
	if err != nil {
		t.Skip("ast-grep CLI is not installed")
	}
	if err := os.Symlink(astGrep, filepath.Join(bundle, "ast-grep")); err != nil {
		t.Fatal(err)
	}
	registry, err := RegisterCoreTools(ToolConfig{Workspace: workspace, BinaryDir: bundle})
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

func TestResolveToolBinaryPrefersBundledDirectory(t *testing.T) {
	bundle := t.TempDir()
	binary := filepath.Join(bundle, "gh")
	if err := os.WriteFile(binary, []byte("#!/bin/sh\necho bundled\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	got, err := resolveToolBinary(ToolConfig{BinaryDir: bundle}, "gh")
	if err != nil || got != binary {
		t.Fatalf("resolved=%q err=%v", got, err)
	}
}

func TestGitHubAuthStatusExplainsOneTimeLogin(t *testing.T) {
	bundle := t.TempDir()
	fakeGH := filepath.Join(bundle, "gh")
	if err := os.WriteFile(fakeGH, []byte("#!/bin/sh\necho 'You are not logged into any GitHub hosts.' >&2\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	result, err := githubTool(context.Background(), ToolConfig{Workspace: t.TempDir(), BinaryDir: bundle}, map[string]any{"operation": "auth_status"})
	if err != nil {
		t.Fatal(err)
	}
	status := result.(map[string]any)
	if status["authenticated"] != false || status["login_required"] != true || !strings.Contains(status["login_command"].(string), "auth login") {
		t.Fatalf("unexpected auth status: %#v", status)
	}
	if !strings.Contains(status["message"].(string), "once") {
		t.Fatalf("missing one-time login guidance: %#v", status)
	}
}

func TestBundledGitHubCLIAuthStatus(t *testing.T) {
	gh, err := exec.LookPath("gh")
	if err != nil {
		t.Skip("GitHub CLI is not available in the test environment")
	}
	bundle := t.TempDir()
	if err := os.Symlink(gh, filepath.Join(bundle, "gh")); err != nil {
		t.Fatal(err)
	}
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("GH_CONFIG_DIR", filepath.Join(home, ".config", "gh"))
	result, err := githubTool(context.Background(), ToolConfig{Workspace: t.TempDir(), BinaryDir: bundle}, map[string]any{"operation": "auth_status"})
	if err != nil {
		t.Fatal(err)
	}
	status := result.(map[string]any)
	if status["authenticated"] != false || status["login_required"] != true {
		t.Fatalf("expected isolated gh to require login: %#v", status)
	}
}

func TestGitHubOperationExplainsAuthenticationFailure(t *testing.T) {
	bundle := t.TempDir()
	fakeGH := filepath.Join(bundle, "gh")
	if err := os.WriteFile(fakeGH, []byte("#!/bin/sh\necho 'not logged into any GitHub hosts' >&2\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	_, err := githubTool(context.Background(), ToolConfig{Workspace: t.TempDir(), BinaryDir: bundle}, map[string]any{"operation": "repo_view"})
	if err == nil || !strings.Contains(err.Error(), "auth login") {
		t.Fatalf("expected clear login instruction, got %v", err)
	}
}

func TestEvalJavaScriptUsesBunWithFilesystemAndProcess(t *testing.T) {
	bun, err := exec.LookPath("bun")
	if err != nil {
		t.Skip("Bun is not available in the test environment")
	}
	workspace := t.TempDir()
	registry, err := RegisterCoreTools(ToolConfig{Workspace: workspace})
	if err != nil {
		t.Fatal(err)
	}
	code := `import { writeFileSync, readFileSync } from "node:fs";
import process from "node:process";
writeFileSync("eval-result.txt", "bun-fs-ok");
console.log(JSON.stringify({ file: readFileSync("eval-result.txt", "utf8"), cwd: process.cwd(), pid: process.pid > 0 }));`
	out, err := registry.Call(context.Background(), "eval", map[string]any{"code": code, "timeout_ms": float64(5000)})
	if err != nil {
		t.Fatal(err)
	}
	result := out.(map[string]any)
	if result["exit_code"] != 0 || !strings.Contains(result["stdout"].(string), `"file":"bun-fs-ok"`) || !strings.Contains(result["stdout"].(string), `"pid":true`) {
		t.Fatalf("eval result=%#v (Bun path %s)", result, bun)
	}
	if data, err := os.ReadFile(filepath.Join(workspace, "eval-result.txt")); err != nil || string(data) != "bun-fs-ok" {
		t.Fatalf("filesystem result=%q err=%v", data, err)
	}
}

func TestEvalRegistersManagedProcessWhileRunning(t *testing.T) {
	c := ToolConfig{Workspace: t.TempDir(), Bus: events.New()}
	done := make(chan error, 1)
	go func() {
		_, err := evalTool(context.Background(), c, map[string]any{"language": "python", "code": "import time; time.sleep(0.7)", "timeout_ms": float64(2000)})
		done <- err
	}()
	deadline := time.Now().Add(time.Second)
	found := false
	for time.Now().Before(deadline) {
		for _, item := range managedprocess.Snapshots() {
			if item["source"] == "eval" && item["status"] == "running" && item["label"] == "Code execution" {
				found = true
				break
			}
		}
		if found {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if !found {
		t.Fatalf("eval child was not registered in managed process inventory: %#v", managedprocess.Snapshots())
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestTunnelRegistersInManagedProcessLifecycleAndStops(t *testing.T) {
	bin := t.TempDir()
	script := filepath.Join(bin, "cloudflared")
	body := "#!/bin/sh\ntrap 'exit 0' INT TERM\necho https://fixture.trycloudflare.com\nwhile :; do sleep 1; done\n"
	if err := os.WriteFile(script, []byte(body), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	c := ToolConfig{Workspace: t.TempDir(), Bus: events.New()}
	raw, err := tunnelTool(context.Background(), c, "tunnel_start", map[string]any{"target": "http://127.0.0.1:3000"})
	if err != nil {
		t.Fatal(err)
	}
	id := raw.(map[string]any)["tunnel"].(map[string]any)["id"].(string)
	found := false
	for _, item := range managedprocess.Snapshots() {
		if item["id"] == id && item["source"] == "tunnel" && item["kind"] == "service" && item["status"] == "running" {
			found = true
		}
	}
	if !found {
		t.Fatalf("tunnel missing from managed registry: %#v", managedprocess.Snapshots())
	}
	if _, err = tunnelTool(context.Background(), c, "tunnel_stop", map[string]any{"id": id}); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(3 * time.Second)
	stopped := false
	for time.Now().Before(deadline) {
		for _, item := range managedprocess.Snapshots() {
			if item["id"] == id && item["status"] == "stopped" {
				stopped = true
			}
		}
		if stopped {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if !stopped {
		t.Fatalf("tunnel did not reach stopped lifecycle: %#v", managedprocess.Snapshots())
	}
}
