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
		newTool("window_list", "List currently open desktop windows and their workspace, monitor, application and focus state.", map[string]ToolField{}),
		newTool("window_active", "Get the desktop window that currently has keyboard focus.", map[string]ToolField{}),
		newTool("app_list", "List desktop applications available on the host with optional name/id/executable search and result limit.", map[string]ToolField{"query": {Type: "string"}, "limit": {Type: "integer", Minimum: intPtr(1), Maximum: intPtr(100), Default: 20}}),
		newTool("screenshot", "Capture the current desktop screen as a PNG. Requires an interactive GUI session and grim on Wayland.", map[string]ToolField{"output_path": {Type: "string"}}),
	}
}
func commandOutput(ctx context.Context, name string, args ...string) ([]byte, error) {
	path, err := exec.LookPath(name)
	if err != nil {
		return nil, fmt.Errorf("%s is unavailable", name)
	}
	cmd := exec.CommandContext(ctx, path, args...)
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("%s failed: %w", name, err)
	}
	return out, nil
}
func windowListTool(ctx context.Context) (any, error) {
	out, err := commandOutput(ctx, "hyprctl", "-j", "clients")
	if err != nil {
		return nil, fmt.Errorf("window discovery is unavailable (Hyprland hyprctl required): %w", err)
	}
	var windows []map[string]any
	if err = json.Unmarshal(out, &windows); err != nil {
		return nil, fmt.Errorf("invalid hyprctl clients response: %w", err)
	}
	return map[string]any{"windows": windows}, nil
}
func windowActiveTool(ctx context.Context) (any, error) {
	out, err := commandOutput(ctx, "hyprctl", "-j", "activewindow")
	if err != nil {
		return nil, fmt.Errorf("active window discovery is unavailable: %w", err)
	}
	var window map[string]any
	if err = json.Unmarshal(out, &window); err != nil {
		return nil, err
	}
	return map[string]any{"window": window}, nil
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
	if err = runInput(ctx, "grim", output); err != nil {
		return nil, fmt.Errorf("screenshot capture failed: %w", err)
	}
	data, err := os.ReadFile(output)
	if err != nil {
		return nil, err
	}
	if len(data) > 20<<20 {
		return nil, fmt.Errorf("screenshot exceeds 20 MiB")
	}
	return map[string]any{"content": []map[string]string{{"type": "text", "text": fmt.Sprintf("{\"mime_type\":\"image/png\",\"size_bytes\":%d,\"path\":%q}", len(data), output)}, {"type": "image", "data": base64.StdEncoding.EncodeToString(data), "mimeType": "image/png"}}}, nil
}
