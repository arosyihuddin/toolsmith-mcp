package mcp

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

func TestDesktopToolsWithFakeHostCommands(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "bin")
	if err := os.MkdirAll(bin, 0o700); err != nil {
		t.Fatal(err)
	}
	write := func(name, body string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(bin, name), []byte(body), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	write("hyprctl", "#!/bin/sh\nif [ \"$2\" = clients ]; then printf '[{\\\"class\\\":\\\"kitty\\\"}]'; else printf '{\\\"class\\\":\\\"kitty\\\",\\\"focused\\\":true}'; fi\n")
	write("grim", "#!/bin/sh\nprintf 'PNG-fixture' > \"$1\"\n")
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	home := filepath.Join(dir, "home")
	apps := filepath.Join(home, ".local/share/applications")
	if err := os.MkdirAll(apps, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	if err := os.WriteFile(filepath.Join(apps, "test.desktop"), []byte("[Desktop Entry]\nName=Test Editor\nExec=test-editor %U\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	registry, err := RegisterCoreTools(ToolConfig{Workspace: dir})
	if err != nil {
		t.Fatal(err)
	}
	windows, err := registry.Call(context.Background(), "window_list", map[string]any{})
	if err != nil || len(windows.(map[string]any)["windows"].([]map[string]any)) != 1 {
		t.Fatalf("window_list=%#v err=%v", windows, err)
	}
	active, err := registry.Call(context.Background(), "window_active", map[string]any{})
	if err != nil || active.(map[string]any)["window"].(map[string]any)["focused"] != true {
		t.Fatalf("window_active=%#v err=%v", active, err)
	}
	appsResult, err := registry.Call(context.Background(), "app_list", map[string]any{"query": "editor"})
	if err != nil {
		t.Fatalf("app_list=%#v err=%v", appsResult, err)
	}
	foundApp := false
	for _, app := range appsResult.(map[string]any)["apps"].([]map[string]string) {
		if app["id"] == "test" {
			foundApp = true
		}
	}
	if !foundApp {
		t.Fatalf("test app missing: %#v", appsResult)
	}
	screen, err := registry.Call(context.Background(), "screenshot", map[string]any{})
	if err != nil {
		t.Fatal(err)
	}
	content := screen.(map[string]any)["content"].([]map[string]string)
	if content[1]["type"] != "image" || content[1]["data"] == "" {
		t.Fatalf("screenshot response=%#v", screen)
	}
}
