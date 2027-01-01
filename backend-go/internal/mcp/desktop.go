package mcp

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
)

func desktopToolDefinitions() []Tool {
	return []Tool{
		newTool("window_list", "List currently open desktop windows and their workspace, monitor, application and focus state using the active desktop compositor.", map[string]ToolField{}),
		newTool("window_active", "Get the desktop window that currently has keyboard focus using the active desktop compositor.", map[string]ToolField{}),
		newTool("app_list", "List desktop applications available on the host with optional name/id/executable search and result limit.", map[string]ToolField{"query": {Type: "string"}, "limit": {Type: "integer", Minimum: intPtr(1), Maximum: intPtr(100), Default: 20}}),
		newTool("screenshot", "Capture the current desktop screen using the active compositor's screenshot backend.", map[string]ToolField{"output_path": {Type: "string"}}),
	}
}

func commandOutput(ctx context.Context, name string, args ...string) ([]byte, error) {
	return commandOutputEnv(ctx, nil, name, args...)
}

func commandOutputEnv(ctx context.Context, env map[string]string, name string, args ...string) ([]byte, error) {
	path, err := exec.LookPath(name)
	if err != nil {
		return nil, fmt.Errorf("%s is unavailable", name)
	}
	cmd := exec.CommandContext(ctx, path, args...)
	if len(env) > 0 {
		cmd.Env = mergeEnvironment(os.Environ(), env)
	}
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("%s failed: %w", name, err)
	}
	return out, nil
}

func mergeEnvironment(base []string, values map[string]string) []string {
	result := make([]string, 0, len(base)+len(values))
	for _, item := range base {
		key, _, _ := strings.Cut(item, "=")
		if _, replaced := values[key]; !replaced {
			result = append(result, item)
		}
	}
	for key, value := range values {
		result = append(result, key+"="+value)
	}
	return result
}

type desktopSession struct {
	kind string
	env  map[string]string
}

func detectDesktopSession() desktopSession {
	env := map[string]string{}
	for _, key := range []string{"DISPLAY", "WAYLAND_DISPLAY", "XDG_RUNTIME_DIR", "DBUS_SESSION_BUS_ADDRESS", "SWAYSOCK", "HYPRLAND_INSTANCE_SIGNATURE"} {
		if value := os.Getenv(key); value != "" {
			env[key] = value
		}
	}
	sessionType := strings.ToLower(os.Getenv("XDG_SESSION_TYPE"))
	if sessionType == "wayland" || env["WAYLAND_DISPLAY"] != "" {
		if signature := findHyprlandInstance(env); signature != "" {
			env["HYPRLAND_INSTANCE_SIGNATURE"] = signature
			return desktopSession{kind: "hyprland", env: env}
		}
		if env["SWAYSOCK"] == "" {
			env["SWAYSOCK"] = findSwaySocket(env["XDG_RUNTIME_DIR"])
		}
		if env["SWAYSOCK"] != "" {
			return desktopSession{kind: "sway", env: env}
		}
		if strings.Contains(strings.ToLower(os.Getenv("XDG_CURRENT_DESKTOP")), "kde") {
			return desktopSession{kind: "kde", env: env}
		}
		if strings.Contains(strings.ToLower(os.Getenv("XDG_CURRENT_DESKTOP")), "gnome") {
			return desktopSession{kind: "gnome", env: env}
		}
		return desktopSession{kind: "wayland-unknown", env: env}
	}
	if env["DISPLAY"] != "" || sessionType == "x11" {
		return desktopSession{kind: "x11", env: env}
	}
	if strings.Contains(strings.ToLower(os.Getenv("XDG_CURRENT_DESKTOP")), "kde") {
		return desktopSession{kind: "kde", env: env}
	}
	if strings.Contains(strings.ToLower(os.Getenv("XDG_CURRENT_DESKTOP")), "gnome") {
		return desktopSession{kind: "gnome", env: env}
	}
	return desktopSession{kind: "unknown", env: env}
}

func findHyprlandInstance(env map[string]string) string {
	if signature := env["HYPRLAND_INSTANCE_SIGNATURE"]; signature != "" {
		return signature
	}
	runtimeDir := env["XDG_RUNTIME_DIR"]
	if runtimeDir == "" {
		runtimeDir = fmt.Sprintf("/run/user/%d", os.Getuid())
	}
	entries, err := os.ReadDir(filepath.Join(runtimeDir, "hypr"))
	if err != nil {
		return ""
	}
	selected := ""
	var newest os.FileInfo
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		socket := filepath.Join(runtimeDir, "hypr", entry.Name(), ".socket.sock")
		info, statErr := os.Stat(socket)
		if statErr != nil || info.Mode()&os.ModeSocket == 0 {
			continue
		}
		if newest == nil || info.ModTime().After(newest.ModTime()) {
			selected, newest = entry.Name(), info
		}
	}
	return selected
}

func findSwaySocket(runtimeDir string) string {
	if runtimeDir == "" {
		runtimeDir = fmt.Sprintf("/run/user/%d", os.Getuid())
	}
	entries, err := os.ReadDir(runtimeDir)
	if err != nil {
		return ""
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), "sway-ipc.") && strings.HasSuffix(entry.Name(), ".sock") {
			return filepath.Join(runtimeDir, entry.Name())
		}
	}
	return ""
}

func windowListTool(ctx context.Context) (any, error) {
	session := detectDesktopSession()
	switch session.kind {
	case "hyprland":
		out, err := commandOutputEnv(ctx, session.env, "hyprctl", "-j", "clients")
		if err != nil {
			return nil, fmt.Errorf("Hyprland window discovery failed: %w", err)
		}
		var windows []map[string]any
		if err = json.Unmarshal(out, &windows); err != nil {
			return nil, fmt.Errorf("invalid hyprctl clients response: %w", err)
		}
		return map[string]any{"compositor": "hyprland", "windows": windows}, nil
	case "sway":
		out, err := commandOutputEnv(ctx, session.env, "swaymsg", "-r", "-t", "get_tree")
		if err != nil {
			return nil, fmt.Errorf("Sway window discovery failed: %w", err)
		}
		var tree map[string]any
		if err = json.Unmarshal(out, &tree); err != nil {
			return nil, fmt.Errorf("invalid swaymsg tree response: %w", err)
		}
		return map[string]any{"compositor": "sway", "windows": collectSwayWindows(tree)}, nil
	case "x11":
		if hasBinary("wmctrl") {
			out, err := commandOutputEnv(ctx, session.env, "wmctrl", "-lGpx")
			if err != nil {
				return nil, fmt.Errorf("X11 window discovery failed: %w", err)
			}
			return map[string]any{"compositor": "x11", "windows": parseWMCTRLWindows(string(out))}, nil
		}
		if hasBinary("xdotool") {
			out, err := commandOutputEnv(ctx, session.env, "xdotool", "search", "--onlyvisible", "--name", ".")
			if err != nil {
				if strings.TrimSpace(string(out)) == "" {
					return map[string]any{"compositor": "x11", "windows": []map[string]any{}}, nil
				}
				return nil, fmt.Errorf("X11 window discovery failed: %w", err)
			}
			windows := []map[string]any{}
			for _, id := range strings.Fields(string(out)) {
				name, _ := commandOutputEnv(ctx, session.env, "xdotool", "getwindowname", id)
				pid, _ := commandOutputEnv(ctx, session.env, "xdotool", "getwindowpid", id)
				windows = append(windows, map[string]any{"id": id, "title": strings.TrimSpace(string(name)), "pid": strings.TrimSpace(string(pid))})
			}
			return map[string]any{"compositor": "x11", "windows": windows}, nil
		}
		return nil, fmt.Errorf("X11 window discovery is unsupported: install wmctrl or xdotool")
	case "kde":
		return kdeWindowList(ctx, session)
	case "gnome":
		return nil, fmt.Errorf("GNOME window listing is not supported: GNOME Shell does not expose a stable supported D-Bus API for enumerating windows")
	default:
		return nil, fmt.Errorf("window listing is unsupported for detected desktop session %q", session.kind)
	}
}

func windowActiveTool(ctx context.Context) (any, error) {
	session := detectDesktopSession()
	switch session.kind {
	case "hyprland":
		out, err := commandOutputEnv(ctx, session.env, "hyprctl", "-j", "activewindow")
		if err != nil {
			return nil, fmt.Errorf("Hyprland active window discovery failed: %w", err)
		}
		var window map[string]any
		if err = json.Unmarshal(out, &window); err != nil {
			return nil, fmt.Errorf("invalid hyprctl activewindow response: %w", err)
		}
		return map[string]any{"compositor": "hyprland", "window": window}, nil
	case "sway":
		out, err := commandOutputEnv(ctx, session.env, "swaymsg", "-r", "-t", "get_tree")
		if err != nil {
			return nil, fmt.Errorf("Sway active window discovery failed: %w", err)
		}
		var tree map[string]any
		if err = json.Unmarshal(out, &tree); err != nil {
			return nil, fmt.Errorf("invalid swaymsg tree response: %w", err)
		}
		if window := findFocusedSwayNode(tree); window != nil {
			return map[string]any{"compositor": "sway", "window": window}, nil
		}
		return nil, fmt.Errorf("Sway did not report a focused window")
	case "x11":
		if hasBinary("xdotool") {
			id, err := commandOutputEnv(ctx, session.env, "xdotool", "getactivewindow")
			if err != nil {
				return nil, fmt.Errorf("X11 active window discovery failed: %w", err)
			}
			windowID := strings.TrimSpace(string(id))
			name, _ := commandOutputEnv(ctx, session.env, "xdotool", "getwindowname", windowID)
			pid, _ := commandOutputEnv(ctx, session.env, "xdotool", "getwindowpid", windowID)
			return map[string]any{"compositor": "x11", "window": map[string]any{"id": windowID, "title": strings.TrimSpace(string(name)), "pid": strings.TrimSpace(string(pid)), "focused": true}}, nil
		}
		if hasBinary("wmctrl") && hasBinary("xprop") {
			id, err := commandOutputEnv(ctx, session.env, "xprop", "-root", "_NET_ACTIVE_WINDOW")
			if err != nil {
				return nil, fmt.Errorf("X11 active window discovery failed: %w", err)
			}
			parts := strings.Fields(string(id))
			if len(parts) < 5 {
				return nil, fmt.Errorf("X11 active window id was not returned by xprop")
			}
			windowID := parts[len(parts)-1]
			list, err := commandOutputEnv(ctx, session.env, "wmctrl", "-lGpx")
			if err != nil {
				return nil, err
			}
			for _, window := range parseWMCTRLWindows(string(list)) {
				if strings.EqualFold(fmt.Sprint(window["id"]), windowID) {
					return map[string]any{"compositor": "x11", "window": window}, nil
				}
			}
			return map[string]any{"compositor": "x11", "window": map[string]any{"id": windowID, "focused": true}}, nil
		}
		return nil, fmt.Errorf("X11 active window discovery is unsupported: install xdotool or wmctrl with xprop")
	case "kde":
		return kdeActiveWindow(ctx, session)
	case "gnome":
		return nil, fmt.Errorf("GNOME active-window lookup is not supported: GNOME Shell does not expose a stable supported D-Bus API for querying the focused window")
	default:
		return nil, fmt.Errorf("active window lookup is unsupported for detected desktop session %q", session.kind)
	}
}

func parseWMCTRLWindows(output string) []map[string]any {
	windows := []map[string]any{}
	for _, line := range strings.Split(strings.TrimSpace(output), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 9 {
			continue
		}
		windows = append(windows, map[string]any{"id": fields[0], "desktop": fields[1], "pid": fields[2], "x": fields[3], "y": fields[4], "width": fields[5], "height": fields[6], "host": fields[7], "class": fields[8], "title": strings.Join(fields[9:], " ")})
	}
	return windows
}

func collectSwayWindows(node map[string]any) []map[string]any {
	windows := []map[string]any{}
	typeName, _ := node["type"].(string)
	if typeName == "con" || typeName == "floating_con" {
		windows = append(windows, node)
	}
	for _, key := range []string{"nodes", "floating_nodes"} {
		children, _ := node[key].([]any)
		for _, child := range children {
			if childMap, ok := child.(map[string]any); ok {
				windows = append(windows, collectSwayWindows(childMap)...)
			}
		}
	}
	return windows
}

func findFocusedSwayNode(node map[string]any) map[string]any {
	if focused, _ := node["focused"].(bool); focused {
		return node
	}
	for _, key := range []string{"nodes", "floating_nodes"} {
		children, _ := node[key].([]any)
		for _, child := range children {
			if childMap, ok := child.(map[string]any); ok {
				if found := findFocusedSwayNode(childMap); found != nil {
					return found
				}
			}
		}
	}
	return nil
}

func kdeWindowList(ctx context.Context, session desktopSession) (any, error) {
	return nil, fmt.Errorf("KDE window listing is not supported: KWin's public D-Bus interface does not provide a stable non-interactive window enumeration method")
}

func kdeActiveWindow(ctx context.Context, session desktopSession) (any, error) {
	if !hasBinary("qdbus6") && !hasBinary("qdbus") {
		return nil, fmt.Errorf("KDE active window lookup is unavailable: qdbus/qdbus6 is not installed")
	}
	bus := "qdbus6"
	if !hasBinary(bus) {
		bus = "qdbus"
	}
	out, err := commandOutputEnv(ctx, session.env, bus, "org.kde.KWin", "/KWin", "org.freedesktop.DBus.Properties.Get", "org.kde.KWin", "activeWindow")
	if err != nil {
		return nil, fmt.Errorf("KDE active window lookup is unavailable through its D-Bus interface: %w", err)
	}
	return map[string]any{"compositor": "kde", "window": strings.TrimSpace(string(out))}, nil
}

func appListTool(ctx context.Context, args map[string]any) (any, error) {
	query, err := stringArg(args, "query", false)
	if err != nil {
		return nil, err
	}
	limit, err := intArg(args, "limit", 20, 1, 100)
	if err != nil {
		return nil, err
	}
	dirs := []string{"/usr/share/applications"}
	if home, e := os.UserHomeDir(); e == nil {
		dirs = append([]string{filepath.Join(home, ".local/share/applications")}, dirs...)
	}
	apps := []map[string]string{}
	seen := map[string]bool{}
	for _, dir := range dirs {
		entries, e := os.ReadDir(dir)
		if e != nil {
			continue
		}
		for _, entry := range entries {
			if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".desktop") {
				continue
			}
			path := filepath.Join(dir, entry.Name())
			data, e := os.ReadFile(path)
			if e != nil {
				continue
			}
			name, execLine := "", ""
			for _, line := range strings.Split(string(data), "\n") {
				if strings.HasPrefix(line, "Name=") && name == "" {
					name = strings.TrimPrefix(line, "Name=")
				}
				if strings.HasPrefix(line, "Exec=") && execLine == "" {
					execLine = strings.TrimPrefix(line, "Exec=")
				}
			}
			id := strings.TrimSuffix(entry.Name(), ".desktop")
			if name == "" || seen[id] {
				continue
			}
			seen[id] = true
			hay := strings.ToLower(name + " " + id + " " + execLine)
			if query != "" && !strings.Contains(hay, strings.ToLower(query)) {
				continue
			}
			apps = append(apps, map[string]string{"name": name, "id": id, "exec": execLine})
		}
	}
	sort.Slice(apps, func(i, j int) bool { return strings.ToLower(apps[i]["name"]) < strings.ToLower(apps[j]["name"]) })
	if len(apps) > limit {
		apps = apps[:limit]
	}
	return map[string]any{"apps": apps}, nil
}

func screenshotTool(ctx context.Context, c ToolConfig, args map[string]any) (any, error) {
	output, err := stringArg(args, "output_path", false)
	if err != nil {
		return nil, err
	}
	if output == "" {
		output = filepath.Join(os.TempDir(), "toolsmith-screenshot-"+newID()+".png")
	} else {
		output, err = resolvePath(output, c.Workspace)
		if err != nil {
			return nil, err
		}
	}
	if err = os.MkdirAll(filepath.Dir(output), 0o700); err != nil {
		return nil, err
	}
	session := detectDesktopSession()
	var captureErr error
	switch session.kind {
	case "hyprland", "sway", "wayland-unknown":
		captureErr = captureWaylandScreenshot(ctx, session, output)
	case "x11":
		captureErr = captureX11Screenshot(ctx, session, output)
	case "kde":
		captureErr = captureKDEScreenshot(ctx, session, output)
	case "gnome":
		captureErr = captureGNOMEScreenshot(ctx, session, output)
	default:
		captureErr = fmt.Errorf("screenshot is unsupported for detected desktop session %q", session.kind)
	}
	if captureErr != nil {
		return nil, fmt.Errorf("screenshot capture failed: %w", captureErr)
	}
	data, err := os.ReadFile(output)
	if err != nil {
		return nil, err
	}
	if len(data) == 0 || len(data) > 20<<20 {
		return nil, fmt.Errorf("screenshot output has invalid size (%d bytes; maximum 20 MiB)", len(data))
	}
	return map[string]any{"content": []map[string]string{{"type": "text", "text": fmt.Sprintf("{\"mime_type\":\"image/png\",\"size_bytes\":%d,\"path\":%q}", len(data), output)}, {"type": "image", "data": base64.StdEncoding.EncodeToString(data), "mimeType": "image/png"}}}, nil
}

func captureWaylandScreenshot(ctx context.Context, session desktopSession, output string) error {
	if hasBinary("grim") {
		_, err := commandOutputEnv(ctx, session.env, "grim", output)
		return err
	}
	if hasBinary("spectacle") {
		_, err := commandOutputEnv(ctx, session.env, "spectacle", "-b", "-n", "-o", output)
		return err
	}
	return fmt.Errorf("Wayland screenshot requires grim or KDE Spectacle")
}

func captureX11Screenshot(ctx context.Context, session desktopSession, output string) error {
	if hasBinary("scrot") {
		_, err := commandOutputEnv(ctx, session.env, "scrot", output)
		return err
	}
	if hasBinary("import") {
		_, err := commandOutputEnv(ctx, session.env, "import", "-window", "root", output)
		return err
	}
	return fmt.Errorf("X11 screenshot requires scrot or ImageMagick import")
}

func captureKDEScreenshot(ctx context.Context, session desktopSession, output string) error {
	if hasBinary("spectacle") {
		_, err := commandOutputEnv(ctx, session.env, "spectacle", "-b", "-n", "-o", output)
		return err
	}
	if session.env["WAYLAND_DISPLAY"] != "" {
		return captureWaylandScreenshot(ctx, session, output)
	}
	return captureX11Screenshot(ctx, session, output)
}

func captureGNOMEScreenshot(ctx context.Context, session desktopSession, output string) error {
	if hasBinary("gnome-screenshot") {
		_, err := commandOutputEnv(ctx, session.env, "gnome-screenshot", "--file="+output)
		return err
	}
	if session.env["WAYLAND_DISPLAY"] != "" {
		return fmt.Errorf("GNOME Wayland screenshot requires gnome-screenshot; grim fallback is intentionally not assumed")
	}
	return captureX11Screenshot(ctx, session, output)
}
