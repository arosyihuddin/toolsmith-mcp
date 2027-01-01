package httpserver

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"
)

type procMemory struct {
	PID        int    `json:"pid"`
	PPID       int    `json:"ppid"`
	Name       string `json:"name"`
	Command    string `json:"command"`
	RSS        int64  `json:"memoryRssBytes"`
	Started    string `json:"startedAt,omitempty"`
	Relation   string `json:"relation"`
	Managed    bool   `json:"managed"`
	startTicks string
}
type memoryGroup struct {
	Unit        string       `json:"unit"`
	Kind        string       `json:"kind"`
	Description string       `json:"description,omitempty"`
	Total       int64        `json:"totalBytes"`
	Anon        int64        `json:"anonBytes"`
	File        int64        `json:"fileBytes"`
	Kernel      int64        `json:"kernelBytes"`
	Shmem       int64        `json:"shmemBytes"`
	Processes   []procMemory `json:"processes"`
}

func readIntFile(path string) int64 {
	b, e := os.ReadFile(path)
	if e != nil {
		return 0
	}
	n, _ := strconv.ParseInt(strings.TrimSpace(string(b)), 10, 64)
	return n
}
func ownCgroupPath() string {
	b, e := os.ReadFile("/proc/self/cgroup")
	if e != nil {
		return ""
	}
	for _, l := range strings.Split(string(b), "\n") {
		if strings.HasPrefix(l, "0::") {
			return strings.TrimSpace(strings.TrimPrefix(l, "0::"))
		}
	}
	return ""
}
func procMemoryInfo(pid int, managed bool) (procMemory, bool) {
	var p procMemory
	p.PID = pid
	p.Managed = managed
	stat, e := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if e != nil {
		return p, false
	}
	s := string(stat)
	close := strings.LastIndex(s, ")")
	open := strings.Index(s, "(")
	if open < 0 || close < open {
		return p, false
	}
	p.Name = s[open+1 : close]
	f := strings.Fields(s[close+1:])
	if len(f) < 22 {
		return p, false
	}
	p.PPID, _ = strconv.Atoi(f[1])
	p.startTicks = f[19]
	if boot, err := os.ReadFile("/proc/stat"); err == nil {
		if match := regexp.MustCompile(`(?m)^btime\s+(\d+)`).FindSubmatch(boot); len(match) > 1 {
			if seconds, e := strconv.ParseInt(string(match[1]), 10, 64); e == nil {
				if ticks, e := strconv.ParseInt(p.startTicks, 10, 64); e == nil {
					p.Started = time.Unix(seconds+ticks/100, 0).UTC().Format(time.RFC3339Nano)
				}
			}
		}
	}
	status, _ := os.ReadFile(fmt.Sprintf("/proc/%d/status", pid))
	if m := regexp.MustCompile(`(?m)^VmRSS:\s+(\d+)\s+kB`).FindSubmatch(status); len(m) > 1 {
		p.RSS, _ = strconv.ParseInt(string(m[1]), 10, 64)
		p.RSS *= 1024
	}
	cmd, _ := os.ReadFile(fmt.Sprintf("/proc/%d/cmdline", pid))
	p.Command = strings.TrimSpace(strings.ReplaceAll(string(cmd), "\x00", " "))
	if len(p.Command) > 400 {
		p.Command = p.Command[:397] + "…"
	}
	if p.Command == "" {
		p.Command = "[" + p.Name + "]"
	}
	p.Relation = "detached"
	return p, true
}
func cgroupPIDs(path string) []int { return cgroupPIDsAt("/sys/fs/cgroup", path) }
func cgroupPIDsAt(root, path string) []int {
	b, e := os.ReadFile(filepath.Join(root, path, "cgroup.procs"))
	if e != nil {
		return nil
	}
	out := []int{}
	for _, s := range strings.Fields(string(b)) {
		if n, e := strconv.Atoi(s); e == nil && n > 1 {
			out = append(out, n)
		}
	}
	return out
}
func groupMemory(path, unit, kind string, managed map[int]bool) (memoryGroup, bool) {
	return groupMemoryAt("/sys/fs/cgroup", path, unit, kind, managed)
}
func groupMemoryAt(root, path, unit, kind string, managed map[int]bool) (memoryGroup, bool) {
	d := filepath.Join(root, path)
	current, e := os.ReadFile(filepath.Join(d, "memory.current"))
	if e != nil {
		return memoryGroup{}, false
	}
	g := memoryGroup{Unit: unit, Kind: kind, Total: 0, Processes: []procMemory{}}
	g.Total, _ = strconv.ParseInt(strings.TrimSpace(string(current)), 10, 64)
	b, _ := os.ReadFile(filepath.Join(d, "memory.stat"))
	for _, l := range strings.Split(string(b), "\n") {
		f := strings.Fields(l)
		if len(f) != 2 {
			continue
		}
		n, _ := strconv.ParseInt(f[1], 10, 64)
		switch f[0] {
		case "anon":
			g.Anon = n
		case "file":
			g.File = n
		case "kernel":
			g.Kernel = n
		case "shmem":
			g.Shmem = n
		}
	}
	for _, pid := range cgroupPIDsAt(root, path) {
		if p, ok := procMemoryInfo(pid, managed[pid]); ok {
			g.Processes = append(g.Processes, p)
		}
	}
	sort.Slice(g.Processes, func(i, j int) bool { return g.Processes[i].RSS > g.Processes[j].RSS })
	return g, true
}
func memoryBreakdown(managed map[int]bool) map[string]any {
	return memoryBreakdownWithUpstream(managed, nil)
}
func memoryBreakdownWithUpstream(managed, upstream map[int]bool) map[string]any {
	if runtimeGOOS() != "linux" {
		return map[string]any{"supported": false, "reason": "not_linux", "scopes": []any{}}
	}
	path := ownCgroupPath()
	if path == "" || path == "/" || !strings.HasSuffix(path, ".service") {
		return map[string]any{"supported": false, "reason": "not_a_service", "scopes": []any{}}
	}
	return memoryBreakdownAt("/sys/fs/cgroup", path, os.Getpid(), managed, upstream)
}
func memoryBreakdownAt(root, path string, self int, managed map[int]bool, upstreamPIDs ...map[int]bool) map[string]any {
	if path == "" || path == "/" || !strings.HasSuffix(path, ".service") {
		return map[string]any{"supported": false, "reason": "not_a_service", "scopes": []any{}}
	}
	service, ok := groupMemoryAt(root, path, filepath.Base(path), "service", managed)
	if !ok {
		return map[string]any{"supported": false, "reason": "no_memory_controller", "scopes": []any{}}
	}
	upstream := map[int]bool{}
	if len(upstreamPIDs) > 0 && upstreamPIDs[0] != nil {
		upstream = upstreamPIDs[0]
	}
	parents := map[int]int{}
	for _, p := range service.Processes {
		parents[p.PID] = p.PPID
	}
	descends := func(pid int) bool {
		for n := 0; n < 64 && pid > 1; n++ {
			if pid == self {
				return true
			}
			next, ok := parents[pid]
			if !ok {
				return false
			}
			pid = next
		}
		return false
	}
	for i := range service.Processes {
		p := &service.Processes[i]
		if p.PID == self {
			p.Relation = "self"
		} else if descends(p.PID) || upstream[p.PID] {
			p.Relation = "attached"
		} else {
			p.Relation = "detached"
		}
	}
	parent := filepath.Dir(path)
	scopes := []memoryGroup{}
	entries, _ := os.ReadDir(filepath.Join(root, parent))
	for _, entry := range entries {
		name := entry.Name()
		if !entry.IsDir() || !regexp.MustCompile(`^toolsmith-cmd-[a-z0-9-]+\.scope$`).MatchString(name) {
			continue
		}
		g, ok := groupMemoryAt(root, filepath.ToSlash(filepath.Join(parent, name)), name, "scope", managed)
		if !ok {
			continue
		}
		for i := range g.Processes {
			if g.Processes[i].Managed {
				g.Processes[i].Relation = "attached"
			} else {
				g.Processes[i].Relation = "detached"
			}
		}
		if root == "/sys/fs/cgroup" {
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			out, e := exec.CommandContext(ctx, "systemctl", "--user", "show", "-p", "Description", "--value", name).Output()
			cancel()
			if e == nil {
				g.Description = strings.TrimSpace(string(out))
			}
		}
		scopes = append(scopes, g)
	}
	totals := map[string]int64{"runtime": 0, "attached": 0, "detached": 0, "cache": 0, "other": 0, "all": service.Total}
	groups := append([]memoryGroup{service}, scopes...)
	for _, g := range groups {
		if g.Kind == "scope" {
			totals["all"] += g.Total
		}
		totals["cache"] += g.File
		for _, p := range g.Processes {
			switch p.Relation {
			case "self":
				totals["runtime"] += p.RSS
			case "attached":
				totals["attached"] += p.RSS
			default:
				totals["detached"] += p.RSS
			}
		}
	}
	charged := totals["all"] - totals["cache"]
	rss := totals["runtime"] + totals["attached"] + totals["detached"]
	if rss > 0 && charged >= 0 {
		for _, k := range []string{"runtime", "attached", "detached"} {
			totals[k] = totals[k] * charged / rss
		}
	} else {
		totals["other"] = max64(charged, 0)
	}
	return map[string]any{"supported": true, "service": service, "scopes": scopes, "totals": totals}
}
func max64(a, b int64) int64 {
	if a > b {
		return a
	}
	return b
}
func runtimeGOOS() string { return runtime.GOOS }
func stopDetachedPID(pid int, managed map[int]bool) map[string]any {
	return stopDetachedPIDAt("/sys/fs/cgroup", ownCgroupPath(), os.Getpid(), pid, managed)
}
func stopDetachedPIDAt(root, path string, self, pid int, managed map[int]bool) map[string]any {
	if pid <= 1 || pid == self {
		return map[string]any{"ok": false, "reason": "invalid"}
	}
	if path == "" || !strings.HasSuffix(path, ".service") {
		return map[string]any{"ok": false, "reason": "not_detached"}
	}
	found := false
	for _, n := range cgroupPIDsAt(root, path) {
		if n == pid {
			found = true
			break
		}
	}
	if !found {
		return map[string]any{"ok": false, "reason": "not_found"}
	}
	p, ok := procMemoryInfo(pid, managed[pid])
	if !ok {
		return map[string]any{"ok": false, "reason": "not_found"}
	}
	if p.Managed {
		return map[string]any{"ok": false, "reason": "not_detached"}
	}
	parents := map[int]int{}
	for _, n := range cgroupPIDsAt(root, path) {
		if x, ok := procMemoryInfo(n, managed[n]); ok {
			parents[n] = x.PPID
		}
	}
	for n, guard := pid, 0; n > 1 && guard < 64; guard++ {
		if n == self || managed[n] {
			return map[string]any{"ok": false, "reason": "not_detached"}
		}
		next, ok := parents[n]
		if !ok {
			break
		}
		n = next
	}
	current, stillPresent := procMemoryInfo(pid, managed[pid])
	if !stillPresent || current.startTicks != p.startTicks || current.Managed {
		return map[string]any{"ok": false, "reason": "not_found"}
	}
	if e := syscall.Kill(pid, syscall.SIGTERM); e != nil {
		return map[string]any{"ok": false, "reason": "not_found"}
	}
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if _, e := os.Stat(fmt.Sprintf("/proc/%d", pid)); os.IsNotExist(e) {
			return map[string]any{"ok": true, "forced": false}
		}
		time.Sleep(200 * time.Millisecond)
	}
	_ = syscall.Kill(pid, syscall.SIGKILL)
	return map[string]any{"ok": true, "forced": true}
}
func stopDetachedScope(scope string, managed map[int]bool) map[string]any {
	return stopDetachedScopeAt("/sys/fs/cgroup", ownCgroupPath(), scope, managed, "systemctl")
}
func stopDetachedScopeAt(root, path, scope string, managed map[int]bool, systemctl string) map[string]any {
	if !regexp.MustCompile(`^toolsmith-cmd-[a-z0-9-]+\.scope$`).MatchString(scope) {
		return map[string]any{"ok": false, "reason": "invalid"}
	}
	if path == "" || !strings.HasSuffix(path, ".service") {
		return map[string]any{"ok": false, "reason": "not_detached"}
	}
	group := filepath.ToSlash(filepath.Join(filepath.Dir(path), scope))
	if _, ok := groupMemoryAt(root, group, scope, "scope", managed); !ok {
		return map[string]any{"ok": false, "reason": "not_found"}
	}
	for _, pid := range cgroupPIDsAt(root, group) {
		if managed[pid] {
			return map[string]any{"ok": false, "reason": "not_detached"}
		}
	}
	c := exec.Command(systemctl, "--user", "stop", scope)
	if e := c.Run(); e != nil {
		return map[string]any{"ok": false, "reason": "not_detached"}
	}
	return map[string]any{"ok": true, "forced": false}
}
