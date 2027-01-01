package httpserver

import (
	"context"
	"encoding/json"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Extra host telemetry matching the fields of the former TypeScript runtime.

func telemetryCommand(name string, args ...string) (string, bool) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, name, args...).Output()
	return strings.TrimSpace(string(out)), err == nil
}

func percent(used, total uint64) float64 {
	if total == 0 {
		return 0
	}
	return float64(int(float64(used)*1000/float64(total)+0.5)) / 10
}

func diskTelemetry() map[string]any {
	out, ok := telemetryCommand("df", "-kP", "/")
	if lines := strings.Split(out, "\n"); ok && len(lines) > 1 {
		if f := strings.Fields(lines[1]); len(f) >= 4 {
			total, e1 := strconv.ParseUint(f[1], 10, 64)
			available, e2 := strconv.ParseUint(f[3], 10, 64)
			if e1 == nil && e2 == nil && total >= available {
				total, available = total*1024, available*1024
				return map[string]any{"path": "/", "total_bytes": total, "available_bytes": available, "used_bytes": total - available, "usage_percent": percent(total-available, total)}
			}
		}
	}
	return map[string]any{"path": "/", "available": false}
}

func gpuTelemetry() map[string]any {
	devices := []map[string]any{}
	out, ok := telemetryCommand("nvidia-smi", "--query-gpu=index,name,driver_version,memory.total,memory.used,memory.free,utilization.gpu,utilization.memory,temperature.gpu,power.draw", "--format=csv,noheader,nounits")
	if ok {
		for _, line := range strings.Split(out, "\n") {
			v := strings.Split(line, ",")
			if len(v) != 10 {
				continue
			}
			number := func(i int) any {
				n, err := strconv.ParseFloat(strings.TrimSpace(v[i]), 64)
				if err != nil {
					return nil
				}
				return n
			}
			devices = append(devices, map[string]any{"index": number(0), "name": strings.TrimSpace(v[1]), "driver_version": strings.TrimSpace(v[2]), "memory_total_mib": number(3), "memory_used_mib": number(4), "memory_free_mib": number(5), "utilization_gpu_percent": number(6), "utilization_memory_percent": number(7), "temperature_c": number(8), "power_draw_w": number(9)})
		}
	}
	var vendor any
	if len(devices) > 0 {
		vendor = "nvidia"
	}
	return map[string]any{"available": len(devices) > 0, "vendor": vendor, "devices": devices}
}

var containerInterface = regexp.MustCompile(`^(docker\d*|br-[0-9a-f]+|veth.*|virbr\d+|cni\d*|flannel.*)$`)

func networkTelemetry() map[string]any {
	interfaces, addresses := []map[string]any{}, []map[string]any{}
	list, _ := net.Interfaces()
	for _, item := range list {
		found, _ := item.Addrs()
		families := []string{}
		for _, address := range found {
			network, ok := address.(*net.IPNet)
			if !ok {
				continue
			}
			family := "IPv6"
			if network.IP.To4() != nil {
				family = "IPv4"
			}
			if !slices.Contains(families, family) {
				families = append(families, family)
			}
			if network.IP.IsLoopback() || network.IP.IsLinkLocalUnicast() || containerInterface.MatchString(item.Name) {
				continue
			}
			scope := "public"
			if ip := network.IP.To4(); network.IP.IsPrivate() || (ip != nil && ip[0] == 100 && ip[1] >= 64 && ip[1] <= 127) {
				scope = "private"
			}
			addresses = append(addresses, map[string]any{"address": network.IP.String(), "family": family, "cidr": network.String(), "interface": item.Name, "scope": scope})
		}
		interfaces = append(interfaces, map[string]any{"name": item.Name, "up": item.Flags&net.FlagUp != 0, "address_count": len(found), "families": families})
	}
	slices.SortStableFunc(addresses, func(a, b map[string]any) int { return strings.Compare(a["family"].(string), b["family"].(string)) })
	return map[string]any{"interfaces": interfaces, "addresses": addresses}
}

var runtimeVersions struct {
	sync.Mutex
	at     time.Time
	values map[string]any
}

// toolVersions is cached: the dashboard is polled and each entry starts a process.
func toolVersions() map[string]any {
	runtimeVersions.Lock()
	defer runtimeVersions.Unlock()
	if time.Since(runtimeVersions.at) < 60*time.Second {
		return runtimeVersions.values
	}
	values := map[string]any{}
	for name, command := range map[string]string{"bun": "bun", "node": "node", "python": "python3", "git": "git", "docker": "docker", "podman": "podman", "go": "go", "rustc": "rustc"} {
		argument := "--version"
		if name == "go" {
			argument = "version"
		}
		values[name] = nil
		if out, ok := telemetryCommand(command, argument); ok && out != "" {
			values[name] = strings.TrimSpace(strings.SplitN(out, "\n", 2)[0])
		}
	}
	runtimeVersions.at, runtimeVersions.values = time.Now(), values
	return values
}

// serviceVersion reads release.json from an installed bundle.
func serviceVersion() string {
	dirs := []string{}
	if ui := os.Getenv("TOOLSMITH_UI_DIR"); ui != "" {
		dirs = append(dirs, filepath.Dir(ui))
	}
	if binary, err := os.Executable(); err == nil {
		dirs = append(dirs, filepath.Dir(binary))
	}
	for _, dir := range dirs {
		data, err := os.ReadFile(filepath.Join(dir, "release.json"))
		var info struct {
			Version string `json:"version"`
		}
		if err == nil && json.Unmarshal(data, &info) == nil && info.Version != "" {
			return info.Version
		}
	}
	return "dev"
}

// nodeNames keeps the platform and architecture values the Console already knows.
func nodeNames() (string, string) {
	platform, arch := runtime.GOOS, runtime.GOARCH
	if platform == "windows" {
		platform = "win32"
	}
	switch arch {
	case "amd64":
		arch = "x64"
	case "386":
		arch = "ia32"
	}
	return platform, arch
}
