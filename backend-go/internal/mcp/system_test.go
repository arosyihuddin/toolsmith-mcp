package mcp

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestGrepToolSearchesTemporaryWorkspace(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "match.txt"), []byte("first line\nneedle here\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	registry, err := RegisterCoreTools(ToolConfig{Workspace: dir})
	if err != nil {
		t.Fatal(err)
	}
	value, err := registry.Call(context.Background(), "fs_grep", map[string]any{"pattern": "needle"})
	if err != nil {
		t.Fatal(err)
	}
	matches := value.(map[string]any)["matches"].([]string)
	if len(matches) != 1 || !strings.Contains(matches[0], "needle here") {
		t.Fatalf("matches=%v", matches)
	}
}
func TestSystemToolsReturnStructuredData(t *testing.T) {
	registry, err := RegisterCoreTools(ToolConfig{Workspace: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"system_info", "hardware_info", "capabilities"} {
		value, err := registry.Call(context.Background(), name, map[string]any{})
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if len(value.(map[string]any)) == 0 {
			t.Fatalf("%s returned empty data", name)
		}
		if name == "system_info" {
			disk := value.(map[string]any)["disk"].(map[string]any)
			if disk["total_bytes"].(uint64) == 0 {
				t.Fatalf("invalid root disk information: %#v", disk)
			}
		}
	}
}

func TestFindGrepAndEditAliases(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "target.txt")
	if err := os.WriteFile(file, []byte("alpha beta\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	registry, err := RegisterCoreTools(ToolConfig{Workspace: dir})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = registry.Call(context.Background(), "find", map[string]any{"pattern": "target"}); err != nil {
		t.Fatal(err)
	}
	if _, err = registry.Call(context.Background(), "grep", map[string]any{"pattern": "alpha"}); err != nil {
		t.Fatal(err)
	}
	if _, err = registry.Call(context.Background(), "edit", map[string]any{"path": "target.txt", "old_text": "alpha", "new_text": "gamma"}); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(file)
	if err != nil || string(data) != "gamma beta\n" {
		t.Fatalf("edit result=%q err=%v", data, err)
	}
}
