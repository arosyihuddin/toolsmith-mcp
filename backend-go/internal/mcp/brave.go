package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
)

type braveContainer struct {
	Name string `json:"name"`
	ID   string `json:"id"`
}

func braveToolDefinitions() []Tool {
	return []Tool{
		newTool("brave_container_list", "List Brave browser containers from account_values.brave.containers.list in discovered user-profile Preferences files. Read-only.", map[string]ToolField{}),
		newTool("brave_container_new_tab", "Open a URL in a new Brave tab inside an existing named Brave container. The Go backend cannot adopt the tab into the Toolsmith browser extension group yet.", map[string]ToolField{"container": {Type: "string", Required: true}, "url": {Type: "string", Required: true}}),
	}
}
func braveConfigHome() string {
	if p := os.Getenv("XDG_CONFIG_HOME"); p != "" {
		return p
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".config")
}
func findBraveBinary() (string, error) {
	for _, name := range []string{"brave-origin", "brave-browser", "brave", "brave-browser-stable"} {
		if p, e := exec.LookPath(name); e == nil {
			return p, nil
		}
	}
	return "", fmt.Errorf("Brave is not installed or unavailable in PATH")
}
func listBraveContainers() ([]braveContainer, error) {
	root := filepath.Join(braveConfigHome(), "BraveSoftware")
	vendors, err := os.ReadDir(root)
	if os.IsNotExist(err) {
		return []braveContainer{}, nil
	}
	if err != nil {
		return nil, err
	}
	found := map[string]braveContainer{}
	for _, vendor := range vendors {
		if !vendor.IsDir() {
			continue
		}
		profiles, e := os.ReadDir(filepath.Join(root, vendor.Name()))
		if e != nil {
			continue
		}
		for _, profile := range profiles {
			if !profile.IsDir() {
				continue
			}
			file := filepath.Join(root, vendor.Name(), profile.Name(), "Preferences")
			info, e := os.Lstat(file)
			if e != nil || !info.Mode().IsRegular() {
				continue
			}
			data, e := os.ReadFile(file)
			if e != nil {
				return nil, fmt.Errorf("unable to read Brave Preferences at %s: %w", file, e)
			}
			var prefs struct {
				AccountValues struct {
					Brave struct {
						Containers struct {
							List []braveContainer `json:"list"`
						} `json:"containers"`
					} `json:"brave"`
				} `json:"account_values"`
			}
			if e = json.Unmarshal(data, &prefs); e != nil {
				return nil, fmt.Errorf("invalid Brave Preferences at %s: %w", file, e)
			}
			for _, item := range prefs.AccountValues.Brave.Containers.List {
				if strings.TrimSpace(item.Name) != "" && strings.TrimSpace(item.ID) != "" {
					if _, ok := found[item.ID]; !ok {
						found[item.ID] = item
					}
				}
			}
		}
	}
	out := make([]braveContainer, 0, len(found))
	for _, v := range found {
		out = append(out, v)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}
func braveContainerListTool(ctx context.Context) (any, error) {
	_ = ctx
	if _, err := findBraveBinary(); err != nil {
		return nil, err
	}
	items, err := listBraveContainers()
	if err != nil {
		return nil, err
	}
	return map[string]any{"containers": items}, nil
}
func buildBraveLaunchArgs(container, raw string) ([]string, error) {
	parsed, err := url.Parse(raw)
	if err != nil || parsed.Scheme == "" {
		return nil, fmt.Errorf("invalid URL")
	}
	if parsed.Scheme != "http" && parsed.Scheme != "https" && parsed.Scheme != "about" {
		return nil, fmt.Errorf("only http, https, and about URLs can be opened in Brave")
	}
	if (parsed.Scheme == "http" || parsed.Scheme == "https") && parsed.Host == "" {
		return nil, fmt.Errorf("URL host is required")
	}
	return []string{"--container=" + container, parsed.String()}, nil
}
func braveNewTabTool(ctx context.Context, args map[string]any) (any, error) {
	_ = ctx
	container, err := stringArg(args, "container", true)
	if err != nil {
		return nil, err
	}
	raw, err := stringArg(args, "url", true)
	if err != nil {
		return nil, err
	}
	argv, err := buildBraveLaunchArgs(container, raw)
	if err != nil {
		return nil, err
	}
	items, err := listBraveContainers()
	if err != nil {
		return nil, err
	}
	matches := []braveContainer{}
	for _, item := range items {
		if item.Name == container {
			matches = append(matches, item)
		}
	}
	if len(matches) == 0 {
		return nil, fmt.Errorf("Brave container %q was not found; call brave_container_list", container)
	}
	if len(matches) > 1 {
		return nil, fmt.Errorf("Brave container name %q is ambiguous across profiles", container)
	}
	binary, err := findBraveBinary()
	if err != nil {
		return nil, err
	}
	target := argv[1]
	cmd := exec.Command(binary, argv...)
	cmd.Stdout = nil
	cmd.Stderr = nil
	if err = cmd.Start(); err != nil {
		return nil, err
	}
	pid := cmd.Process.Pid
	_ = cmd.Process.Release()
	return map[string]any{"opened": true, "container": container, "url": target, "pid": pid, "executable": binary, "grouped": false, "groupReason": "Toolsmith browser extension integration is not available in the Go backend yet."}, nil
}
