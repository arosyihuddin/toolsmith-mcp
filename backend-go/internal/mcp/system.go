package mcp

import (
	"context"
	"net"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
)

func systemToolDefinitions() []Tool {
	return []Tool{
		newTool("system_info", "Get a structured host snapshot including OS, CPU, memory, GPU availability, root filesystem, desktop session, runtimes and network interfaces.", map[string]ToolField{}),
		newTool("hardware_info", "Get CPU, memory, GPU and root filesystem information.", map[string]ToolField{}),
		newTool("capabilities", "Detect GUI session, display server, accessibility bus, NVIDIA GPU and installed runtimes.", map[string]ToolField{}),
	}
}

func readMemInfo() map[string]uint64 {
	data, err := os.ReadFile("/proc/meminfo")
	if err != nil {
		return map[string]uint64{}
	}
	out := map[string]uint64{}
	for _, line := range strings.Split(string(data), "\n") {
		parts := strings.Fields(line)
		if len(parts) >= 2 {
			if n, e := strconv.ParseUint(parts[1], 10, 64); e == nil {
				out[strings.TrimSuffix(parts[0], ":")] = n * 1024
			}
		}
	}
	return out
}
func cpuModel() string {
	data, err := os.ReadFile("/proc/cpuinfo")
	if err != nil {
		return runtime.GOARCH
	}
	for _, line := range strings.Split(string(data), "\n") {
		if strings.HasPrefix(line, "model name") || strings.HasPrefix(line, "Hardware") {
			parts := strings.SplitN(line, ":", 2)
			if len(parts) == 2 {
				return strings.TrimSpace(parts[1])
			}
		}
	}
	return runtime.GOARCH
}
func diskInfo() map[string]any {
	out, err := exec.Command("df", "-B1", "/").Output()
	if err != nil {
		return map[string]any{}
	}
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	if len(lines) < 2 {
		return map[string]any{}
	}
	fields := strings.Fields(lines[1])
	if len(fields) < 6 {
		return map[string]any{}
	}
	total, _ := strconv.ParseUint(fields[1], 10, 64)
	used, _ := strconv.ParseUint(fields[2], 10, 64)
	free, _ := strconv.ParseUint(fields[3], 10, 64)
	return map[string]any{"filesystem": fields[0], "total_bytes": total, "used_bytes": used, "available_bytes": free, "mount": fields[len(fields)-1]}
}
func gpuInfo() []map[string]string {
	path, err := exec.LookPath("nvidia-smi")
	if err != nil {
		return []map[string]string{}
	}
	out, err := exec.Command(path, "--query-gpu=name,memory.total", "--format=csv,noheader,nounits").Output()
	if err != nil {
		return []map[string]string{}
	}
	result := []map[string]string{}
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		p := strings.SplitN(line, ",", 2)
		if len(p) == 2 {
			result = append(result, map[string]string{"name": strings.TrimSpace(p[0]), "memory_mb": strings.TrimSpace(p[1])})
		}
	}
	return result
}
func hasBinary(name string) bool { _, err := exec.LookPath(name); return err == nil }
func systemSnapshot() map[string]any {
	interfaces := []map[string]any{}
	if list, err := net.Interfaces(); err == nil {
		for _, item := range list {
			addresses, _ := item.Addrs()
			values := []string{}
			for _, address := range addresses {
				values = append(values, address.String())
			}
			interfaces = append(interfaces, map[string]any{"name": item.Name, "addresses": values, "up": item.Flags&net.FlagUp != 0})
		}
	}
	host, _ := os.Hostname()
	return map[string]any{
		"os": runtime.GOOS, "arch": runtime.GOARCH, "hostname": host,
		"cpu":    map[string]any{"model": cpuModel(), "logical_cores": runtime.NumCPU()},
		"memory": readMemInfo(), "gpu": gpuInfo(), "disk": diskInfo(),
		"desktop":            map[string]string{"desktop": os.Getenv("XDG_CURRENT_DESKTOP"), "session_type": os.Getenv("XDG_SESSION_TYPE"), "display": os.Getenv("WAYLAND_DISPLAY"), "x_display": os.Getenv("DISPLAY")},
		"runtimes":           map[string]bool{"go": true, "bun": hasBinary("bun"), "node": hasBinary("node"), "python": hasBinary("python3"), "rust": hasBinary("rustc")},
		"network_interfaces": interfaces,
	}
}
func systemTool(ctx context.Context, name string) (any, error) {
	_ = ctx
	snapshot := systemSnapshot()
	switch name {
	case "system_info":
		return snapshot, nil
	case "hardware_info":
		return map[string]any{"cpu": snapshot["cpu"], "memory": snapshot["memory"], "gpu": snapshot["gpu"], "disk": snapshot["disk"]}, nil
	case "capabilities":
		return map[string]any{
			"gui_session":    os.Getenv("WAYLAND_DISPLAY") != "" || os.Getenv("DISPLAY") != "",
			"display_server": os.Getenv("XDG_SESSION_TYPE"), "accessibility_bus": os.Getenv("AT_SPI_BUS_ADDRESS") != "",
			"nvidia_gpu": len(snapshot["gpu"].([]map[string]string)) > 0, "runtimes": snapshot["runtimes"],
			"tools": map[string]bool{"ydotool": hasBinary("ydotool"), "wtype": hasBinary("wtype"), "xdotool": hasBinary("xdotool"), "grim": hasBinary("grim"), "hyprctl": hasBinary("hyprctl")},
		}, nil
	default:
		return nil, nil
	}
}
