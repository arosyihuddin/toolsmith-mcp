package httpserver

import (
	"crypto/subtle"
	"encoding/json"
	"net/http"
	"os"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/arosyihuddin/toolsmith-mcp/backend-go/internal/controlplane"
	"github.com/arosyihuddin/toolsmith-mcp/backend-go/internal/database"
	coremcp "github.com/arosyihuddin/toolsmith-mcp/backend-go/internal/mcp"
)

type dashboardEndpoint struct {
	store    *database.Store
	policy   *controlplane.Manager
	registry *coremcp.Registry
	token    string
}

func newDashboardEndpoint(store *database.Store, policy *controlplane.Manager, registry *coremcp.Registry, token string) http.Handler {
	return &dashboardEndpoint{store: store, policy: policy, registry: registry, token: strings.TrimSpace(token)}
}

func (h *dashboardEndpoint) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", http.MethodGet)
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if h.token == "" {
		http.Error(w, "API token is not configured", http.StatusServiceUnavailable)
		return
	}
	parts := strings.Fields(r.Header.Get("Authorization"))
	if len(parts) != 2 || !strings.EqualFold(parts[0], "Bearer") || len(parts[1]) != len(h.token) || subtle.ConstantTimeCompare([]byte(parts[1]), []byte(h.token)) != 1 {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}

	path := strings.TrimSuffix(r.URL.Path, "/")
	switch path {
	case "/api/projects":
		h.projects(w, r)
		return
	case "/api/logs":
		h.logs(w, r)
		return
	}

	tools := h.registry.List()
	riskCounts := map[string]int{}
	for _, tool := range tools {
		risk := tool.Risk
		if risk == "" {
			risk = h.registry.Risk(tool.Name)
		}
		riskCounts[risk]++
	}
	pending := 0
	if h.policy != nil {
		for _, approval := range h.policy.ListApprovals() {
			if approval.Status == "pending" {
				pending++
			}
		}
	}
	calls, err := h.store.CountToolCallsToday(r.Context())
	if err != nil {
		http.Error(w, "dashboard snapshot unavailable", http.StatusServiceUnavailable)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"host": map[string]any{
			"system":  dashboardSystemTelemetry(),
			"service": map[string]any{"transport": "http", "httpPort": os.Getenv("MCP_HTTP_PORT")},
		},
		"toolCount":      len(tools),
		"toolRiskCounts": riskCounts,
		"approvalCount":  pending,
		"toolCallsToday": calls,
	})
}

func dashboardSystemTelemetry() map[string]any {
	mem := map[string]uint64{}
	if data, err := os.ReadFile("/proc/meminfo"); err == nil {
		for _, line := range strings.Split(string(data), "\n") {
			f := strings.Fields(line)
			if len(f) >= 2 {
				if n, err := strconv.ParseUint(f[1], 10, 64); err == nil {
					mem[strings.TrimSuffix(f[0], ":")] = n * 1024
				}
			}
		}
	}
	total, available := mem["MemTotal"], mem["MemAvailable"]
	used := uint64(0)
	if total > available {
		used = total - available
	}
	var usage any
	if total > 0 {
		usage = float64(used) * 100 / float64(total)
	}
	cpu := map[string]any{"logical_cores": runtime.NumCPU()}
	if first, ok := readCPUTicks(); ok {
		time.Sleep(100 * time.Millisecond)
		if second, ok := readCPUTicks(); ok && second.total > first.total {
			busy := (second.total - second.idle) - (first.total - first.idle)
			totalDelta := second.total - first.total
			cpu["usage_percent"] = float64(busy) * 100 / float64(totalDelta)
		}
	}
	if load, err := os.ReadFile("/proc/loadavg"); err == nil {
		f := strings.Fields(string(load))
		if len(f) >= 3 {
			values := map[string]float64{}
			for i, key := range []string{"1m", "5m", "15m"} {
				values[key], _ = strconv.ParseFloat(f[i], 64)
			}
			cpu["load_average"] = values
		}
	}
	var osInfo = map[string]any{"platform": runtime.GOOS, "architecture": runtime.GOARCH}
	if host, err := os.Hostname(); err == nil {
		osInfo["hostname"] = host
	}
	if data, err := os.ReadFile("/etc/os-release"); err == nil {
		for _, line := range strings.Split(string(data), "\n") {
			if strings.HasPrefix(line, "PRETTY_NAME=") {
				osInfo["pretty_name"] = strings.Trim(strings.TrimPrefix(line, "PRETTY_NAME="), "\"")
				break
			}
		}
	}
	var uptime any
	if data, err := os.ReadFile("/proc/uptime"); err == nil {
		if fields := strings.Fields(string(data)); len(fields) > 0 {
			if seconds, err := strconv.ParseFloat(fields[0], 64); err == nil {
				uptime = seconds
			}
		}
	}
	desktop := map[string]any{"environment": os.Getenv("XDG_CURRENT_DESKTOP"), "display_server": os.Getenv("XDG_SESSION_TYPE")}
	return map[string]any{"os": osInfo, "desktop": desktop, "cpu": cpu, "memory": map[string]any{"used_bytes": used, "total_bytes": total, "usage_percent": usage}, "runtime": map[string]any{"go": runtime.Version()}, "uptime_seconds": uptime}
}

func (h *dashboardEndpoint) projects(w http.ResponseWriter, r *http.Request) {
	rows, err := h.store.DB().QueryContext(r.Context(), `SELECT p.id,p.name,p.root,p.summary,p.summary_updated_by,p.summary_updated_at,p.last_agent,p.last_active_at,p.created_at,p.updated_at,
	(SELECT count(*) FROM project_todos t WHERE t.project_id=p.id AND t.status IN ('pending','in_progress')),
	(SELECT count(*) FROM project_notes n WHERE n.project_id=p.id) FROM projects p ORDER BY COALESCE(p.last_active_at,p.updated_at) DESC`)
	if err != nil {
		http.Error(w, `{"error":"projects unavailable"}`, http.StatusServiceUnavailable)
		return
	}
	defer rows.Close()
	projects := []map[string]any{}
	for rows.Next() {
		var id, name, root, summary, created, updated string
		var summaryBy, summaryAt, lastAgent, lastActive *string
		var todos, notes int
		if err := rows.Scan(&id, &name, &root, &summary, &summaryBy, &summaryAt, &lastAgent, &lastActive, &created, &updated, &todos, &notes); err != nil {
			http.Error(w, `{"error":"projects unavailable"}`, http.StatusServiceUnavailable)
			return
		}
		projects = append(projects, map[string]any{"id": id, "name": name, "root": root, "summary": summary, "summaryUpdatedBy": summaryBy, "summaryUpdatedAt": summaryAt, "lastAgent": lastAgent, "lastActiveAt": lastActive, "createdAt": created, "updatedAt": updated, "openTodos": todos, "notes": notes})
	}
	if err := rows.Err(); err != nil {
		http.Error(w, `{"error":"projects unavailable"}`, http.StatusServiceUnavailable)
		return
	}
	writeDashboardJSON(w, map[string]any{"projects": projects})
}

func (h *dashboardEndpoint) logs(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	page, _ := strconv.Atoi(q.Get("page"))
	if page < 1 {
		page = 1
	}
	pageSize, _ := strconv.Atoi(q.Get("pageSize"))
	if pageSize < 1 {
		pageSize, _ = strconv.Atoi(q.Get("limit"))
	}
	if pageSize < 1 {
		pageSize = 50
	}
	if pageSize > 200 {
		pageSize = 200
	}
	status, query := strings.TrimSpace(q.Get("status")), strings.TrimSpace(q.Get("q"))
	where := []string{"1=1"}
	args := []any{}
	if status != "" && status != "all" {
		where = append(where, "status=?")
		args = append(args, status)
	}
	if query != "" {
		where = append(where, "(tool_name LIKE ? OR arguments LIKE ? OR result LIKE ? OR error LIKE ?)")
		like := "%" + query + "%"
		args = append(args, like, like, like, like)
	}
	clause := strings.Join(where, " AND ")
	var total int
	if err := h.store.DB().QueryRowContext(r.Context(), "SELECT count(*) FROM tool_call_logs WHERE "+clause, args...).Scan(&total); err != nil {
		http.Error(w, `{"error":"logs unavailable"}`, http.StatusServiceUnavailable)
		return
	}
	rows, err := h.store.DB().QueryContext(r.Context(), "SELECT id,timestamp,request_id,session_id,tool_name,status,approval,duration_ms,arguments,result,error FROM tool_call_logs WHERE "+clause+" ORDER BY timestamp DESC,id DESC LIMIT ? OFFSET ?", append(args, pageSize, (page-1)*pageSize)...)
	if err != nil {
		http.Error(w, `{"error":"logs unavailable"}`, http.StatusServiceUnavailable)
		return
	}
	defer rows.Close()
	logs := []map[string]any{}
	for rows.Next() {
		var id, ts, name, state string
		var requestID, sessionID, approval, duration, argsText, result, errorText any
		if err := rows.Scan(&id, &ts, &requestID, &sessionID, &name, &state, &approval, &duration, &argsText, &result, &errorText); err != nil {
			http.Error(w, `{"error":"logs unavailable"}`, http.StatusServiceUnavailable)
			return
		}
		logs = append(logs, map[string]any{"id": id, "timestamp": ts, "requestId": requestID, "sessionId": sessionID, "toolName": name, "status": state, "approval": approval, "durationMs": duration, "arguments": argsText, "result": result, "error": errorText})
	}
	if err := rows.Err(); err != nil {
		http.Error(w, `{"error":"logs unavailable"}`, http.StatusServiceUnavailable)
		return
	}
	pages := (total + pageSize - 1) / pageSize
	writeDashboardJSON(w, map[string]any{"logs": logs, "total": total, "page": page, "pageSize": pageSize, "pages": pages})
}

func writeDashboardJSON(w http.ResponseWriter, value any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	_ = json.NewEncoder(w).Encode(value)
}

type cpuTicks struct{ total, idle uint64 }

func readCPUTicks() (cpuTicks, bool) {
	data, err := os.ReadFile("/proc/stat")
	if err != nil {
		return cpuTicks{}, false
	}
	for _, line := range strings.Split(string(data), "\n") {
		if !strings.HasPrefix(line, "cpu ") {
			continue
		}
		fields := strings.Fields(line)[1:]
		var out cpuTicks
		for i, field := range fields {
			n, err := strconv.ParseUint(field, 10, 64)
			if err != nil {
				return cpuTicks{}, false
			}
			out.total += n
			if i == 3 || i == 4 {
				out.idle += n
			}
		}
		return out, true
	}
	return cpuTicks{}, false
}
