package mcp

import (
	"context"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDesktopToolsWithFakeHyprlandHostCommands(t *testing.T) {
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
	write("hyprctl", "#!/bin/sh\nif [ \"$2\" = clients ]; then printf '%s' '[{\"class\":\"kitty\"}]'; else printf '%s' '{\"class\":\"kitty\",\"focused\":true}'; fi\n")
	write("grim", "#!/bin/sh\nprintf 'PNG-fixture' > \"$1\"\n")
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("XDG_SESSION_TYPE", "wayland")
	t.Setenv("WAYLAND_DISPLAY", "wayland-test")
	t.Setenv("XDG_RUNTIME_DIR", dir)
	t.Setenv("HYPRLAND_INSTANCE_SIGNATURE", "test-instance")
	t.Setenv("SWAYSOCK", "")
	t.Setenv("DISPLAY", "")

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
	if err != nil || windows.(map[string]any)["compositor"] != "hyprland" || len(windows.(map[string]any)["windows"].([]map[string]any)) != 1 {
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

func TestFindHyprlandInstanceFromRuntimeSocket(t *testing.T) {
	runtimeDir := t.TempDir()
	instance := "hypr-test-instance"
	socketDir := filepath.Join(runtimeDir, "hypr", instance)
	if err := os.MkdirAll(socketDir, 0o700); err != nil {
		t.Fatal(err)
	}
	socket := filepath.Join(socketDir, ".socket.sock")
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	got := findHyprlandInstance(map[string]string{"XDG_RUNTIME_DIR": runtimeDir})
	if got != instance {
		t.Fatalf("signature=%q want %q", got, instance)
	}
}

func TestParseWMCTRLWindows(t *testing.T) {
	got := parseWMCTRLWindows("0x04a00007  0  1234  10  20  800  600  host  kitty.Kitty  Terminal title\n")
	if len(got) != 1 || got[0]["title"] != "Terminal title" || got[0]["class"] != "kitty.Kitty" {
		t.Fatalf("parsed windows=%#v", got)
	}
}

func TestFindFocusedSwayNode(t *testing.T) {
	tree := map[string]any{"nodes": []any{map[string]any{"id": float64(1), "type": "con", "nodes": []any{map[string]any{"id": float64(2), "type": "con", "focused": true}}}}}
	got := findFocusedSwayNode(tree)
	if got == nil || got["id"] != float64(2) {
		t.Fatalf("focused node=%#v", got)
	}
	windows := collectSwayWindows(tree)
	if len(windows) != 2 || windows[1]["id"] != float64(2) {
		t.Fatalf("Sway windows=%#v", windows)
	}
}

func TestCaptureX11ScreenshotUsesScrot(t *testing.T) {
	bin := t.TempDir()
	output := filepath.Join(t.TempDir(), "screen.png")
	if err := os.WriteFile(filepath.Join(bin, "scrot"), []byte("#!/bin/sh\nprintf PNG-x11 > \"$1\"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
	if err := captureX11Screenshot(context.Background(), desktopSession{kind: "x11"}, output); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(output)
	if err != nil || string(data) != "PNG-x11" {
		t.Fatalf("screenshot data=%q err=%v", data, err)
	}
}

func TestWindowToolsReportUnsupportedGNOME(t *testing.T) {
	t.Setenv("XDG_SESSION_TYPE", "wayland")
	t.Setenv("WAYLAND_DISPLAY", "wayland-test")
	t.Setenv("XDG_CURRENT_DESKTOP", "GNOME")
	t.Setenv("HYPRLAND_INSTANCE_SIGNATURE", "")
	t.Setenv("XDG_RUNTIME_DIR", t.TempDir())
	t.Setenv("SWAYSOCK", "")
	_, err := windowListTool(context.Background())
	if err == nil || !strings.Contains(err.Error(), "GNOME window listing is not supported") {
		t.Fatalf("expected explicit GNOME limitation, got %v", err)
	}
}
