package servermode

import (
	"bufio"
	"context"
	"crypto/subtle"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/arosyihuddin/toolsmith-mcp/backend-go/internal/apitoken"
	"io"
	"math"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/arosyihuddin/toolsmith-mcp/backend-go/internal/processutil"
	"github.com/google/uuid"
)

type port struct {
	Port       int    `json:"port"`
	TargetPort int    `json:"targetPort,omitempty"`
	Protocol   string `json:"protocol"`
	Address    string `json:"address,omitempty"`
}
type service struct {
	ID          string  `json:"id"`
	Source      string  `json:"source"`
	Name        string  `json:"name"`
	Description string  `json:"description,omitempty"`
	Status      string  `json:"status"`
	State       string  `json:"state"`
	Group       string  `json:"group,omitempty"`
	StartedAt   string  `json:"startedAt,omitempty"`
	CPUPercent  float64 `json:"cpuPercent,omitempty"`
	MemoryBytes uint64  `json:"memoryBytes,omitempty"`
	Restarts    int     `json:"restarts,omitempty"`
	PID         int     `json:"pid,omitempty"`
	Ports       []port  `json:"ports"`
	HasLogs     bool    `json:"hasLogs"`
}
type sourceStatus struct {
	Available bool   `json:"available"`
	Error     string `json:"error,omitempty"`
	Count     int    `json:"count"`
}
type logLine struct {
	T       string `json:"t,omitempty"`
	Text    string `json:"text"`
	Stream  string `json:"stream,omitempty"`
	Level   string `json:"level,omitempty"`
	Service string `json:"service,omitempty"`
}
type Handler struct {
	db       *sql.DB
	token    string
	mu       sync.Mutex
	cache    map[string]cached
	streams  int
	inFlight map[string]bool
}
type cached struct {
	until time.Time
	value any
}

func New(db *sql.DB, token string) *Handler {
	return &Handler{db: db, token: token, cache: map[string]cached{}, inFlight: map[string]bool{}}
}
func (h *Handler) auth(r *http.Request) bool {
	expected := apitoken.Current(h.token)
	if expected == "" {
		return false
	}
	p := strings.Fields(r.Header.Get("Authorization"))
	return len(p) == 2 && strings.EqualFold(p[0], "Bearer") && len(p[1]) == len(expected) && subtle.ConstantTimeCompare([]byte(p[1]), []byte(expected)) == 1
}
func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if !h.auth(r) {
		http.Error(w, "unauthorized", 401)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	route := strings.TrimPrefix(r.URL.Path, "/api/server/")
	var result any
	var err error
	status := 200
	switch {
	case r.Method == "GET" && route == "overview":
		result, err = h.overview(r.Context(), r.URL.Query().Get("all") == "1")
	case r.Method == "GET" && route == "service":
		id := r.URL.Query().Get("id")
		if id == "" {
			status = 400
		} else {
			result, err = h.detail(r.Context(), id)
			result = map[string]any{"id": id, "detail": result}
		}
	case r.Method == "GET" && route == "logs":
		since, until := r.URL.Query().Get("since"), r.URL.Query().Get("until")
		if r.URL.Query().Get("id") == "" {
			status = 400
		} else if (since != "" && invalidDate(since)) || (until != "" && invalidDate(until)) {
			status = 400
			err = fmt.Errorf("Format waktu tidak valid")
		} else {
			result, err = h.logs(r.Context(), r.URL.Query().Get("id"), intQuery(r, "lines", 300, 1, 5000), since, until)
		}
	case r.Method == "GET" && route == "logs/stream":
		h.stream(w, r)
		return
	case r.Method == "GET" && route == "ports":
		result, err = h.ports(r.Context())
	case r.Method == "GET" && route == "nginx/summary":
		id := r.URL.Query().Get("id")
		if id == "" {
			status = http.StatusBadRequest
			err = fmt.Errorf("Parameter id wajib")
		} else {
			result, err = h.nginxSummary(r.Context(), id)
		}
	case (r.Method == "GET" || r.Method == "PUT") && route == "log-files":
		result, err = h.logFiles(w, r)
	case r.Method == "GET" && route == "schedule":
		result, err = h.schedule(r.Context())
	case r.Method == "GET" && route == "disk":
		result, err = h.disk(r.Context())
	case r.Method == "GET" && route == "disk/folders":
		result, err = largestFolders(r.Context(), r.URL.Query().Get("path"))
	case r.Method == "GET" && route == "security/firewall":
		result, err = firewall(r.Context(), r.URL.Query().Get("rules") == "1")
	case r.Method == "GET" && route == "security/certificates":
		result, err = certificates(r.Context())
	case r.Method == "GET" && route == "processes":
		result, err = h.cached(r.Context(), "server-processes", 2*time.Second, func() (any, error) { return listProcesses() })
	case r.Method == "POST" && route == "processes/stop":
		result, err = h.stopProcess(r)
	case strings.HasPrefix(route, "actions/"):
		result, status, err = h.actions(r, strings.TrimPrefix(route, "actions/"))
	default:
		status = 404
	}
	if err != nil {
		if status == 200 {
			status = 500
		}
		write(w, status, map[string]any{"error": err.Error()})
		return
	}
	if result == nil {
		if status == 400 {
			write(w, 400, map[string]any{"error": "Parameter id wajib"})
		} else {
			write(w, status, map[string]any{"error": "Not found"})
		}
		return
	}
	write(w, status, result)
}
func write(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
func intQuery(r *http.Request, key string, def, min, max int) int {
	n, e := strconv.Atoi(r.URL.Query().Get(key))
	if e != nil || n < min {
		return def
	}
	if n > max {
		return max
	}
	return n
}
func run(ctx context.Context, timeout time.Duration, name string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Env = os.Environ()
	out, err := cmd.CombinedOutput()
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return string(out), fmt.Errorf("%s timed out", name)
	}
	if err != nil {
		return string(out), fmt.Errorf("%s: %s", name, strings.TrimSpace(string(out)))
	}
	return string(out), nil
}
func available(name string) bool { _, err := exec.LookPath(name); return err == nil }
func (h *Handler) cached(ctx context.Context, key string, ttl time.Duration, fn func() (any, error)) (any, error) {
	h.mu.Lock()
	if c, ok := h.cache[key]; ok && time.Now().Before(c.until) {
		h.mu.Unlock()
		return c.value, nil
	}
	h.mu.Unlock()
	v, err := fn()
	if err != nil {
		return nil, err
	}
	h.mu.Lock()
	h.cache[key] = cached{time.Now().Add(ttl), v}
	h.mu.Unlock()
	return v, nil
}
func (h *Handler) overview(ctx context.Context, all bool) (any, error) {
	key := "overview"
	if all {
		key = "overview:all"
	}
	v, e := h.cached(ctx, key, 3*time.Second, func() (any, error) {
		services := []service{}
		sources := map[string]sourceStatus{}
		for _, source := range []string{"docker", "systemd", "pm2", "nginx"} {
			items, ok, err := h.collect(ctx, source, all)
			st := sourceStatus{Available: ok, Count: len(items)}
			if err != nil {
				st.Error = err.Error()
			}
			if !ok && err != nil {
				st.Error = err.Error()
			}
			sources[source] = st
			services = append(services, items...)
		}
		sort.Slice(services, func(i, j int) bool { return services[i].Name < services[j].Name })
		return map[string]any{"generatedAt": time.Now().UTC(), "sources": sources, "services": services}, nil
	})
	return v, e
}
func (h *Handler) collect(ctx context.Context, source string, all bool) ([]service, bool, error) {
	items := []service{}
	switch source {
	case "systemd":
		if !available("systemctl") {
			return items, false, fmt.Errorf("systemd tidak tersedia")
		}
		out, err := runSystemctl(ctx, "system", 8*time.Second, "list-units", "--all", "--type=service", "--no-legend", "--no-pager", "--plain")
		if err != nil {
			return items, true, err
		}
		sc := bufio.NewScanner(strings.NewReader(out))
		for sc.Scan() {
			unit, active, sub, desc, ok := parseSystemdUnitLine(sc.Text())
			if !ok {
				continue
			}
			status := systemdUnitStatus(active, sub)
			if !all && active == "inactive" && sub != "failed" || !all && sub == "exited" {
				continue
			}
			items = append(items, service{ID: "systemd:system:" + unit, Source: "systemd", Name: unescapeSystemdUnit(unit), Description: desc, Status: status, State: active + "/" + sub, Group: "system", Ports: []port{}, HasLogs: true})
		}
		if available("systemctl") {
			userOut, e := runSystemctl(ctx, "user", 8*time.Second, "list-units", "--all", "--type=service", "--no-legend", "--no-pager", "--plain")
			if e == nil {
				sc := bufio.NewScanner(strings.NewReader(userOut))
				for sc.Scan() {
					unit, active, sub, desc, ok := parseSystemdUnitLine(sc.Text())
					if !ok {
						continue
					}
					status := systemdUnitStatus(active, sub)
					if all || (active != "inactive" && sub != "exited") || sub == "failed" {
						items = append(items, service{ID: "systemd:user:" + unit, Source: "systemd", Name: unescapeSystemdUnit(unit), Description: desc, Status: status, State: active + "/" + sub, Group: "user", Ports: []port{}, HasLogs: true})
					}
				}
			}
		}
		enrichSystemd(ctx, items)
	case "docker":
		items, err := dockerServices(ctx)
		if err != nil {
			return items, false, err
		}
		return items, true, nil

	case "pm2":
		if !available("pm2") {
			return items, false, fmt.Errorf("PM2 tidak terpasang")
		}
		out, err := run(ctx, 8*time.Second, "pm2", "jlist")
		if err != nil {
			return items, true, err
		}
		var list []struct {
			PMID int    `json:"pm_id"`
			Name string `json:"name"`
			PID  int    `json:"pid"`
			Env  struct {
				Status   string `json:"status"`
				Restarts int    `json:"restart_time"`
				Created  int64  `json:"created_at"`
			} `json:"pm2_env"`
			Monit struct {
				CPU    float64 `json:"cpu"`
				Memory uint64  `json:"memory"`
			} `json:"monit"`
		}
		if json.Unmarshal([]byte(out), &list) != nil {
			return items, true, fmt.Errorf("invalid PM2 response")
		}
		for _, p := range list {
			status := p.Env.Status
			if status != "online" {
				status = "stopped"
			} else {
				status = "running"
			}
			items = append(items, service{ID: "pm2:" + strconv.Itoa(p.PMID), Source: "pm2", Name: p.Name, Status: status, State: p.Env.Status, PID: p.PID, CPUPercent: p.Monit.CPU, MemoryBytes: p.Monit.Memory, Restarts: p.Env.Restarts, Ports: []port{}, HasLogs: true})
		}
	case "nginx":
		if !available("nginx") {
			return items, false, fmt.Errorf("Nginx tidak terpasang")
		}
		raw, _, err := nginxConfig(ctx)
		if err != nil && len(raw) == 0 {
			return items, true, err
		}
		items = append(items, service{ID: "nginx:server", Source: "nginx", Name: "Nginx", Status: "running", State: "configuration loaded", Ports: []port{}, HasLogs: true})
		seen := map[string]bool{}
		for _, site := range parseNginxSites(raw) {
			for _, host := range site.Names {
				key := host + "@" + strconv.Itoa(site.Listen)
				if seen[key] {
					continue
				}
				seen[key] = true
				items = append(items, service{ID: "nginx:site:" + key, Source: "nginx", Name: host, Description: site.ProxyPass, Status: "running", State: "configured", Ports: []port{{Port: site.Listen, Protocol: "tcp"}}, HasLogs: true})
			}
		}
	}
	return items, true, nil
}

type nginxSite struct {
	Listen      int
	Names       []string
	Root        string
	ProxyPass   string
	AccessLog   string
	ErrorLog    string
	Certificate string
}

func nginxConfig(ctx context.Context) (string, string, error) {
	path := strings.TrimSpace(os.Getenv("TOOLSMITH_NGINX_CONF"))
	args := []string{"-T"}
	if path != "" {
		args = append(args, "-c", path)
	} else {
		path = "/etc/nginx/nginx.conf"
	}
	raw, err := run(ctx, 12*time.Second, "nginx", args...)
	return raw, path, err
}
func nginxHTTPDirective(raw, name string) string {
	inHTTP := false
	depth := 0
	for _, rawLine := range strings.Split(raw, "\n") {
		line := strings.TrimSpace(strings.SplitN(rawLine, "#", 2)[0])
		if line == "" {
			continue
		}
		if !inHTTP {
			if strings.HasPrefix(line, "http ") && strings.Contains(line, "{") {
				inHTTP = true
				depth = strings.Count(line, "{") - strings.Count(line, "}")
			}
			continue
		}
		if depth == 1 {
			fields := strings.Fields(strings.TrimSuffix(line, ";"))
			if len(fields) >= 2 && fields[0] == name {
				return strings.Trim(fields[1], "\"'")
			}
		}
		depth += strings.Count(line, "{") - strings.Count(line, "}")
		if depth <= 0 {
			break
		}
	}
	return ""
}

func nginxLogPath(value, configPath, fallback string) string {
	value = strings.TrimSpace(strings.SplitN(value, " ", 2)[0])
	if value == "" || value == "off" || strings.HasPrefix(value, "syslog:") || value == "stderr" {
		return fallback
	}
	if filepath.IsAbs(value) {
		return filepath.Clean(value)
	}
	return filepath.Clean(filepath.Join(filepath.Dir(configPath), value))
}

func parseNginxSites(raw string) []nginxSite {
	sites := []nginxSite{}
	defaultAccess := nginxHTTPDirective(raw, "access_log")
	defaultError := nginxHTTPDirective(raw, "error_log")
	if defaultAccess == "" {
		defaultAccess = "/var/log/nginx/access.log"
	}
	if defaultError == "" {
		defaultError = "/var/log/nginx/error.log"
	}
	active := false
	depth := 0
	site := nginxSite{Listen: 80, AccessLog: defaultAccess, ErrorLog: defaultError}
	for _, rawLine := range strings.Split(raw, "\n") {
		line := strings.TrimSpace(strings.SplitN(rawLine, "#", 2)[0])
		if !active {
			if strings.HasPrefix(line, "server ") && strings.Contains(line, "{") {
				active = true
				depth = 1
				site = nginxSite{Listen: 80, AccessLog: defaultAccess, ErrorLog: defaultError}
			}
			continue
		}
		if line != "" {
			fields := strings.Fields(strings.TrimSuffix(line, ";"))
			if len(fields) >= 2 {
				value := strings.Trim(fields[1], "\"'")
				switch fields[0] {
				case "listen":
					candidate := strings.Split(value, ":")
					n, _ := strconv.Atoi(candidate[len(candidate)-1])
					if n > 0 {
						site.Listen = n
					}
				case "server_name":
					for _, name := range fields[1:] {
						name = strings.Trim(name, ";\"'")
						if name != "" && name != "_" {
							site.Names = append(site.Names, name)
						}
					}
				case "root":
					site.Root = value
				case "proxy_pass":
					site.ProxyPass = value
				case "access_log":
					site.AccessLog = value
				case "error_log":
					site.ErrorLog = value
				case "ssl_certificate":
					site.Certificate = value
				}
			}
		}
		depth += strings.Count(line, "{")
		depth -= strings.Count(line, "}")
		if depth <= 0 {
			if len(site.Names) > 0 {
				sites = append(sites, site)
			}
			active = false
			depth = 0
		}
	}
	return sites
}
func nginxSiteForID(ctx context.Context, id string) (nginxSite, string, error) {
	raw, path, err := nginxConfig(ctx)
	if err != nil && len(raw) == 0 {
		return nginxSite{}, path, err
	}
	parts := strings.SplitN(strings.TrimPrefix(id, "nginx:site:"), "@", 2)
	host := ""
	portNumber := 0
	if len(parts) > 0 {
		host = parts[0]
	}
	if len(parts) > 1 {
		portNumber, _ = strconv.Atoi(parts[1])
	}
	for _, site := range parseNginxSites(raw) {
		if (portNumber == 0 || site.Listen == portNumber) && contains(site.Names, host) {
			return site, path, nil
		}
	}
	return nginxSite{}, path, fmt.Errorf("Site nginx tidak ditemukan")
}
func contains(items []string, value string) bool {
	for _, item := range items {
		if item == value {
			return true
		}
	}
	return false
}
func nginxCommandArgs(args ...string) []string {
	out := append([]string{}, args...)
	if path := strings.TrimSpace(os.Getenv("TOOLSMITH_NGINX_CONF")); path != "" {
		out = append(out, "-c", path)
	}
	return out
}

func invalidDate(value string) bool {
	_, err := time.Parse(time.RFC3339, value)
	if err == nil {
		return false
	}
	_, err = time.Parse("2006-01-02", value)
	return err != nil
}
func actionLabel(action string) string {
	labels := map[string]string{"nginx-test": "Tes config", "nginx-reload": "Reload nginx", "compose-restart": "Restart project Compose"}
	if v := labels[action]; v != "" {
		return v
	}
	return strings.ToUpper(action[:1]) + action[1:]
}
func composeGroup(labels string) string {
	for _, part := range strings.Split(labels, ",") {
		key, value, ok := strings.Cut(strings.TrimSpace(part), "=")
		if ok && key == "com.docker.compose.project" {
			return value
		}
	}
	return ""
}
func runSystemctl(ctx context.Context, scope string, timeout time.Duration, args ...string) (string, error) {
	return runWithEnv(ctx, timeout, systemdScopeEnv(scope), "systemctl", append(systemdScopeArgs(scope), args...)...)
}

// parseSystemdUnitLine parses one `systemctl list-units --type=service` row.
// Failed or not-found units may carry a leading status glyph (● × *), which is skipped.
func parseSystemdUnitLine(line string) (unit, active, sub, desc string, ok bool) {
	f := strings.Fields(line)
	if len(f) > 0 && !strings.Contains(f[0], ".") {
		f = f[1:]
	}
	if len(f) < 4 || !strings.HasSuffix(f[0], ".service") {
		return "", "", "", "", false
	}
	return f[0], f[2], f[3], strings.Join(f[4:], " "), true
}
func systemdUnitStatus(active, sub string) string {
	if active == "failed" || sub == "failed" {
		return "failed"
	}
	if active == "activating" || active == "reloading" || active == "deactivating" || sub == "auto-restart" {
		return "restarting"
	}
	if active == "active" {
		if sub == "exited" {
			return "exited"
		}
		return "running"
	}
	if active == "inactive" {
		return "stopped"
	}
	return "unknown"
}
func unescapeSystemdUnit(value string) string {
	re := regexp.MustCompile(`\\x([0-9a-fA-F]{2})`)
	return re.ReplaceAllStringFunc(value, func(match string) string {
		hex := match[2:]
		n, err := strconv.ParseInt(hex, 16, 32)
		if err != nil {
			return match
		}
		return string(rune(n))
	})
}

var systemdCPUSamples = struct {
	sync.Mutex
	values map[string]struct {
		cpu uint64
		at  time.Time
	}
}{values: map[string]struct {
	cpu uint64
	at  time.Time
}{}}

func systemdCPUPercent(id string, cpu uint64) (float64, bool) {
	now := time.Now()
	systemdCPUSamples.Lock()
	defer systemdCPUSamples.Unlock()
	previous, ok := systemdCPUSamples.values[id]
	systemdCPUSamples.values[id] = struct {
		cpu uint64
		at  time.Time
	}{cpu, now}
	if !ok || now.Sub(previous.at) <= 0 || cpu < previous.cpu {
		return 0, false
	}
	return float64(cpu-previous.cpu) / float64(now.Sub(previous.at).Nanoseconds()) * 100, true
}
func enrichSystemd(ctx context.Context, items []service) {
	for _, scope := range []string{"system", "user"} {
		units := []string{}
		for _, item := range items {
			if item.Source == "systemd" && item.Group == scope {
				units = append(units, item.Name)
			}
		}
		if len(units) == 0 {
			continue
		}
		args := []string{"show", "--no-pager", "--timestamp=unix", "--property=Id,MainPID,ExecMainStartTimestamp,MemoryCurrent,CPUUsageNSec,NRestarts"}
		rawUnits := []string{}
		for _, item := range items {
			if item.Source == "systemd" && item.Group == scope {
				parts := strings.SplitN(item.ID, ":", 3)
				if len(parts) == 3 {
					rawUnits = append(rawUnits, parts[2])
				}
			}
		}
		args = append(args, rawUnits...)
		raw, err := runSystemctl(ctx, scope, 10*time.Second, args...)
		if err != nil {
			continue
		}
		records := []map[string]string{}
		current := map[string]string{}
		for _, line := range strings.Split(raw, "\n") {
			if strings.TrimSpace(line) == "" {
				if len(current) > 0 {
					records = append(records, current)
					current = map[string]string{}
				}
				continue
			}
			k, v, ok := strings.Cut(line, "=")
			if ok {
				current[k] = v
			}
		}
		if len(current) > 0 {
			records = append(records, current)
		}
		byID := map[string]map[string]string{}
		for _, record := range records {
			if id := record["Id"]; id != "" {
				byID[id] = record
			}
		}
		for i := range items {
			if items[i].Source != "systemd" || items[i].Group != scope {
				continue
			}
			unitID := items[i].Name
			if parts := strings.SplitN(items[i].ID, ":", 3); len(parts) == 3 {
				unitID = parts[2]
			}
			record := byID[unitID]
			if record == nil {
				continue
			}
			items[i].PID, _ = strconv.Atoi(record["MainPID"])
			items[i].MemoryBytes, _ = strconv.ParseUint(record["MemoryCurrent"], 10, 64)
			items[i].Restarts, _ = strconv.Atoi(record["NRestarts"])
			if cpu, err := strconv.ParseUint(record["CPUUsageNSec"], 10, 64); err == nil {
				if pct, ok := systemdCPUPercent(items[i].ID, cpu); ok {
					items[i].CPUPercent = pct
				}
			}
			if started := record["ExecMainStartTimestamp"]; started != "" {
				items[i].StartedAt = systemdTimeValue(started)
			}
		}
	}
}

func shortID(value string) string {
	if len(value) > 12 {
		return value[:12]
	}
	return value
}
func parseDockerPorts(raw string) []port {
	out := []port{}
	for _, part := range strings.Split(raw, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		proto := "tcp"
		if strings.Contains(part, "/udp") {
			proto = "udp"
		}
		hostPart, targetPart := part, ""
		if i := strings.Index(part, "->"); i >= 0 {
			hostPart = part[:i]
			targetPart = part[i+2:]
		}
		hostPort := hostPart[strings.LastIndex(hostPart, ":")+1:]
		n, e := strconv.Atoi(hostPort)
		if e != nil || n <= 0 {
			continue
		}
		target := 0
		if targetPart != "" {
			targetText := strings.SplitN(targetPart, "/", 2)[0]
			target, _ = strconv.Atoi(targetText)
		}
		addr := ""
		if i := strings.LastIndex(hostPart, ":"); i >= 0 {
			addr = hostPart[:i]
		}
		out = append(out, port{Port: n, TargetPort: target, Protocol: proto, Address: addr})
	}
	return out
}
func (h *Handler) detail(ctx context.Context, id string) (any, error) {
	parts := strings.SplitN(id, ":", 3)
	if len(parts) < 2 {
		return nil, fmt.Errorf("ID service tidak dikenal")
	}
	switch parts[0] {
	case "systemd":
		scope, unit := "system", parts[1]
		if len(parts) == 3 {
			scope, unit = parts[1], parts[2]
		}
		args := []string{"show", "--no-pager", "--property=Id,Description,ActiveState,SubState,MainPID,ExecMainStartTimestamp,FragmentPath,MemoryCurrent,CPUUsageNSec", unit}
		out, e := runSystemctl(ctx, scope, 8*time.Second, args...)
		if e != nil {
			return nil, e
		}
		return parseProperties(out), nil
	case "docker":
		return dockerDetail(ctx, parts[1])

	case "pm2":
		out, e := run(ctx, 8*time.Second, "pm2", "describe", parts[1])
		return map[string]any{"output": out}, e
	case "nginx":
		raw, path, err := nginxConfig(ctx)
		if err != nil && len(raw) == 0 {
			return nil, err
		}
		sites := parseNginxSites(raw)
		access, errorLog := "/var/log/nginx/access.log", "/var/log/nginx/error.log"
		if len(sites) > 0 {
			access = sites[0].AccessLog
			errorLog = sites[0].ErrorLog
		}
		if id == "nginx:server" {
			return map[string]any{"configPath": path, "sites": len(sites), "accessLog": access, "errorLog": errorLog, "errors": []string{}}, nil
		}
		site, _, err := nginxSiteForID(ctx, id)
		if err != nil {
			return nil, err
		}
		detail := map[string]any{"name": strings.TrimPrefix(strings.SplitN(strings.TrimPrefix(id, "nginx:site:"), "@", 2)[0], ""), "listen": site.Listen, "serverNames": site.Names, "accessLog": site.AccessLog, "errorLog": site.ErrorLog}
		if site.Root != "" {
			detail["root"] = site.Root
		}
		if site.ProxyPass != "" {
			detail["proxyPass"] = site.ProxyPass
		}
		if site.Certificate != "" {
			detail["certificate"] = site.Certificate
		}
		return detail, nil
	}
	return nil, fmt.Errorf("service not found")
}
func parseProperties(out string) map[string]string {
	m := map[string]string{}
	for _, line := range strings.Split(out, "\n") {
		k, v, ok := strings.Cut(line, "=")
		if ok {
			m[k] = v
		}
	}
	return m
}

var dockerPortRE = regexp.MustCompile(`(\d+)/(tcp|udp)`)

func (h *Handler) ports(ctx context.Context) (any, error) {
	if !available("ss") {
		return map[string]any{"available": false, "error": "ss tidak tersedia", "ports": []any{}, "conflicts": []int{}}, nil
	}
	out, err := run(ctx, 8*time.Second, "ss", "-tulpnH")
	if err != nil {
		return nil, err
	}
	services := []service{}
	if snapshot, err := h.overview(ctx, false); err == nil {
		if data, ok := snapshot.(map[string]any); ok {
			services, _ = data["services"].([]service)
		}
	}
	type listening struct {
		Protocol    string `json:"protocol"`
		Address     string `json:"address"`
		Port        int    `json:"port"`
		Process     string `json:"process,omitempty"`
		PID         int    `json:"pid,omitempty"`
		Exposure    string `json:"exposure"`
		Service     string `json:"service,omitempty"`
		ServiceName string `json:"serviceName,omitempty"`
	}
	list := []listening{}
	counts := map[int]int{}
	sc := bufio.NewScanner(strings.NewReader(out))
	for sc.Scan() {
		f := strings.Fields(sc.Text())
		if len(f) < 5 {
			continue
		}
		proto := f[0]
		addr := f[4]
		host, ps, splitErr := net.SplitHostPort(addr)
		if splitErr != nil {
			host, ps, _ = strings.Cut(addr, ":")
		}
		n, e := strconv.Atoi(strings.Trim(ps, "[]"))
		if e != nil {
			continue
		}
		proc := ""
		pid := 0
		if len(f) > 6 {
			proc = f[len(f)-1]
			if i := strings.Index(proc, "pid="); i >= 0 {
				pid, _ = strconv.Atoi(strings.Split(proc[i+4:], ",")[0])
			}
		}
		exposure := "public"
		if host == "127.0.0.1" || host == "::1" || host == "localhost" {
			exposure = "local"
		}
		entry := listening{Protocol: proto, Address: host, Port: n, Process: proc, PID: pid, Exposure: exposure}
		for _, svc := range services {
			matched := pid > 0 && svc.PID == pid
			for _, svcPort := range svc.Ports {
				if svcPort.Port == n {
					matched = true
				}
			}
			if matched {
				entry.Service = svc.ID
				entry.ServiceName = svc.Name
				break
			}
		}
		list = append(list, entry)
		counts[n]++
	}
	conflicts := []int{}
	for n, c := range counts {
		if c > 1 {
			conflicts = append(conflicts, n)
		}
	}
	sort.Ints(conflicts)
	return map[string]any{"available": true, "ports": list, "conflicts": conflicts}, nil
}
func (h *Handler) logs(ctx context.Context, id string, lines int, since, until string) (any, error) {
	if id == "" {
		return nil, fmt.Errorf("Parameter id wajib")
	}
	var out string
	var err error
	parts := strings.SplitN(id, ":", 3)
	switch parts[0] {
	case "systemd":
		scope, unit := "system", parts[1]
		if len(parts) == 3 {
			scope, unit = parts[1], parts[2]
		}
		args := []string{"--no-pager", "-o", "short-iso", "-n", strconv.Itoa(lines)}
		args = append(args, "-u", unit)
		if since != "" {
			args = append(args, "--since", since)
		}
		if until != "" {
			args = append(args, "--until", until)
		}
		out, err = runWithEnv(ctx, 15*time.Second, systemdScopeEnv(scope), "journalctl", append(systemdScopeArgs(scope), args...)...)
	case "docker":
		returnLines, err := dockerLogs(ctx, parts[1], lines, since, until)
		if err != nil {
			return nil, err
		}
		return map[string]any{"id": id, "lines": returnLines, "warnings": []string{}}, nil

	case "pm2":
		out, err = run(ctx, 15*time.Second, "pm2", "logs", parts[1], "--nostream", "--raw", "--lines", strconv.Itoa(lines))
	case "nginx":
		path := "/var/log/nginx/error.log"
		if strings.HasPrefix(id, "nginx:site:") {
			if site, _, e := nginxSiteForID(ctx, id); e == nil {
				path = site.AccessLog
			}
		} else if raw, _, e := nginxConfig(ctx); e == nil {
			sites := parseNginxSites(raw)
			if len(sites) > 0 {
				path = sites[0].ErrorLog
			}
		}
		out, err = tailFile(path, lines)
	case "file":
		out, err = tailFile(strings.TrimPrefix(id, "file:"), lines)
	default:
		return nil, fmt.Errorf("ID log tidak dikenal")
	}
	if err != nil {
		return nil, err
	}
	result := []logLine{}
	for _, line := range strings.Split(strings.TrimRight(out, "\n"), "\n") {
		if line == "" {
			continue
		}
		level := "info"
		lower := strings.ToLower(line)
		if strings.Contains(lower, "error") || strings.Contains(lower, "fatal") || strings.Contains(lower, "failed") {
			level = "error"
		} else if strings.Contains(lower, "warn") {
			level = "warn"
		}
		timestamp := ""
		if fields := strings.Fields(line); len(fields) > 0 {
			if parsed, e := time.Parse(time.RFC3339, fields[0]); e == nil {
				timestamp = parsed.UTC().Format(time.RFC3339Nano)
			}
		}
		result = append(result, logLine{T: timestamp, Text: line, Level: level, Service: id})
	}
	return map[string]any{"id": id, "lines": result, "warnings": []string{}}, nil
}
func tailFile(path string, n int) (string, error) {
	f, e := os.Open(path)
	if e != nil {
		return "", e
	}
	defer f.Close()
	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 4096), 1024*1024)
	buf := []string{}
	for scanner.Scan() {
		buf = append(buf, scanner.Text())
		if len(buf) > n {
			buf = buf[1:]
		}
	}
	return strings.Join(buf, "\n"), scanner.Err()
}

func (h *Handler) pref(key string, fallback any) any {
	if h.db == nil {
		return fallback
	}
	var raw string
	if e := h.db.QueryRow(`SELECT value FROM workspace_prefs WHERE key=?`, key).Scan(&raw); e != nil {
		return fallback
	}
	var v any
	if json.Unmarshal([]byte(raw), &v) != nil {
		return fallback
	}
	return v
}
func (h *Handler) setPref(key string, v any) error {
	if h.db == nil {
		return fmt.Errorf("SQLite preferences unavailable")
	}
	b, _ := json.Marshal(v)
	_, e := h.db.Exec(`INSERT INTO workspace_prefs(key,value,updated_at) VALUES(?,?,?) ON CONFLICT(key) DO UPDATE SET value=excluded.value,updated_at=excluded.updated_at`, key, string(b), time.Now().UTC().Format(time.RFC3339Nano))
	return e
}
func (h *Handler) logFiles(w http.ResponseWriter, r *http.Request) (any, error) {
	key := "server-log-files"
	if r.Method == http.MethodGet {
		v := h.pref(key, []any{})
		return map[string]any{"files": v}, nil
	}
	var body struct {
		Files []struct {
			Path  string `json:"path"`
			Label string `json:"label"`
		} `json:"files"`
	}
	if json.NewDecoder(http.MaxBytesReader(w, r.Body, 64*1024)).Decode(&body) != nil || len(body.Files) > 100 {
		return nil, fmt.Errorf("invalid log file list")
	}
	out := []map[string]string{}
	seen := map[string]bool{}
	for _, f := range body.Files {
		p := filepath.Clean(f.Path)
		if !filepath.IsAbs(p) || seen[p] {
			continue
		}
		if _, e := os.Stat(p); e != nil {
			continue
		}
		seen[p] = true
		item := map[string]string{"path": p}
		if strings.TrimSpace(f.Label) != "" {
			item["label"] = strings.TrimSpace(f.Label)[:min(120, len(strings.TrimSpace(f.Label)))]
		}
		out = append(out, item)
	}
	if err := h.setPref(key, out); err != nil {
		return nil, err
	}
	return map[string]any{"files": out}, nil
}
func (h *Handler) stream(w http.ResponseWriter, r *http.Request) {
	ids := r.URL.Query()["id"]
	if len(ids) == 0 || len(ids) > 6 {
		write(w, 400, map[string]any{"error": "Parameter id wajib; maksimal 6 service"})
		return
	}
	h.mu.Lock()
	if h.streams >= 6 {
		h.mu.Unlock()
		write(w, 429, map[string]any{"error": "Terlalu banyak stream log yang aktif"})
		return
	}
	h.streams++
	h.mu.Unlock()
	defer func() { h.mu.Lock(); h.streams--; h.mu.Unlock() }()
	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming unsupported", 500)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")
	send := func(event string, v any) bool {
		b, e := json.Marshal(v)
		if e != nil {
			return false
		}
		if _, e = fmt.Fprintf(w, "event: %s\ndata: %s\n\n", event, b); e != nil {
			return false
		}
		flusher.Flush()
		return true
	}
	if !send("ready", map[string]any{"ids": ids}) {
		return
	}
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	previous := map[string][]logLine{}
	initialized := map[string]bool{}
	for {
		select {
		case <-r.Context().Done():
			return
		case <-ticker.C:
			for _, id := range ids {
				data, err := h.logs(r.Context(), id, 100, "", "")
				if err != nil {
					send("source-error", map[string]any{"id": id, "error": err.Error()})
					continue
				}
				rows := data.(map[string]any)["lines"].([]logLine)
				if !initialized[id] {
					previous[id] = rows
					initialized[id] = true
					continue
				}
				overlap := 0
				maxOverlap := min(len(previous[id]), len(rows))
				for n := maxOverlap; n > 0; n-- {
					same := true
					for i := 0; i < n; i++ {
						a, b := previous[id][len(previous[id])-n+i], rows[i]
						if a.T != b.T || a.Text != b.Text {
							same = false
							break
						}
					}
					if same {
						overlap = n
						break
					}
				}
				fresh := rows[overlap:]
				previous[id] = rows
				if len(fresh) > 0 && !send("lines", map[string]any{"lines": fresh, "dropped": 0}) {
					return
				}
			}
		}
	}
}
func (h *Handler) schedule(ctx context.Context) (any, error) { return getSchedule(ctx) }

var virtualFilesystem = regexp.MustCompile(`^(tmpfs|devtmpfs|devpts|proc|sysfs|cgroup2?|efivarfs|securityfs|debugfs|tracefs|configfs|fusectl|pstore|bpf|mqueue|hugetlbfs|autofs|binfmt_misc|ramfs|squashfs|overlay|nsfs|rpc_pipefs|fuse.*)$`)

func parseDf(text, inodes string) []map[string]any {
	inodeByMount := map[string]map[string]uint64{}
	sc := bufio.NewScanner(strings.NewReader(inodes))
	first := true
	for sc.Scan() {
		if first {
			first = false
			continue
		}
		f := strings.Fields(sc.Text())
		if len(f) >= 6 {
			total, _ := strconv.ParseUint(f[1], 10, 64)
			used, _ := strconv.ParseUint(f[2], 10, 64)
			inodeByMount[strings.Join(f[5:], " ")] = map[string]uint64{"total": total, "used": used}
		}
	}
	byDevice := map[string]map[string]any{}
	sc = bufio.NewScanner(strings.NewReader(text))
	first = true
	for sc.Scan() {
		if first {
			first = false
			continue
		}
		f := strings.Fields(sc.Text())
		if len(f) < 7 {
			continue
		}
		device, fsType := f[0], f[1]
		if virtualFilesystem.MatchString(fsType) || device == "none" || (!strings.HasPrefix(device, "/") && !strings.Contains(device, ":")) {
			continue
		}
		total, _ := strconv.ParseUint(f[2], 10, 64)
		used, _ := strconv.ParseUint(f[3], 10, 64)
		avail, _ := strconv.ParseUint(f[4], 10, 64)
		mount := strings.Join(f[6:], " ")
		if existing := byDevice[device]; existing != nil {
			existing["mounts"] = append(existing["mounts"].([]string), mount)
			continue
		}
		item := map[string]any{"device": device, "type": fsType, "totalBytes": total, "usedBytes": used, "availableBytes": avail, "mounts": []string{mount}}
		if inode := inodeByMount[mount]; inode != nil && inode["total"] > 0 {
			item["inodesTotal"] = inode["total"]
			item["inodesUsed"] = inode["used"]
		}
		byDevice[device] = item
	}
	out := make([]map[string]any, 0, len(byDevice))
	for _, item := range byDevice {
		out = append(out, item)
	}
	sort.Slice(out, func(i, j int) bool {
		mi := out[i]["mounts"].([]string)
		mj := out[j]["mounts"].([]string)
		if contains(mi, "/") {
			return true
		}
		if contains(mj, "/") {
			return false
		}
		ti := max(uint64(1), out[i]["totalBytes"].(uint64))
		tj := max(uint64(1), out[j]["totalBytes"].(uint64))
		return float64(out[i]["usedBytes"].(uint64))/float64(ti) > float64(out[j]["usedBytes"].(uint64))/float64(tj)
	})
	return out
}
func (h *Handler) disk(ctx context.Context) (any, error) {
	space, err := run(ctx, 8*time.Second, "df", "-PT", "-B1")
	if err != nil && strings.TrimSpace(space) == "" {
		return nil, err
	}
	inodes, _ := run(ctx, 8*time.Second, "df", "-Pi")
	filesystems := parseDf(space, inodes)
	var docker any
	if disk, err := dockerSystemDisk(ctx); err == nil {
		docker = disk
	}
	return map[string]any{"filesystems": filesystems, "docker": docker}, nil
}

func dockerPrunePreview(ctx context.Context) (map[string]any, error) {
	return dockerPrunePreviewAPI(ctx)
}

func parseDockerDisk(raw string) map[string]any {
	result := map[string]map[string]uint64{}
	sc := bufio.NewScanner(strings.NewReader(raw))
	for sc.Scan() {
		var item struct {
			Type        string `json:"Type"`
			TotalCount  string `json:"TotalCount"`
			Active      string `json:"Active"`
			Size        string `json:"Size"`
			Reclaimable string `json:"Reclaimable"`
		}
		if json.Unmarshal(sc.Bytes(), &item) != nil {
			continue
		}
		count, _ := strconv.ParseUint(strings.TrimSpace(item.TotalCount), 10, 64)
		active, _ := strconv.ParseUint(strings.TrimSpace(item.Active), 10, 64)
		size := parseHumanBytes(item.Size)
		reclaimText := ""
		if fields := strings.Fields(item.Reclaimable); len(fields) > 0 {
			reclaimText = fields[0]
		}
		reclaim := parseHumanBytes(reclaimText)
		result[strings.ToLower(item.Type)] = map[string]uint64{"count": count, "active": active, "unusedCount": count - active, "bytes": size, "reclaimableBytes": reclaim}
	}
	get := func(keys ...string) map[string]uint64 {
		for _, key := range keys {
			if v := result[key]; v != nil {
				return v
			}
		}
		return map[string]uint64{"count": 0, "bytes": 0, "reclaimableBytes": 0}
	}
	return map[string]any{"images": get("images"), "containers": get("containers"), "volumes": get("local volumes", "volumes"), "buildCache": get("build cache", "buildcache")}
}
func parseHumanBytes(raw string) uint64 {
	raw = strings.TrimSpace(strings.TrimSuffix(raw, " ("))
	if raw == "" {
		return 0
	}
	units := []struct {
		name string
		mult float64
	}{{"TiB", 1099511627776}, {"GiB", 1073741824}, {"MiB", 1048576}, {"KiB", 1024}, {"TB", 1e12}, {"GB", 1e9}, {"MB", 1e6}, {"KB", 1000}, {"B", 1}}
	for _, unit := range units {
		if strings.HasSuffix(raw, unit.name) {
			n, _ := strconv.ParseFloat(strings.TrimSpace(strings.TrimSuffix(raw, unit.name)), 64)
			if n > 0 {
				return uint64(n * unit.mult)
			}
		}
	}
	return 0
}
func largestFolders(ctx context.Context, path string) (any, error) {
	if path == "" {
		path = "/"
	}
	abs, e := filepath.Abs(path)
	if e != nil {
		return nil, e
	}
	info, e := os.Stat(abs)
	if e != nil || !info.IsDir() {
		return nil, fmt.Errorf("directory not found")
	}
	runCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(runCtx, "du", "-x", "-B1", "--max-depth=1", abs)
	var stdout, stderr strings.Builder
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	runErr := cmd.Run()
	if errors.Is(runCtx.Err(), context.DeadlineExceeded) {
		return nil, fmt.Errorf("du timed out")
	}
	if runErr != nil && stdout.Len() == 0 {
		return nil, fmt.Errorf("du: %s", strings.TrimSpace(stderr.String()))
	}
	folders := []map[string]any{}
	var total uint64
	sc := bufio.NewScanner(strings.NewReader(stdout.String()))
	for sc.Scan() {
		f := strings.Fields(sc.Text())
		if len(f) < 2 {
			continue
		}
		n, _ := strconv.ParseUint(f[0], 10, 64)
		if filepath.Clean(f[1]) == abs {
			total = n
			continue
		}
		folders = append(folders, map[string]any{"path": f[1], "bytes": n})
	}
	sort.Slice(folders, func(i, j int) bool { return folders[i]["bytes"].(uint64) > folders[j]["bytes"].(uint64) })
	if len(folders) > 20 {
		folders = folders[:20]
	}
	skipped := strings.Count(stderr.String(), "Permission denied")
	return map[string]any{"path": abs, "totalBytes": total, "folders": folders, "skipped": skipped}, nil
}

func firewall(ctx context.Context, rules bool) (any, error) {
	installed := []string{}
	for _, entry := range []struct{ tool, bin string }{{"ufw", "ufw"}, {"firewalld", "firewall-cmd"}, {"nftables", "nft"}, {"iptables", "iptables"}} {
		if available(entry.bin) {
			installed = append(installed, entry.tool)
		}
	}
	result := map[string]any{"installed": installed, "read": false, "needsSudo": os.Getuid() != 0}
	if len(installed) > 0 {
		result["tool"] = installed[0]
	}
	if available("systemctl") {
		units := map[string]string{"ufw": "ufw.service", "firewalld": "firewalld.service", "nftables": "nftables.service", "iptables": "iptables.service"}
		known, active := false, false
		for _, name := range installed {
			if unit := units[name]; unit != "" {
				out, _ := run(ctx, 3*time.Second, "systemctl", "is-active", unit)
				state := strings.TrimSpace(out)
				if state == "active" {
					known, active = true, true
					break
				}
				if state == "inactive" || state == "failed" {
					known = true
				}
			}
		}
		if known {
			result["serviceActive"] = active
		}
	}
	if rules && os.Getuid() != 0 {
		return result, nil
	}
	if len(installed) == 0 {
		return result, nil
	}
	tool := installed[0]
	command, args := map[string]string{"ufw": "ufw", "firewalld": "firewall-cmd", "nftables": "nft", "iptables": "iptables"}[tool], []string{}
	switch tool {
	case "ufw":
		args = []string{"status", "verbose"}
	case "firewalld":
		args = []string{"--state"}
	case "nftables":
		args = []string{"list", "ruleset"}
	case "iptables":
		args = []string{"-S"}
	}
	out, err := run(ctx, 5*time.Second, command, args...)
	if err != nil {
		result["error"] = err.Error()
		result["needsSudo"] = os.Getuid() != 0
		return result, nil
	}
	result["read"] = true
	if tool == "ufw" {
		result["active"] = strings.Contains(out, "Status: active")
		if m := regexp.MustCompile(`(?m)^Default:\s*(.+)$`).FindStringSubmatch(out); len(m) > 1 {
			result["defaults"] = strings.TrimSpace(m[1])
		}
		if rules {
			parsed := []map[string]any{}
			sc := bufio.NewScanner(strings.NewReader(out))
			for sc.Scan() {
				line := strings.TrimSpace(sc.Text())
				if line == "" || strings.HasPrefix(line, "To") || strings.HasPrefix(line, "--") {
					continue
				}
				parts := regexp.MustCompile(`\s{2,}`).Split(line, 3)
				if len(parts) >= 3 {
					parsed = append(parsed, map[string]any{"to": strings.TrimSpace(parts[0]), "action": strings.TrimSpace(parts[1]), "from": strings.TrimSpace(parts[2]), "v6": strings.Contains(line, "(v6)")})
				}
			}
			result["rules"] = parsed
		}
	} else if tool == "firewalld" {
		result["active"] = strings.TrimSpace(out) == "running"
	} else {
		result["raw"] = truncateText(strings.TrimSpace(out), 60000)
		result["active"] = strings.TrimSpace(out) != ""
	}
	return result, nil
}

func certificates(ctx context.Context) (any, error) {
	type certSource struct {
		source string
		sites  []string
	}
	paths := map[string]certSource{}
	if available("nginx") {
		raw, _, _ := nginxConfig(ctx)
		for _, site := range parseNginxSites(raw) {
			if site.Certificate != "" {
				entry := paths[site.Certificate]
				if entry.source == "" {
					entry.source = "nginx"
				}
				entry.sites = append(entry.sites, site.Names...)
				paths[site.Certificate] = entry
			}
		}
	}
	_ = filepath.WalkDir("/etc/letsencrypt/live", func(path string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() && d.Name() == "fullchain.pem" {
			if _, ok := paths[path]; !ok {
				paths[path] = certSource{source: "letsencrypt", sites: []string{}}
			}
		}
		return nil
	})
	certs := []map[string]any{}
	for path, entry := range paths {
		raw, err := run(ctx, 5*time.Second, "openssl", "x509", "-in", path, "-noout", "-subject", "-issuer", "-startdate", "-enddate", "-ext", "subjectAltName")
		item := map[string]any{"path": path, "source": entry.source, "sites": entry.sites, "names": []string{}}
		if err != nil {
			item["error"] = err.Error()
		} else {
			for _, line := range strings.Split(raw, "\n") {
				switch {
				case strings.HasPrefix(line, "subject="):
					item["subject"] = strings.TrimPrefix(line, "subject=")
				case strings.HasPrefix(line, "issuer="):
					item["issuer"] = strings.TrimPrefix(line, "issuer=")
				case strings.HasPrefix(line, "notBefore="):
					item["validFrom"] = strings.TrimPrefix(line, "notBefore=")
				case strings.HasPrefix(line, "notAfter="):
					valid := strings.TrimPrefix(line, "notAfter=")
					item["validTo"] = valid
					if date, e := time.Parse("Jan 2 15:04:05 2006 MST", valid); e == nil {
						item["daysLeft"] = int(time.Until(date).Hours() / 24)
					}
				case strings.Contains(line, "DNS:"):
					names := []string{}
					for _, part := range strings.Split(line, ",") {
						name := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(part), "DNS:"))
						if name != "" {
							names = append(names, name)
						}
					}
					item["names"] = names
				}
			}
		}
		certs = append(certs, item)
	}
	sort.Slice(certs, func(i, j int) bool { return certs[i]["path"].(string) < certs[j]["path"].(string) })
	_, letsencryptErr := os.Stat("/etc/letsencrypt/live")
	return map[string]any{"certificates": certs, "letsencryptReadable": letsencryptErr == nil}, nil
}

type processSample struct {
	ticks uint64
	at    time.Time
	start uint64
}

var processSamples = struct {
	sync.Mutex
	items map[int]processSample
}{items: map[int]processSample{}}
var blockedProcessNames = regexp.MustCompile(`^(systemd|systemd-.+|init|kthreadd|dbus-daemon|dbus-broker|dbus-broker-lau)$`)
var criticalProcessNames = regexp.MustCompile(`^(sshd|sshd-session|Xorg|Xwayland|gnome-shell|kwin_.*|plasmashell|sddm|gdm|gdm-.+|lightdm|dockerd|containerd|containerd-shim.*|postgres|postmaster|mysqld|mariadbd|mongod|redis-server|nginx|NetworkManager|wpa_supplicant|pipewire|wireplumber|pulseaudio)$`)
var dockerScopePattern = regexp.MustCompile(`^docker-([0-9a-f]{12,64})\.scope$`)
var dockerPathPattern = regexp.MustCompile(`/docker/([0-9a-f]{12,64})$`)
var passwdUsers = struct {
	sync.Once
	items map[int]string
}{}

func processUser(uid int) string {
	passwdUsers.Do(func() {
		passwdUsers.items = map[int]string{}
		raw, err := os.ReadFile("/etc/passwd")
		if err != nil {
			return
		}
		for _, line := range strings.Split(string(raw), "\n") {
			f := strings.Split(line, ":")
			if len(f) > 2 {
				if id, e := strconv.Atoi(f[2]); e == nil {
					passwdUsers.items[id] = f[0]
				}
			}
		}
	})
	if name := passwdUsers.items[uid]; name != "" {
		return name
	}
	return strconv.Itoa(uid)
}

func readProcess(pid int) (map[string]any, error) {
	raw, e := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if e != nil {
		return nil, e
	}
	text := string(raw)
	end := strings.LastIndex(text, ")")
	if end < 0 {
		return nil, fmt.Errorf("invalid proc stat")
	}
	fields := strings.Fields(text[end+1:])
	if len(fields) < 22 {
		return nil, fmt.Errorf("short proc stat")
	}
	ppid, _ := strconv.Atoi(fields[1])
	flags, _ := strconv.ParseUint(fields[6], 10, 64)
	userTicks, _ := strconv.ParseUint(fields[11], 10, 64)
	systemTicks, _ := strconv.ParseUint(fields[12], 10, 64)
	ticks := userTicks + systemTicks
	start, _ := strconv.ParseUint(fields[19], 10, 64)
	rssPages, _ := strconv.ParseUint(fields[21], 10, 64)
	name := strings.Trim(text[strings.Index(text, "(")+1:end], " ")
	state := fields[0]
	uid := 0
	if status, e := os.ReadFile(fmt.Sprintf("/proc/%d/status", pid)); e == nil {
		for _, line := range strings.Split(string(status), "\n") {
			if strings.HasPrefix(line, "Uid:") {
				f := strings.Fields(line)
				if len(f) > 1 {
					uid, _ = strconv.Atoi(f[1])
				}
				break
			}
		}
	}
	cmdline, _ := os.ReadFile(fmt.Sprintf("/proc/%d/cmdline", pid))
	command := strings.TrimSpace(strings.ReplaceAll(string(cmdline), "\x00", " "))
	if command == "" {
		command = "[" + name + "]"
	}
	if len(command) > 600 {
		command = command[:597] + "…"
	}
	mem := rssPages * uint64(os.Getpagesize())
	if statm, e := os.ReadFile(fmt.Sprintf("/proc/%d/statm", pid)); e == nil {
		if f := strings.Fields(string(statm)); len(f) > 1 {
			pages, _ := strconv.ParseUint(f[1], 10, 64)
			mem = pages * uint64(os.Getpagesize())
		}
	}
	unit, containerID := "", ""
	if cgroup, e := os.ReadFile(fmt.Sprintf("/proc/%d/cgroup", pid)); e == nil {
		path := ""
		for _, line := range strings.Split(string(cgroup), "\n") {
			if strings.HasPrefix(line, "0::") {
				path = strings.TrimSpace(strings.TrimPrefix(line, "0::"))
				break
			}
		}
		last := ""
		if path != "" {
			last = filepath.Base(path)
		}
		if match := dockerScopePattern.FindStringSubmatch(last); len(match) == 2 {
			containerID = match[1][:12]
		} else if match := dockerPathPattern.FindStringSubmatch(path); len(match) == 2 {
			containerID = match[1][:12]
		} else if (strings.HasSuffix(last, ".service") || strings.HasSuffix(last, ".scope")) && last != "init.scope" {
			unit = last
		}
	}
	kernel := pid == 2 || ppid == 2 || (flags&0x00200000) != 0
	protected := ""
	switch {
	case pid <= 1:
		protected = "PID 1 tidak bisa dihentikan"
	case kernel:
		protected = "Thread kernel tidak bisa dihentikan dari console"
	case pid == os.Getpid():
		protected = "Toolsmith tidak bisa menghentikan dirinya sendiri dari console"
	case blockedProcessNames.MatchString(name):
		protected = "Proses inti sistem tidak bisa dihentikan dari console"
	}
	now := time.Now()
	var cpu *float64
	processSamples.Lock()
	if previous, ok := processSamples.items[pid]; ok && previous.start == start && now.After(previous.at) {
		pct := float64(0)
		if ticks >= previous.ticks {
			pct = float64(ticks-previous.ticks) / 100 / now.Sub(previous.at).Seconds() * 100
		}
		cpu = &pct
	}
	processSamples.items[pid] = processSample{ticks: ticks, at: now, start: start}
	processSamples.Unlock()
	result := map[string]any{"pid": pid, "ppid": ppid, "name": name, "command": command, "uid": uid, "user": strconv.Itoa(uid), "state": state, "threads": mustInt(fields[17]), "memoryBytes": mem, "memoryPercent": float64(0), "startTicks": start, "kernel": kernel, "critical": criticalProcessNames.MatchString(name)}
	if unit != "" {
		result["unit"] = unit
	}
	if containerID != "" {
		result["containerId"] = containerID
	}
	if protected != "" {
		result["protectedReason"] = protected
	}
	if cpu != nil {
		result["cpuPercent"] = math.Round(*cpu*10) / 10
	}
	return result, nil
}
func mustInt(value string) int    { n, _ := strconv.Atoi(value); return n }
func listProcesses() (any, error) { return snapshotProcesses(true) }
func snapshotProcesses(initialSample bool) (any, error) {
	dirs, e := os.ReadDir("/proc")
	if e != nil {
		return nil, e
	}
	pids := []int{}
	for _, d := range dirs {
		if d.IsDir() {
			if pid, e := strconv.Atoi(d.Name()); e == nil && pid > 0 {
				pids = append(pids, pid)
			}
		}
	}
	total := uint64(0)
	if raw, e := os.ReadFile("/proc/meminfo"); e == nil {
		for _, line := range strings.Split(string(raw), "\n") {
			if strings.HasPrefix(line, "MemTotal:") {
				f := strings.Fields(line)
				if len(f) > 1 {
					n, _ := strconv.ParseUint(f[1], 10, 64)
					total = n * 1024
				}
				break
			}
		}
	}
	boot := bootTime()
	containers := map[string]string{}
	var dockerContainers []dockerContainer
	dockerConfigured := strings.TrimSpace(os.Getenv("DOCKER_HOST")) != ""
	if _, err := os.Stat("/var/run/docker.sock"); err == nil {
		dockerConfigured = true
	}
	if dockerConfigured && dockerJSON(context.Background(), "/containers/json?all=0", 3*time.Second, &dockerContainers) == nil {
		for _, c := range dockerContainers {
			name := shortID(c.ID)
			if len(c.Names) > 0 {
				name = strings.TrimPrefix(c.Names[0], "/")
			}
			containers[shortID(c.ID)] = name
		}
	}
	readAll := func() []map[string]any {
		out := []map[string]any{}
		for _, pid := range pids {
			p, e := readProcess(pid)
			if e != nil {
				continue
			}
			if id, ok := p["containerId"].(string); ok {
				if name := containers[id]; name != "" {
					p["container"] = name
				} else {
					p["container"] = id
				}
				delete(p, "containerId")
			}
			uid := p["uid"].(int)
			p["user"] = processUser(uid)
			mem := p["memoryBytes"].(uint64)
			if total > 0 {
				p["memoryPercent"] = math.Round(float64(mem)*100/float64(total)*10) / 10
			}
			start := p["startTicks"].(uint64)
			p["startedAt"] = boot.Add(time.Duration(start) * 10 * time.Millisecond).UTC().Format(time.RFC3339Nano)
			out = append(out, p)
		}
		return out
	}
	processSamples.Lock()
	hasSamples := len(processSamples.items) > 0
	processSamples.Unlock()
	processes := readAll()
	if initialSample && !hasSamples {
		time.Sleep(500 * time.Millisecond)
		processes = readAll()
	}
	alive := map[int]bool{}
	for _, p := range processes {
		alive[p["pid"].(int)] = true
	}
	processSamples.Lock()
	for pid := range processSamples.items {
		if !alive[pid] {
			delete(processSamples.items, pid)
		}
	}
	processSamples.Unlock()
	sort.Slice(processes, func(i, j int) bool { return processes[i]["pid"].(int) < processes[j]["pid"].(int) })
	return map[string]any{"supported": true, "processes": processes, "memoryTotalBytes": total, "cpuCount": runtime.NumCPU(), "canSignalOthers": os.Getuid() == 0, "selfUid": os.Getuid(), "takenAt": time.Now().UTC()}, nil
}

func bootTime() time.Time {
	raw, e := os.ReadFile("/proc/stat")
	if e == nil {
		for _, line := range strings.Split(string(raw), "\n") {
			if strings.HasPrefix(line, "btime ") {
				n, _ := strconv.ParseInt(strings.TrimSpace(strings.TrimPrefix(line, "btime ")), 10, 64)
				if n > 0 {
					return time.Unix(n, 0)
				}
			}
		}
	}
	return time.Now()
}
func (h *Handler) stopProcess(r *http.Request) (any, error) {
	if !h.actionSettings().Enabled {
		return nil, fmt.Errorf("Aksi server belum diizinkan untuk instance ini")
	}
	var b struct {
		PID        int    `json:"pid"`
		StartTicks uint64 `json:"startTicks"`
		Signal     string `json:"signal"`
		Confirm    string `json:"confirm"`
	}
	if json.NewDecoder(io.LimitReader(r.Body, 16*1024)).Decode(&b) != nil || b.PID <= 0 {
		return nil, fmt.Errorf("pid dan startTicks wajib diisi")
	}
	if b.Signal != "" && b.Signal != "TERM" && b.Signal != "KILL" {
		return nil, fmt.Errorf("Sinyal tidak valid")
	}
	p, e := readProcess(b.PID)
	if e != nil {
		return nil, fmt.Errorf("Proses itu sudah tidak ada")
	}
	if p["startTicks"].(uint64) != b.StartTicks {
		return nil, fmt.Errorf("Proses itu sudah tidak ada")
	}
	name := p["name"].(string)
	if reason, ok := p["protectedReason"].(string); ok && reason != "" {
		return nil, fmt.Errorf("%s", reason)
	}
	if p["critical"] == true && strings.TrimSpace(b.Confirm) != name {
		return nil, fmt.Errorf("Ketik %q untuk konfirmasi", name)
	}
	force := strings.EqualFold(b.Signal, "KILL")
	if uid := p["uid"].(int); uid != os.Getuid() && os.Getuid() != 0 {
		return nil, fmt.Errorf("Proses milik user lain membutuhkan privilege root")
	}
	actionKey := "process:" + strconv.Itoa(b.PID)
	if !h.beginAction(actionKey) {
		return nil, fmt.Errorf("Masih ada aksi lain yang berjalan untuk proses ini")
	}
	defer h.endAction(actionKey)
	if e := processutil.SignalPID(b.PID, force); e != nil {
		return nil, e
	}
	action := "terminate"
	wait := 3 * time.Second
	if force {
		action = "kill"
		wait = time.Second
	}
	deadline := time.Now().Add(wait)
	exited := false
	for time.Now().Before(deadline) {
		current, err := readProcess(b.PID)
		if err != nil || current["startTicks"] != b.StartTicks || current["state"] == "Z" {
			exited = true
			break
		}
		time.Sleep(150 * time.Millisecond)
	}
	record := h.recordAction("process:"+strconv.Itoa(b.PID), name, action, true, map[bool]string{true: "Proses berhenti", false: "Sinyal terkirim, proses masih berjalan"}[exited], time.Since(deadline.Add(-wait)).Milliseconds())
	return map[string]any{"record": record, "exited": exited}, nil
}

type actionSettings struct {
	Enabled        bool           `json:"enabled"`
	Protected      []string       `json:"protected"`
	SudoConfigured bool           `json:"sudoConfigured"`
	BuiltIn        map[string]any `json:"builtIn"`
}

func (h *Handler) actionSettings() actionSettings {
	raw := h.pref("server-actions", map[string]any{})
	b, _ := json.Marshal(raw)
	var s actionSettings
	_ = json.Unmarshal(b, &s)
	if s.Protected == nil {
		s.Protected = []string{}
	}
	s.BuiltIn = map[string]any{
		"protected": []any{map[string]string{"name": "docker", "match": "exact"}, map[string]string{"name": "containerd", "match": "exact"}, map[string]string{"name": "nginx", "match": "exact"}, map[string]string{"name": "postgres", "match": "contains"}, map[string]string{"name": "mysql", "match": "contains"}, map[string]string{"name": "mariadb", "match": "contains"}, map[string]string{"name": "mongo", "match": "contains"}, map[string]string{"name": "redis", "match": "contains"}, map[string]string{"name": "valkey", "match": "contains"}, map[string]string{"name": "elasticsearch", "match": "contains"}, map[string]string{"name": "clickhouse", "match": "contains"}, map[string]string{"name": "rabbitmq", "match": "contains"}, map[string]string{"name": "kafka", "match": "contains"}},
		"blocked": []any{map[string]string{"name": func() string {
			if unit := selfSystemdUnit(); unit != "" {
				return unit
			}
			return "toolsmith"
		}(), "match": "exact"}, map[string]string{"name": "dbus", "match": "exact"}, map[string]string{"name": "ssh", "match": "exact"}, map[string]string{"name": "sshd", "match": "exact"}, map[string]string{"name": "NetworkManager", "match": "exact"}, map[string]string{"name": "networking", "match": "exact"}, map[string]string{"name": "systemd-networkd", "match": "exact"}, map[string]string{"name": "wpa_supplicant", "match": "exact"}, map[string]string{"name": "gdm", "match": "exact"}, map[string]string{"name": "gdm3", "match": "exact"}, map[string]string{"name": "sddm", "match": "exact"}, map[string]string{"name": "lightdm", "match": "exact"}, map[string]string{"name": "display-manager", "match": "exact"}, map[string]string{"name": "polkit", "match": "exact"}, map[string]string{"name": "accounts-daemon", "match": "exact"}, map[string]string{"name": "user@<uid>", "match": "exact"}, map[string]string{"name": "systemd-*", "match": "prefix"}},
	}
	s.SudoConfigured = os.Getuid() == 0
	return s
}
func (h *Handler) recordAction(id, name, action string, ok bool, message string, duration int64) map[string]any {
	entry := map[string]any{"id": uuid.NewString(), "at": time.Now().UTC(), "actor": "Console", "serviceId": id, "serviceName": name, "action": action, "ok": ok, "message": truncateText(message, 600), "durationMs": duration}
	raw := h.pref("server-action-history", []any{})
	list, _ := raw.([]any)
	list = append([]any{entry}, list...)
	if len(list) > 100 {
		list = list[:100]
	}
	_ = h.setPref("server-action-history", list)
	return entry
}
func (h *Handler) actions(r *http.Request, route string) (any, int, error) {
	switch route {
	case "settings":
		settings := h.actionSettings()
		if r.Method == http.MethodGet {
			return settings, 200, nil
		}
		if r.Method != http.MethodPut {
			return nil, 405, fmt.Errorf("method not allowed")
		}
		var patch struct {
			Enabled   *bool     `json:"enabled"`
			Protected *[]string `json:"protected"`
		}
		if err := json.NewDecoder(r.Body).Decode(&patch); err != nil {
			return nil, 400, fmt.Errorf("invalid settings")
		}
		if patch.Enabled != nil {
			settings.Enabled = *patch.Enabled
		}
		if patch.Protected != nil {
			if len(*patch.Protected) > 100 {
				return nil, 400, fmt.Errorf("too many protected services")
			}
			settings.Protected = []string{}
			seen := map[string]bool{}
			for _, name := range *patch.Protected {
				name = strings.TrimSpace(name)
				if name != "" && len(name) <= 200 && !seen[name] {
					seen[name] = true
					settings.Protected = append(settings.Protected, name)
				}
			}
		}
		if err := h.setPref("server-actions", map[string]any{"enabled": settings.Enabled, "protected": settings.Protected}); err != nil {
			return nil, 500, err
		}
		return h.actionSettings(), 200, nil
	case "history":
		if r.Method != http.MethodGet {
			return nil, 405, fmt.Errorf("method not allowed")
		}
		return map[string]any{"history": h.pref("server-action-history", []any{})}, 200, nil
	case "available":
		if r.Method != http.MethodGet {
			return nil, 405, fmt.Errorf("method not allowed")
		}
		id := r.URL.Query().Get("id")
		parts := strings.SplitN(id, ":", 2)
		if len(parts) < 2 {
			return nil, 400, fmt.Errorf("invalid service id")
		}
		items, _, err := h.collect(r.Context(), parts[0], true)
		if err != nil {
			return nil, 500, err
		}
		var svc *service
		for i := range items {
			if items[i].ID == id {
				svc = &items[i]
				break
			}
		}
		if svc == nil {
			return nil, 404, fmt.Errorf("Service tidak ditemukan")
		}
		blocked := blockedServiceReason(*svc)
		actions := []map[string]any{}
		if blocked == "" {
			for _, action := range availableActionNames(*svc) {
				critical := criticalService(*svc, h.actionSettings())
				typed := (action == "stop" || action == "restart" || action == "compose-restart") && critical
				danger := action == "stop" || action == "restart" || action == "compose-restart"
				sudo := (svc.Source == "systemd" && svc.Group == "system" || svc.Source == "nginx") && os.Getuid() != 0
				disabled := ""
				if !h.actionSettings().Enabled {
					disabled = "Aksi server belum diizinkan untuk instance ini"
				} else if sudo {
					disabled = "Password sudo belum diatur di Pengaturan, bagian Sudo"
				}
				entry := map[string]any{"action": action, "label": actionLabel(action), "danger": danger, "confirm": "simple", "sudo": sudo}
				if typed {
					entry["confirm"] = "typed"
				}
				if disabled != "" {
					entry["disabledReason"] = disabled
				}
				actions = append(actions, entry)
			}
		}
		result := map[string]any{"id": id, "name": svc.Name, "actions": actions}
		if blocked != "" {
			result["blockedReason"] = blocked
		}
		return result, 200, nil
	case "run":
		if r.Method != http.MethodPost {
			return nil, 405, fmt.Errorf("method not allowed")
		}
		var body struct {
			ID      string `json:"id"`
			Action  string `json:"action"`
			Confirm string `json:"confirm"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			return nil, 400, fmt.Errorf("invalid action")
		}
		if !h.actionSettings().Enabled {
			return nil, 403, fmt.Errorf("Aksi server belum diizinkan untuk instance ini. Aktifkan di Pengaturan.")
		}
		parts := strings.SplitN(body.ID, ":", 2)
		if len(parts) < 2 {
			return nil, 400, fmt.Errorf("invalid service id")
		}
		items, _, err := h.collect(r.Context(), parts[0], true)
		if err != nil {
			return nil, 500, err
		}
		var svc *service
		for i := range items {
			if items[i].ID == body.ID {
				svc = &items[i]
				break
			}
		}
		if svc == nil {
			return nil, 404, fmt.Errorf("Service tidak ditemukan")
		}
		if reason := blockedServiceReason(*svc); reason != "" {
			return nil, 403, fmt.Errorf("%s", reason)
		}
		allowed := false
		for _, action := range availableActionNames(*svc) {
			if action == body.Action {
				allowed = true
				break
			}
		}
		if !allowed {
			return nil, 400, fmt.Errorf("Aksi ini tidak tersedia untuk service ini")
		}

		if criticalService(*svc, h.actionSettings()) && body.Confirm != svc.Name {
			return nil, 400, fmt.Errorf("Ketik %q untuk konfirmasi", svc.Name)
		}
		if svc.Source == "systemd" && svc.Group == "system" && os.Getuid() != 0 {
			return nil, 409, fmt.Errorf("Aksi system service membutuhkan privilege root")
		}
		if svc.Source == "nginx" && os.Getuid() != 0 {
			return nil, 409, fmt.Errorf("Aksi Nginx membutuhkan privilege root")
		}
		cmd, args := "", []string{}
		switch svc.Source {
		case "systemd":
			cmd = "systemctl"
			unit := strings.TrimPrefix(body.ID, "systemd:"+svc.Group+":")
			args = []string{body.Action, unit}
		case "docker":
			started := time.Now()
			message := ""
			var runErr error
			if body.Action == "compose-restart" {
				message, runErr = dockerComposeRestart(r.Context(), svc.Group)
			} else {
				message, runErr = dockerAction(r.Context(), strings.TrimPrefix(body.ID, "docker:"), body.Action)
			}
			record := h.recordAction(svc.ID, svc.Name, body.Action, runErr == nil, func() string {
				if runErr != nil {
					return runErr.Error()
				}
				return message
			}(), time.Since(started).Milliseconds())
			return map[string]any{"record": record, "output": message}, 200, nil

		case "pm2":
			cmd = "pm2"
			args = []string{body.Action, strings.TrimPrefix(body.ID, "pm2:")}
		case "nginx":
			if body.Action != "nginx-test" && body.Action != "nginx-reload" {
				return nil, 400, fmt.Errorf("Aksi nginx tidak tersedia")
			}
			if !h.beginAction(svc.ID) {
				return nil, 409, fmt.Errorf("Masih ada aksi lain yang berjalan untuk service ini")
			}
			defer h.endAction(svc.ID)
			started := time.Now()
			testOutput, testErr := run(r.Context(), 15*time.Second, "nginx", nginxCommandArgs("-t")...)
			if testErr != nil {
				record := h.recordAction(svc.ID, svc.Name, body.Action, false, strings.TrimSpace(testOutput), time.Since(started).Milliseconds())
				return map[string]any{"record": record, "output": testOutput}, 200, nil
			}
			output := testOutput
			var runErr error
			if body.Action == "nginx-reload" {
				output, runErr = run(r.Context(), 45*time.Second, "systemctl", "reload", "nginx.service")
				output = strings.TrimSpace(testOutput + "\n" + output)
			}
			record := h.recordAction(svc.ID, svc.Name, body.Action, runErr == nil, strings.TrimSpace(output), time.Since(started).Milliseconds())
			return map[string]any{"record": record, "output": output}, 200, nil
		}
		if cmd == "" || !map[string]bool{"start": true, "stop": true, "restart": true, "reload": true, "nginx-test": true, "nginx-reload": true, "compose-restart": true}[body.Action] {
			return nil, 400, fmt.Errorf("Aksi tidak tersedia")
		}
		if !h.beginAction(svc.ID) {
			return nil, 409, fmt.Errorf("Masih ada aksi lain yang berjalan untuk service ini")
		}
		defer h.endAction(svc.ID)
		started := time.Now()
		var output string
		var runErr error
		if svc.Source == "systemd" {
			output, runErr = runSystemctl(r.Context(), svc.Group, 45*time.Second, args...)
		} else {
			output, runErr = run(r.Context(), 45*time.Second, cmd, args...)
		}
		record := h.recordAction(svc.ID, svc.Name, body.Action, runErr == nil, strings.TrimSpace(output), time.Since(started).Milliseconds())
		return map[string]any{"record": record, "output": output}, 200, nil
	case "docker-prune":
		if r.Method == http.MethodGet {
			preview, err := dockerPrunePreview(r.Context())
			return preview, 200, err
		}
		if r.Method != http.MethodPost {
			return nil, 405, fmt.Errorf("method not allowed")
		}
		if !h.actionSettings().Enabled {
			return nil, 403, fmt.Errorf("Aksi server belum diizinkan")
		}
		if !h.beginAction("docker:system") {
			return nil, 409, fmt.Errorf("Pembersihan Docker masih berjalan")
		}
		defer h.endAction("docker:system")
		started := time.Now()
		output, runErr := dockerPruneAPI(r.Context())
		record := h.recordAction("docker:system", "Docker", "docker-prune", runErr == nil, output, time.Since(started).Milliseconds())
		return map[string]any{"record": record}, 200, nil
	}
	return nil, 404, fmt.Errorf("Not found")
}
func availableActionNames(s service) []string {
	running := s.Status == "running" || s.Status == "restarting"
	switch s.Source {
	case "docker", "systemd":
		if running {
			names := []string{"restart", "stop"}
			if s.Source == "docker" && s.Group != "" {
				names = append(names, "compose-restart")
			}
			return names
		}
		names := []string{"start"}
		if s.Source == "docker" && s.Group != "" {
			names = append(names, "compose-restart")
		}
		return names
	case "pm2":
		if running {
			return []string{"restart", "reload", "stop"}
		}
		return []string{"start"}
	case "nginx":
		if s.ID == "nginx:server" {
			return []string{"nginx-test", "nginx-reload"}
		}
	}
	return nil
}
func blockedServiceReason(s service) string {
	if s.Source != "systemd" {
		return ""
	}
	unit := s.Name
	if parts := strings.SplitN(s.ID, ":", 3); len(parts) == 3 {
		unit = parts[2]
	}
	if own := selfSystemdUnit(); own != "" && unit == own {
		return "Toolsmith tidak bisa menghentikan dirinya sendiri dari console"
	}
	patterns := []*regexp.Regexp{regexp.MustCompile(`^toolsmith(\.service)?$`), regexp.MustCompile(`^dbus(-broker)?(\.service)?$`), regexp.MustCompile(`^systemd-[a-z0-9-]+(\.service)?$`), regexp.MustCompile(`^(ssh|sshd)(\.service)?$`), regexp.MustCompile(`^(NetworkManager|networking|systemd-networkd|wpa_supplicant)(\.service)?$`), regexp.MustCompile(`^(gdm|gdm3|sddm|lightdm|display-manager)(\.service)?$`), regexp.MustCompile(`^(polkit|accounts-daemon|user@[0-9]+)(\.service)?$`)}
	for _, pattern := range patterns {
		if pattern.MatchString(unit) {
			if strings.HasPrefix(unit, "toolsmith") {
				return "Toolsmith tidak bisa menghentikan dirinya sendiri dari console"
			}
			return "Service inti sistem tidak bisa diubah dari console"
		}
	}
	return ""
}
func selfSystemdUnit() string {
	raw, err := os.ReadFile("/proc/self/cgroup")
	if err != nil {
		return ""
	}
	for _, line := range strings.Split(string(raw), "\n") {
		if strings.HasPrefix(line, "0::") {
			last := filepath.Base(strings.TrimSpace(strings.TrimPrefix(line, "0::")))
			if strings.HasSuffix(last, ".service") {
				return last
			}
		}
	}
	return ""
}
func (h *Handler) beginAction(id string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.inFlight[id] {
		return false
	}
	h.inFlight[id] = true
	return true
}
func (h *Handler) endAction(id string) { h.mu.Lock(); delete(h.inFlight, id); h.mu.Unlock() }
func criticalService(s service, settings actionSettings) bool {
	names := []string{s.Name}
	if strings.HasPrefix(s.ID, "systemd:") {
		parts := strings.SplitN(s.ID, ":", 3)
		if len(parts) == 3 {
			names = append(names, parts[2])
		}
	}
	for _, name := range names {
		if contains(settings.Protected, name) {
			return true
		}
		normalized := strings.TrimSuffix(name, ".service")
		if normalized == "docker" || normalized == "containerd" || normalized == "nginx" {
			return true
		}
		for _, part := range []string{"postgres", "mysql", "mariadb", "mongo", "redis", "valkey", "elasticsearch", "clickhouse", "rabbitmq", "kafka"} {
			if strings.Contains(strings.ToLower(name), part) {
				return true
			}
		}
	}
	return false
}

var accessPattern = regexp.MustCompile(`^(\S+) \S+ \S+ \[([^\]]+)\] "(\S+) (\S+)[^"]*" (\d{3}) (\d+|-)`)

func (h *Handler) nginxSummary(ctx context.Context, id string) (any, error) {
	if id == "" {
		return nil, fmt.Errorf("Parameter id wajib")
	}
	if strings.HasPrefix(id, "systemd:") || strings.HasPrefix(id, "docker:") || strings.HasPrefix(id, "pm2:") {
		return nil, fmt.Errorf("Service ini tidak punya access log nginx")
	}
	if id != "nginx:server" && !strings.HasPrefix(id, "nginx:site:") {
		return nil, fmt.Errorf("ID service tidak dikenal: %s", id)
	}
	if !available("nginx") {
		if strings.HasPrefix(id, "nginx:site:") {
			return nil, fmt.Errorf("Site nginx tidak ditemukan")
		}
		return nil, fmt.Errorf("Service ini tidak punya access log nginx")
	}
	config, configPath, configErr := nginxConfig(ctx)
	if configErr != nil && config == "" {
		return nil, configErr
	}
	path := nginxLogPath(nginxHTTPDirective(config, "access_log"), configPath, "/var/log/nginx/access.log")
	if strings.HasPrefix(id, "nginx:site:") {
		site, _, err := nginxSiteForID(ctx, id)
		if err != nil {
			return nil, err
		}
		path = nginxLogPath(site.AccessLog, configPath, path)
	} else if id != "nginx:server" {
		return nil, fmt.Errorf("ID service tidak dikenal")
	}
	raw, err := tailFile(path, 5000)
	if err != nil {
		return nil, err
	}
	lines := strings.Split(strings.TrimRight(raw, "\n"), "\n")
	status := map[string]int{"2xx": 0, "3xx": 0, "4xx": 0, "5xx": 0, "other": 0}
	paths, errors, ips := map[string]int{}, map[string]int{}, map[string]int{}
	requests, bytes := 0, 0
	var first, last string
	for _, line := range lines {
		m := accessPattern.FindStringSubmatch(line)
		if len(m) != 7 {
			continue
		}
		requests++
		if first == "" {
			first = m[2]
		}
		last = m[2]
		code, _ := strconv.Atoi(m[5])
		bucket := "other"
		if code >= 200 && code < 300 {
			bucket = "2xx"
		} else if code < 400 && code >= 300 {
			bucket = "3xx"
		} else if code < 500 && code >= 400 {
			bucket = "4xx"
		} else if code >= 500 && code < 600 {
			bucket = "5xx"
		}
		status[bucket]++
		path := strings.SplitN(m[4], "?", 2)[0]
		if len(path) > 200 {
			path = path[:200]
		}
		paths[path]++
		if code >= 400 {
			errors[fmt.Sprintf("%d %s", code, path)]++
		}
		ips[m[1]]++
		if m[6] != "-" {
			n, _ := strconv.Atoi(m[6])
			bytes += n
		}
	}
	topStrings := func(m map[string]int, n int) []map[string]any {
		keys := make([]string, 0, len(m))
		for k := range m {
			keys = append(keys, k)
		}
		sort.Slice(keys, func(i, j int) bool { return m[keys[i]] > m[keys[j]] })
		if len(keys) > n {
			keys = keys[:n]
		}
		out := []map[string]any{}
		for _, k := range keys {
			out = append(out, map[string]any{"path": k, "count": m[k]})
		}
		return out
	}
	return map[string]any{"file": path, "lines": len(lines), "from": first, "to": last, "requests": requests, "status": status, "topPaths": topStrings(paths, 10), "topErrorPaths": topErrorItems(errors, 10), "topIps": topIPItems(ips, 10), "bytes": bytes}, nil
}
func topIPItems(m map[string]int, n int) []map[string]any {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool { return m[keys[i]] > m[keys[j]] })
	if len(keys) > n {
		keys = keys[:n]
	}
	out := []map[string]any{}
	for _, key := range keys {
		out = append(out, map[string]any{"ip": key, "count": m[key]})
	}
	return out
}
func topErrorItems(m map[string]int, n int) []map[string]any {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool { return m[keys[i]] > m[keys[j]] })
	if len(keys) > n {
		keys = keys[:n]
	}
	out := []map[string]any{}
	for _, key := range keys {
		code, path, _ := strings.Cut(key, " ")
		status, _ := strconv.Atoi(code)
		out = append(out, map[string]any{"path": path, "status": status, "count": m[key]})
	}
	return out
}
func emptySummary(id string) map[string]any {
	return map[string]any{"file": "/var/log/nginx/access.log", "lines": 0, "requests": 0, "status": map[string]int{"2xx": 0, "3xx": 0, "4xx": 0, "5xx": 0, "other": 0}, "topPaths": []any{}, "topErrorPaths": []any{}, "topIps": []any{}, "bytes": 0, "id": id}
}
