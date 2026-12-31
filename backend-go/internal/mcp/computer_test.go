package mcp

import (
	"context"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/arosyihuddin/toolsmith-mcp/backend-go/internal/database"
)

func TestComputerToolSchemasAndShortcutEvents(t *testing.T) {
	registry, err := RegisterCoreTools(ToolConfig{Workspace: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"keyboard_type", "keyboard_shortcut", "mouse_move", "mouse_click", "mouse_scroll", "shortcut"} {
		found := false
		for _, tool := range registry.List() {
			if tool.Name == name {
				found = true
			}
		}
		if !found {
			t.Fatalf("tool %s not registered", name)
		}
	}
	events, err := shortcutEvents("super+shift+l")
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"125:1", "42:1", "38:1", "38:0", "42:0", "125:0"}
	if strings.Join(events, ",") != strings.Join(want, ",") {
		t.Fatalf("events=%v want %v", events, want)
	}
	if _, err := shortcutEvents("hyper+q"); err == nil {
		t.Fatal("unknown modifier should fail")
	}
	upper, err := shortcutEvents("ctrl+T")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(upper, ",") != "29:1,42:1,20:1,20:0,42:0,29:0" {
		t.Fatalf("uppercase shortcut events=%v", upper)
	}
	plus, err := shortcutEvents("ctrl++")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(plus, ",") != "29:1,42:1,13:1,13:0,42:0,29:0" {
		t.Fatalf("plus shortcut events=%v", plus)
	}
}

func testYdotoolSocket(t *testing.T, dir string) {
	t.Helper()
	listener, err := net.Listen("unix", filepath.Join(dir, "ydotool.sock"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	t.Setenv("YDOTOOL_SOCKET", filepath.Join(dir, "ydotool.sock"))
}
func TestComputerInputUsesYdotoolAndValidates(t *testing.T) {
	dir := t.TempDir()
	testYdotoolSocket(t, dir)
	logPath := filepath.Join(dir, "calls.log")
	bin := filepath.Join(dir, "ydotool")
	script := "#!/bin/sh\nprintf '%s\\n' \"$*\" >> \"$CALL_LOG\"\n"
	if err := os.WriteFile(bin, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("CALL_LOG", logPath)
	registry, err := RegisterCoreTools(ToolConfig{Workspace: dir})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = registry.Call(context.Background(), "keyboard_shortcut", map[string]any{"shortcut": "super+enter"}); err != nil {
		t.Fatal(err)
	}
	if _, err = registry.Call(context.Background(), "mouse_move", map[string]any{"x": float64(10), "y": float64(20)}); err != nil {
		t.Fatal(err)
	}
	if _, err = registry.Call(context.Background(), "mouse_click", map[string]any{"button": "left", "clicks": float64(2)}); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	text := string(data)
	for _, part := range []string{"key 125:1 28:1 28:0 125:0", "mousemove --absolute -x 10 -y 20", "click --repeat=2 0xC0"} {
		if !strings.Contains(text, part) {
			t.Fatalf("missing invocation %q in %s", part, text)
		}
	}
	if _, err = registry.Call(context.Background(), "mouse_move", map[string]any{"x": float64(-1), "y": float64(0)}); err == nil {
		t.Fatal("negative absolute coordinates must fail")
	}
}

func TestKeyboardTypeRejectsUnicodeWithYdotool(t *testing.T) {
	dir := t.TempDir()
	testYdotoolSocket(t, dir)
	bin := filepath.Join(dir, "ydotool")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\nexit 0\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	if _, err := keyboardTypeTool(context.Background(), map[string]any{"text": "halo 世界"}); err == nil {
		t.Fatal("ydotool unicode should be rejected")
	}
}

func TestSavedShortcutCRUDUsesTemporaryDatabase(t *testing.T) {
	store, err := database.OpenPath(context.Background(), filepath.Join(t.TempDir(), "toolsmith.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	registry, err := RegisterCoreTools(ToolConfig{Workspace: t.TempDir(), DB: store.DB()})
	if err != nil {
		t.Fatal(err)
	}
	added, err := registry.Call(context.Background(), "shortcut", map[string]any{"action": "add", "name": "Workspace next", "keys": "ctrl+alt+l"})
	if err != nil {
		t.Fatal(err)
	}
	if added.(map[string]any)["saved"] != true {
		t.Fatalf("unexpected add result: %#v", added)
	}
	listed, err := registry.Call(context.Background(), "shortcut", map[string]any{"action": "list"})
	if err != nil {
		t.Fatal(err)
	}
	items := listed.(map[string]any)["shortcuts"].([]map[string]string)
	if len(items) != 1 || items[0]["keys"] != "ctrl+alt+l" {
		t.Fatalf("unexpected shortcuts: %#v", items)
	}
	if _, err = registry.Call(context.Background(), "shortcut", map[string]any{"action": "remove", "name": "workspace NEXT"}); err != nil {
		t.Fatal(err)
	}
}

func TestInputFallbackRequiresCompatibleDesktopBackend(t *testing.T) {
	dir := t.TempDir()
	logPath := filepath.Join(dir, "fallback.log")
	for _, name := range []string{"ydotool", "wtype", "xdotool"} {
		script := "#!/bin/sh\nprintf '%s\\n' '" + name + "' >> \"$INPUT_LOG\"\n"
		if err := os.WriteFile(filepath.Join(dir, name), []byte(script), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("INPUT_LOG", logPath)
	t.Setenv("YDOTOOL_SOCKET", filepath.Join(dir, "missing.sock"))
	registry, err := RegisterCoreTools(ToolConfig{Workspace: dir})
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("XDG_SESSION_TYPE", "wayland")
	t.Setenv("WAYLAND_DISPLAY", "wayland-0")
	t.Setenv("DISPLAY", "")
	t.Setenv("XDG_CURRENT_DESKTOP", "Hyprland")
	if _, err = registry.Call(context.Background(), "keyboard_type", map[string]any{"text": "fallback"}); err != nil {
		t.Fatal(err)
	}
	if _, err = registry.Call(context.Background(), "mouse_move", map[string]any{"x": float64(1), "y": float64(2)}); err == nil {
		t.Fatal("Wayland mouse must not fall back to xdotool or wtype")
	}
	t.Setenv("XDG_SESSION_TYPE", "x11")
	t.Setenv("WAYLAND_DISPLAY", "")
	t.Setenv("DISPLAY", ":99")
	if _, err = registry.Call(context.Background(), "mouse_move", map[string]any{"x": float64(1), "y": float64(2)}); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(string(data), "wtype") != 1 || strings.Count(string(data), "xdotool") != 1 {
		t.Fatalf("unexpected fallback commands: %s", data)
	}
}
