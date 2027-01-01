package mcp

import (
	"context"
	"github.com/arosyihuddin/toolsmith-mcp/backend-go/internal/events"
	"github.com/arosyihuddin/toolsmith-mcp/backend-go/internal/managedprocess"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestRegistryValidatesToolFieldSchema(t *testing.T) {
	registry, err := RegisterCoreTools(ToolConfig{Workspace: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := registry.Call(context.Background(), "read", map[string]any{"path": "file.txt", "start_line": "one"}); err == nil {
		t.Fatal("expected schema type validation error")
	}
	if _, err := registry.Call(context.Background(), "fs_find", map[string]any{"type": "symlink"}); err == nil {
		t.Fatal("expected enum validation error")
	}
	if _, err := registry.Call(context.Background(), "read", map[string]any{"path": "file.txt", "unexpected": true}); err == nil {
		t.Fatal("expected additional property validation error")
	}
}

func TestReadToolLineRangeAndFormat(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "hello.txt")
	if err := os.WriteFile(file, []byte("one\ntwo\nthree"), 0o600); err != nil {
		t.Fatal(err)
	}
	registry, err := RegisterCoreTools(ToolConfig{Workspace: dir})
	if err != nil {
		t.Fatal(err)
	}
	value, err := registry.Call(context.Background(), "read", map[string]any{"path": "hello.txt:2-3"})
	if err != nil {
		t.Fatal(err)
	}
	text := value.(map[string]any)["content"].([]map[string]string)[0]["text"]
	if !strings.HasSuffix(text, "2:two\n3:three") {
		t.Fatalf("unexpected read result: %s", text)
	}
}

func TestWriteToolWritesAtomically(t *testing.T) {
	dir := t.TempDir()
	registry, err := RegisterCoreTools(ToolConfig{Workspace: dir})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := registry.Call(context.Background(), "write", map[string]any{"path": "sub/file.txt", "content": "hello"}); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(dir, "sub/file.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != "hello" {
		t.Fatalf("unexpected file: %q", data)
	}
}

func TestFindSkipsSymlinksAndMatchesRegex(t *testing.T) {
	dir := t.TempDir()
	_ = os.Mkdir(filepath.Join(dir, "nested"), 0o700)
	_ = os.WriteFile(filepath.Join(dir, "nested", "a.go"), []byte("x"), 0o600)
	_ = os.Symlink("/etc/passwd", filepath.Join(dir, "passwd-link"))
	registry, err := RegisterCoreTools(ToolConfig{Workspace: dir})
	if err != nil {
		t.Fatal(err)
	}
	value, err := registry.Call(context.Background(), "fs_find", map[string]any{"pattern": "^nested/.*\\.go$", "type": "file"})
	if err != nil {
		t.Fatal(err)
	}
	results := value.(map[string]any)["results"].([]string)
	if len(results) != 1 || !strings.HasSuffix(results[0], "a.go") {
		t.Fatalf("unexpected results: %#v", results)
	}
}

func TestFindMaxDepthZeroDoesNotDescend(t *testing.T) {
	dir := t.TempDir()
	_ = os.Mkdir(filepath.Join(dir, "nested"), 0o700)
	_ = os.WriteFile(filepath.Join(dir, "nested", "a.go"), []byte("x"), 0o600)
	registry, err := RegisterCoreTools(ToolConfig{Workspace: dir})
	if err != nil {
		t.Fatal(err)
	}
	value, err := registry.Call(context.Background(), "fs_find", map[string]any{"path": ".", "max_depth": float64(0)})
	if err != nil {
		t.Fatal(err)
	}
	results := value.(map[string]any)["results"].([]string)
	if len(results) != 0 {
		t.Fatalf("max_depth 0 should not descend, got %#v", results)
	}
}

func TestWritePreservesModeAndRejectsFinalSymlink(t *testing.T) {
	workspace := t.TempDir()
	regular := filepath.Join(workspace, "regular.txt")
	if err := os.WriteFile(regular, []byte("old"), 0o640); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(regular, 0o640); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(workspace, "outside.txt")
	if err := os.WriteFile(outside, []byte("outside"), 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(workspace, "link.txt")
	if err := os.Symlink(outside, link); err != nil {
		t.Fatal(err)
	}
	registry, err := RegisterCoreTools(ToolConfig{Workspace: workspace})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := registry.Call(context.Background(), "write", map[string]any{"path": "regular.txt", "content": "updated"}); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(regular)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o640 {
		t.Fatalf("mode changed: %o", info.Mode().Perm())
	}
	if _, err := registry.Call(context.Background(), "write", map[string]any{"path": "link.txt", "content": "must-not-replace"}); err == nil {
		t.Fatal("write must reject final symlink")
	}
	data, err := os.ReadFile(outside)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != "outside" {
		t.Fatalf("symlink target was modified: %q", data)
	}
}

func TestReadAndWriteRejectSymlinkTraversal(t *testing.T) {
	dir := t.TempDir()
	outside := t.TempDir()
	_ = os.WriteFile(filepath.Join(outside, "secret.txt"), []byte("secret"), 0o600)
	_ = os.Symlink(outside, filepath.Join(dir, "linked"))
	registry, err := RegisterCoreTools(ToolConfig{Workspace: dir})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := registry.Call(context.Background(), "read", map[string]any{"path": "linked/secret.txt"}); err == nil {
		t.Fatal("read must reject symlink parent")
	}
	if _, err := registry.Call(context.Background(), "write", map[string]any{"path": "linked/new.txt", "content": "bad"}); err == nil {
		t.Fatal("write must reject symlink parent")
	}
	if _, err := os.Stat(filepath.Join(outside, "new.txt")); !os.IsNotExist(err) {
		t.Fatal("write escaped through symlink")
	}
}

func TestFindRejectsSymlinkInRootPath(t *testing.T) {
	workspace := t.TempDir()
	outside := t.TempDir()
	_ = os.WriteFile(filepath.Join(outside, "secret.txt"), []byte("secret"), 0o600)
	_ = os.Symlink(outside, filepath.Join(workspace, "linked"))
	registry, err := RegisterCoreTools(ToolConfig{Workspace: workspace})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := registry.Call(context.Background(), "fs_find", map[string]any{"path": "linked/secret.txt"}); err == nil {
		t.Fatal("fs_find must reject a symlink in the supplied root path")
	}
}

func TestBashExecutesAtRegistryLayer(t *testing.T) {
	registry, err := RegisterCoreTools(ToolConfig{Workspace: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	value, err := registry.Call(context.Background(), "bash", map[string]any{"command": "printf safe"})
	if err != nil {
		t.Fatal(err)
	}
	if value.(map[string]any)["stdout"] != "safe" {
		t.Fatalf("unexpected bash output: %#v", value)
	}
}

func TestCappedBufferLimitsOutput(t *testing.T) {
	buffer := &cappedBuffer{limit: 50000}
	if _, err := buffer.Write(make([]byte, 60000)); err != nil {
		t.Fatal(err)
	}
	if buffer.Len() != 50000 || !buffer.truncated {
		t.Fatalf("output cap failed: len=%d truncated=%v", buffer.Len(), buffer.truncated)
	}
}

func TestBashTimeout(t *testing.T) {
	registry, err := RegisterCoreTools(ToolConfig{Workspace: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	value, err := registry.Call(context.Background(), "bash", map[string]any{"command": "sleep 2", "timeout_ms": float64(100)})
	if err != nil {
		t.Fatal(err)
	}
	if value.(map[string]any)["timed_out"] != true {
		t.Fatalf("expected command timeout: %#v", value)
	}
}

func TestBashRegistersManagedProcessWhileRunning(t *testing.T) {
	c := ToolConfig{Workspace: t.TempDir(), Bus: events.New()}
	done := make(chan error, 1)
	go func() {
		_, err := bashTool(context.Background(), c, map[string]any{"command": "sleep 0.7", "timeout_ms": float64(2000)})
		done <- err
	}()
	deadline := time.Now().Add(time.Second)
	found := false
	for time.Now().Before(deadline) {
		for _, item := range managedprocess.Snapshots() {
			if item["source"] == "bash" && item["status"] == "running" {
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
		t.Fatalf("bash child was not registered in managed process inventory: %#v", managedprocess.Snapshots())
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}
