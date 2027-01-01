package managedprocess

import (
	"fmt"
	"github.com/arosyihuddin/toolsmith-mcp/backend-go/internal/events"
	"github.com/arosyihuddin/toolsmith-mcp/backend-go/internal/processutil"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"
)

type record struct {
	id                               string
	pid                              int
	source, kind, label, cwd, status string
	started, ended                   time.Time
	exitCode                         int
	bus                              *events.Bus
	stoppable                        bool
}
type Handle struct {
	id  string
	pid int
}

func (h *Handle) ID() string {
	if h == nil {
		return ""
	}
	return h.id
}

var state = struct {
	sync.Mutex
	records map[string]*record
}{records: map[string]*record{}}
var cpuState = struct {
	sync.Mutex
	samples map[int]struct {
		seconds float64
		at      time.Time
	}
}{samples: map[int]struct {
	seconds float64
	at      time.Time
}{}}

func Register(bus *events.Bus, pid int, source, label, cwd string) *Handle {
	kind := "command"
	if source == "terminal" {
		kind = "terminal"
	}
	if source == "tunnel" {
		kind = "service"
	}
	id := fmt.Sprintf("%s:%d:%d", source, pid, time.Now().UnixNano())
	return RegisterWithID(bus, id, pid, source, kind, label, cwd)
}
func RegisterWithID(bus *events.Bus, id string, pid int, source, kind, label, cwd string) *Handle {
	if pid <= 1 || id == "" {
		return nil
	}
	state.Lock()
	state.records[id] = &record{id: id, pid: pid, source: source, kind: kind, label: label, cwd: cwd, status: "running", started: time.Now().UTC(), bus: bus, stoppable: true}
	prune()
	state.Unlock()
	publish(bus)
	return &Handle{id: id, pid: pid}
}
func Source(id string) string {
	state.Lock()
	defer state.Unlock()
	if r := state.records[id]; r != nil {
		return r.source
	}
	return ""
}

func (h *Handle) Finish(err error) {
	if h == nil {
		return
	}
	state.Lock()
	r := state.records[h.id]
	if r != nil && r.status == "running" {
		r.ended = time.Now().UTC()
		r.stoppable = false
		if err == nil {
			r.status = "exited"
		} else {
			r.status = "failed"
		}
		if x, ok := err.(*exec.ExitError); ok {
			r.exitCode = x.ExitCode()
		}
	}
	var bus *events.Bus
	if r != nil {
		bus = r.bus
	}
	state.Unlock()
	cpuState.Lock()
	delete(cpuState.samples, h.pid)
	cpuState.Unlock()
	publish(bus)
}
func (h *Handle) Stop() {
	if h != nil {
		processutil.TerminateGroup(h.pid)
	}
}
func Snapshots() []map[string]any {
	state.Lock()
	defer state.Unlock()
	out := make([]map[string]any, 0, len(state.records))
	for _, r := range state.records {
		m := map[string]any{"id": r.id, "pid": r.pid, "source": r.source, "kind": r.kind, "label": r.label, "status": r.status, "startedAt": r.started.Format(time.RFC3339Nano), "stoppable": r.stoppable}
		if r.cwd != "" {
			m["cwd"] = r.cwd
		}
		if !r.ended.IsZero() {
			m["endedAt"] = r.ended.Format(time.RFC3339Nano)
			m["exitCode"] = r.exitCode
		}
		if r.status == "running" || r.status == "stopping" {
			for k, v := range ReadMetrics(r.pid) {
				m[k] = v
			}
		}
		out = append(out, m)
	}
	return out
}
func Stop(id string) bool {
	state.Lock()
	r := state.records[id]
	if r == nil || r.status != "running" || !r.stoppable {
		state.Unlock()
		return false
	}
	r.status = "stopping"
	pid, bus := r.pid, r.bus
	state.Unlock()
	publish(bus)
	processutil.TerminateGroup(pid)
	cpuState.Lock()
	delete(cpuState.samples, pid)
	cpuState.Unlock()
	state.Lock()
	if r.status == "stopping" {
		r.status = "stopped"
		r.ended = time.Now().UTC()
		r.stoppable = false
	}
	state.Unlock()
	publish(bus)
	return true
}
func ReadMetrics(pid int) map[string]any {
	if runtime.GOOS != "linux" || pid <= 1 {
		return map[string]any{}
	}
	b, e := os.ReadFile(fmt.Sprintf("/proc/%d/status", pid))
	if e != nil {
		return map[string]any{}
	}
	var rss int64
	for _, line := range strings.Split(string(b), "\n") {
		if strings.HasPrefix(line, "VmRSS:") {
			f := strings.Fields(line)
			if len(f) > 1 {
				n, _ := strconv.ParseInt(f[1], 10, 64)
				rss = n * 1024
			}
		}
	}
	s, e := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if e != nil {
		return map[string]any{"memoryRssBytes": rss}
	}
	v := string(s)
	i := strings.LastIndex(v, ")")
	f := strings.Fields(v[i+1:])
	if len(f) < 13 {
		return map[string]any{"memoryRssBytes": rss}
	}
	u, _ := strconv.ParseFloat(f[11], 64)
	sys, _ := strconv.ParseFloat(f[12], 64)
	seconds := (u + sys) / 100
	now := time.Now()
	out := map[string]any{"memoryRssBytes": rss, "cpuTimeSeconds": seconds, "processName": v[strings.Index(v, "(")+1 : i]}
	cpuState.Lock()
	prev, ok := cpuState.samples[pid]
	cpuState.samples[pid] = struct {
		seconds float64
		at      time.Time
	}{seconds, now}
	cpuState.Unlock()
	if ok && now.After(prev.at) {
		out["cpuPercent"] = maxFloat(0, (seconds-prev.seconds)/now.Sub(prev.at).Seconds()*100)
	}
	return out
}
func maxFloat(a, b float64) float64 {
	if a > b {
		return a
	}
	return b
}

func prune() {
	if len(state.records) <= 200 {
		return
	}
	for id, r := range state.records {
		if r.status != "running" && r.status != "stopping" {
			delete(state.records, id)
			if len(state.records) <= 200 {
				break
			}
		}
	}
}
func publish(bus *events.Bus) {
	if bus != nil {
		bus.PublishDashboard(events.DashboardEvent{Type: "process.updated", Data: map[string]any{"processes": Snapshots()}})
	}
}
