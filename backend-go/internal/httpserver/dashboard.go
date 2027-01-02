package httpserver

import (
	"crypto/subtle"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/arosyihuddin/toolsmith-mcp/backend-go/internal/apitoken"
	"github.com/arosyihuddin/toolsmith-mcp/backend-go/internal/controlplane"
	"github.com/arosyihuddin/toolsmith-mcp/backend-go/internal/database"
	"github.com/arosyihuddin/toolsmith-mcp/backend-go/internal/events"
	coremcp "github.com/arosyihuddin/toolsmith-mcp/backend-go/internal/mcp"
)

type dashboardEndpoint struct {
	store    *database.Store
	policy   *controlplane.Manager
	registry *coremcp.Registry
	token    string
	bus      *events.Bus
}

func newDashboardEndpoint(store *database.Store, policy *controlplane.Manager, registry *coremcp.Registry, token string, bus *events.Bus) http.Handler {
	return &dashboardEndpoint{store: store, policy: policy, registry: registry, token: strings.TrimSpace(token), bus: bus}
}

func (h *dashboardEndpoint) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	path := strings.TrimSuffix(r.URL.Path, "/")
	expectedToken := apitoken.Current(h.token)
	if expectedToken == "" {
		http.Error(w, "API token is not configured", http.StatusServiceUnavailable)
		return
	}
	parts := strings.Fields(r.Header.Get("Authorization"))
	if len(parts) != 2 || !strings.EqualFold(parts[0], "Bearer") || len(parts[1]) != len(expectedToken) || subtle.ConstantTimeCompare([]byte(parts[1]), []byte(expectedToken)) != 1 {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}

	if id, ok := strings.CutPrefix(path, "/api/shortcuts"); ok {
		serveShortcuts(w, r, h.store.DB(), strings.TrimPrefix(id, "/"))
		return
	}
	if path == "/api/projects" && r.Method == http.MethodPost {
		serveProjectCreate(w, r, h.store.DB())
		if h.bus != nil {
			h.bus.PublishDashboard(events.DashboardEvent{Type: "project.updated", Data: map[string]any{}})
		}
		return
	}
	if r.Method != http.MethodGet {
		allow := http.MethodGet
		if path == "/api/projects" {
			allow = "GET, POST"
		}
		methodNotAllowed(w, allow)
		return
	}
	switch path {
	case "/api/projects":
		h.projects(w, r)
		return
	case "/api/folders":
		serveFolders(w, r, h.store.DB())
		return
	case "/api/logs":
		h.logs(w, r)
		return
	case "/api/mcp/connections":
		serveConnections(w, r, h.store.DB())
		return
	}

	tools := h.registry.List()
	riskCounts := map[string]int{"low": 0, "medium": 0, "high": 0, "isolated": 0}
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
	httpHost := os.Getenv("MCP_HTTP_HOST")
	if httpHost == "" {
		httpHost = "127.0.0.1"
	}
	httpPort, _ := strconv.Atoi(os.Getenv("MCP_HTTP_PORT"))
	if httpPort <= 0 {
		httpPort = 48765
	}
	httpPath := os.Getenv("MCP_HTTP_PATH")
	if httpPath == "" {
		httpPath = "/mcp"
	}
	transport := os.Getenv("MCP_TRANSPORT")
	if transport == "" {
		transport = "http"
	}
	_ = json.NewEncoder(w).Encode(map[string]any{
		"host": map[string]any{
			"system":  dashboardSystemTelemetry(),
			"service": map[string]any{"version": serviceVersion(), "transport": transport, "httpHost": httpHost, "httpPort": httpPort, "httpPath": httpPath},
		},
		"toolCount":      len(tools),
		"toolRiskCounts": riskCounts,
		"approvalCount":  pending,
		"toolCallsToday": calls,
	})
}

type dashboardStaticTelemetry struct{ osInfo, disk, display, runtime, desktop, network map[string]any }

var dashboardStaticCache struct {
	sync.Mutex
	at    time.Time
	value dashboardStaticTelemetry
}

func staticDashboardTelemetry() dashboardStaticTelemetry {
	dashboardStaticCache.Lock()
	defer dashboardStaticCache.Unlock()
	if time.Since(dashboardStaticCache.at) < 60*time.Second && dashboardStaticCache.at.After(time.Time{}) {
		return dashboardStaticCache.value
	}
	platform, arch := nodeNames()
	osInfo := map[string]any{"platform": platform, "architecture": arch}
	if release, err := os.ReadFile("/proc/sys/kernel/osrelease"); err == nil {
		osInfo["kernel"] = strings.TrimSpace(string(release))
	}
	if host, err := os.Hostname(); err == nil {
		osInfo["hostname"] = host
	}
	if data, err := os.ReadFile("/etc/os-release"); err == nil {
		keys := map[string]string{"NAME": "distribution", "ID": "distribution_id", "VERSION_ID": "version", "PRETTY_NAME": "pretty_name", "VERSION_CODENAME": "codename"}
		for _, line := range strings.Split(string(data), "\n") {
			if key, value, ok := strings.Cut(line, "="); ok && keys[key] != "" {
				osInfo[keys[key]] = strings.Trim(value, "\"")
			}
		}
	}
	value := dashboardStaticTelemetry{osInfo: osInfo, disk: diskTelemetry(), display: map[string]any{"display": os.Getenv("DISPLAY"), "wayland_display": os.Getenv("WAYLAND_DISPLAY"), "session_type": os.Getenv("XDG_SESSION_TYPE")}, runtime: toolVersions(), desktop: map[string]any{"environment": os.Getenv("XDG_CURRENT_DESKTOP"), "display_server": os.Getenv("XDG_SESSION_TYPE")}, network: networkTelemetry()}
	dashboardStaticCache.value = value
	dashboardStaticCache.at = time.Now()
	return value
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
	cpu := map[string]any{"logical_cores": runtime.NumCPU(), "model": cpuModelName()}
	if sample, ok := readCPUTicks(); ok {
		cpu["usage_percent"] = dashboardCPUSamples.usagePercent(sample)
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
	var uptime any
	if data, err := os.ReadFile("/proc/uptime"); err == nil {
		if fields := strings.Fields(string(data)); len(fields) > 0 {
			if seconds, err := strconv.ParseFloat(fields[0], 64); err == nil {
				uptime = seconds
			}
		}
	}
	cached := staticDashboardTelemetry()
	return map[string]any{"os": cached.osInfo, "cpu": cpu, "memory": map[string]any{"used_bytes": used, "total_bytes": total, "usage_percent": usage}, "gpu": gpuTelemetry(), "disk": cached.disk, "desktop": cached.desktop, "display": cached.display, "runtime": cached.runtime, "network": cached.network, "uptime_seconds": uptime}
}

func writeDashboardError(w http.ResponseWriter, status int, message string) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": message})
}

func nullableString(value sql.NullString) any {
	if !value.Valid {
		return nil
	}
	return value.String
}

func parseProjectList(value string) []string {
	var items []string
	if json.Unmarshal([]byte(value), &items) != nil || items == nil {
		return []string{}
	}
	return items
}

// serveProjectDetail mirrors the ProjectDetail response consumed by Console.
// Keep this endpoint read-only: merely opening a project must not mutate its
// notes, todos, activity or repository files.
func serveProjectDetail(w http.ResponseWriter, r *http.Request, db *sql.DB, projectID string) {
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", http.MethodGet)
		writeDashboardError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	var id, name, root, summary, created, updated string
	var summaryBy, summaryAt, lastAgent, lastActive sql.NullString
	err := db.QueryRowContext(r.Context(), `SELECT id,name,root,summary,summary_updated_by,summary_updated_at,last_agent,last_active_at,created_at,updated_at FROM projects WHERE id=?`, projectID).
		Scan(&id, &name, &root, &summary, &summaryBy, &summaryAt, &lastAgent, &lastActive, &created, &updated)
	if errors.Is(err, sql.ErrNoRows) {
		writeDashboardError(w, http.StatusNotFound, "Proyek tidak ditemukan.")
		return
	}
	if err != nil {
		writeDashboardError(w, http.StatusServiceUnavailable, "project detail unavailable")
		return
	}
	var openTodos, noteCount int
	if err = db.QueryRowContext(r.Context(), `SELECT count(*) FROM project_todos WHERE project_id=? AND status<>'completed'`, id).Scan(&openTodos); err != nil {
		writeDashboardError(w, http.StatusServiceUnavailable, "project detail unavailable")
		return
	}
	if err = db.QueryRowContext(r.Context(), `SELECT count(*) FROM project_notes WHERE project_id=?`, id).Scan(&noteCount); err != nil {
		writeDashboardError(w, http.StatusServiceUnavailable, "project detail unavailable")
		return
	}
	project := map[string]any{"id": id, "name": name, "root": root, "summary": summary, "summaryUpdatedBy": displayNullableProjectAgent(summaryBy), "summaryUpdatedAt": nullableString(summaryAt), "lastAgent": displayNullableProjectAgent(lastAgent), "lastActiveAt": nullableString(lastActive), "createdAt": created, "updatedAt": updated, "openTodos": openTodos, "notes": noteCount}
	notes := []map[string]any{}
	rows, err := db.QueryContext(r.Context(), `SELECT id,kind,agent,summary,done,next,files,pinned,created_at,updated_at FROM project_notes WHERE project_id=? ORDER BY pinned DESC,created_at DESC LIMIT 100`, id)
	if err != nil {
		writeDashboardError(w, http.StatusServiceUnavailable, "project notes unavailable")
		return
	}
	for rows.Next() {
		var nid, kind, agent, summary, done, next, files, createdAt, updatedAt string
		var pinned int
		if err = rows.Scan(&nid, &kind, &agent, &summary, &done, &next, &files, &pinned, &createdAt, &updatedAt); err != nil {
			rows.Close()
			writeDashboardError(w, http.StatusServiceUnavailable, "project notes unavailable")
			return
		}
		if kind != "auto" {
			kind = "handoff"
		}
		notes = append(notes, map[string]any{"id": nid, "kind": kind, "agent": displayProjectAgent(agent), "summary": summary, "done": parseProjectList(done), "next": parseProjectList(next), "files": parseProjectList(files), "pinned": pinned != 0, "createdAt": createdAt, "updatedAt": updatedAt})
	}
	if err = rows.Err(); err != nil {
		rows.Close()
		writeDashboardError(w, http.StatusServiceUnavailable, "project notes unavailable")
		return
	}
	rows.Close()
	todos := []map[string]any{}
	rows, err = db.QueryContext(r.Context(), `SELECT id,project_id,title,status,position,updated_by,created_at,updated_at FROM project_todos WHERE project_id=? ORDER BY position ASC,created_at ASC`, id)
	if err != nil {
		writeDashboardError(w, http.StatusServiceUnavailable, "project todos unavailable")
		return
	}
	for rows.Next() {
		var tid, pid, title, status, createdAt, updatedAt string
		var position int
		var updatedBy sql.NullString
		if err = rows.Scan(&tid, &pid, &title, &status, &position, &updatedBy, &createdAt, &updatedAt); err != nil {
			rows.Close()
			writeDashboardError(w, http.StatusServiceUnavailable, "project todos unavailable")
			return
		}
		todos = append(todos, map[string]any{"id": tid, "projectId": pid, "title": title, "status": status, "position": position, "updatedBy": displayNullableProjectAgent(updatedBy), "createdAt": createdAt, "updatedAt": updatedAt})
	}
	if err = rows.Err(); err != nil {
		rows.Close()
		writeDashboardError(w, http.StatusServiceUnavailable, "project todos unavailable")
		return
	}
	rows.Close()
	activity := []map[string]any{}
	rows, err = db.QueryContext(r.Context(), `SELECT id,project_id,session_id,agent,action,detail,path,created_at FROM project_activity WHERE project_id=? ORDER BY created_at DESC LIMIT 100`, id)
	if err != nil {
		writeDashboardError(w, http.StatusServiceUnavailable, "project activity unavailable")
		return
	}
	for rows.Next() {
		var aid, pid, agent, action, detail, createdAt string
		var sessionID, path sql.NullString
		if err = rows.Scan(&aid, &pid, &sessionID, &agent, &action, &detail, &path, &createdAt); err != nil {
			rows.Close()
			writeDashboardError(w, http.StatusServiceUnavailable, "project activity unavailable")
			return
		}
		activity = append(activity, map[string]any{"id": aid, "projectId": pid, "sessionId": nullableString(sessionID), "agent": displayProjectAgent(agent), "action": action, "detail": detail, "path": nullableString(path), "createdAt": createdAt})
	}
	if err = rows.Err(); err != nil {
		rows.Close()
		writeDashboardError(w, http.StatusServiceUnavailable, "project activity unavailable")
		return
	}
	rows.Close()
	repoDocs := []map[string]any{}
	for _, file := range []string{"AGENTS.md", "CLAUDE.md"} {
		data, readErr := os.ReadFile(filepath.Join(root, file))
		if readErr != nil {
			continue
		}
		runes := []rune(string(data))
		truncated := len(runes) > 12000
		if truncated {
			runes = runes[:12000]
		}
		repoDocs = append(repoDocs, map[string]any{"file": file, "content": string(runes), "truncated": truncated})
	}
	writeDashboardJSON(w, map[string]any{"project": project, "repoDocs": repoDocs, "notes": notes, "todos": todos, "activity": activity})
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
		projects = append(projects, map[string]any{"id": id, "name": name, "root": root, "summary": summary, "summaryUpdatedBy": displayProjectAgentPointer(summaryBy), "summaryUpdatedAt": summaryAt, "lastAgent": displayProjectAgentPointer(lastAgent), "lastActiveAt": lastActive, "createdAt": created, "updatedAt": updated, "openTodos": todos, "notes": notes})
	}
	if err := rows.Err(); err != nil {
		http.Error(w, `{"error":"projects unavailable"}`, http.StatusServiceUnavailable)
		return
	}
	writeDashboardJSON(w, map[string]any{"projects": projects})
}

func (h *dashboardEndpoint) logs(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	// Without ?page= this is the older "newest calls" form: {logs} only.
	paged := q.Has("page")
	page := positiveInt(q.Get("page"), 1)
	pageSize := min(positiveInt(q.Get("pageSize"), 50), 200)
	where := []string{"1=1"}
	args := []any{}
	if paged {
		switch status := q.Get("status"); status {
		case "waiting_approval", "running", "success", "error":
			where = append(where, "status=?")
			args = append(args, status)
		}
		query := []rune(strings.TrimSpace(q.Get("q")))
		if len(query) > 200 {
			query = query[:200]
		}
		if len(query) > 0 {
			where = append(where, `(tool_name LIKE ? ESCAPE '\' OR session_id LIKE ? ESCAPE '\' OR request_id LIKE ? ESCAPE '\')`)
			like := "%" + strings.NewReplacer(`\`, `\\`, "%", `\%`, "_", `\_`).Replace(string(query)) + "%"
			args = append(args, like, like, like)
		}
	}
	clause := strings.Join(where, " AND ")
	var total int
	if err := h.store.DB().QueryRowContext(r.Context(), "SELECT count(*) FROM tool_call_logs WHERE "+clause, args...).Scan(&total); err != nil {
		http.Error(w, `{"error":"logs unavailable"}`, http.StatusServiceUnavailable)
		return
	}
	pages := max(1, (total+pageSize-1)/pageSize)
	page = min(page, pages)
	if !paged {
		page, pageSize = 1, min(positiveInt(q.Get("limit"), 100), 100_000)
	}
	rows, err := h.store.DB().QueryContext(r.Context(), "SELECT l.id,l.timestamp,l.request_id,l.session_id,c.client_name,l.tool_name,l.status,l.approval,l.duration_ms,l.arguments,l.result,l.error FROM tool_call_logs l LEFT JOIN mcp_connections c ON c.id=l.session_id WHERE "+strings.ReplaceAll(clause, "tool_name", "l.tool_name")+" ORDER BY l.timestamp DESC,l.id DESC LIMIT ? OFFSET ?", append(args, pageSize, (page-1)*pageSize)...)
	if err != nil {
		http.Error(w, `{"error":"logs unavailable"}`, http.StatusServiceUnavailable)
		return
	}
	defer rows.Close()
	logs := []map[string]any{}
	for rows.Next() {
		var id, ts, name, state string
		var requestID, sessionID, clientName, approval, duration, argsText, result, errorText any
		if err := rows.Scan(&id, &ts, &requestID, &sessionID, &clientName, &name, &state, &approval, &duration, &argsText, &result, &errorText); err != nil {
			http.Error(w, `{"error":"logs unavailable"}`, http.StatusServiceUnavailable)
			return
		}
		logs = append(logs, map[string]any{"id": id, "timestamp": ts, "requestId": requestID, "sessionId": sessionID, "clientName": clientName, "toolName": name, "status": state, "approval": approval, "durationMs": duration, "arguments": argsText, "result": result, "error": errorText})
	}
	if err := rows.Err(); err != nil {
		http.Error(w, `{"error":"logs unavailable"}`, http.StatusServiceUnavailable)
		return
	}
	if !paged {
		writeDashboardJSON(w, map[string]any{"logs": logs})
		return
	}
	writeDashboardJSON(w, map[string]any{"logs": logs, "total": total, "page": page, "pageSize": pageSize, "pages": pages})
}

func writeDashboardJSON(w http.ResponseWriter, value any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	_ = json.NewEncoder(w).Encode(value)
}

type cpuTicks struct{ total, idle uint64 }

type dashboardCPUSampler struct {
	mu       sync.Mutex
	previous cpuTicks
	hasPrev  bool
}

// usagePercent compares this sample with the previous request's sample.
// The first sample returns a valid zero rather than delaying the request.
func (s *dashboardCPUSampler) usagePercent(current cpuTicks) float64 {
	s.mu.Lock()
	defer s.mu.Unlock()

	previous, hasPrevious := s.previous, s.hasPrev
	s.previous = current
	s.hasPrev = true
	if !hasPrevious || current.total <= previous.total || current.idle < previous.idle {
		return 0
	}

	totalDelta := current.total - previous.total
	idleDelta := current.idle - previous.idle
	if totalDelta == 0 || idleDelta > totalDelta {
		return 0
	}
	usage := float64(totalDelta-idleDelta) * 100 / float64(totalDelta)
	if usage < 0 {
		return 0
	}
	if usage > 100 {
		return 100
	}
	return usage
}

var dashboardCPUSamples dashboardCPUSampler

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

func cpuModelName() any {
	data, err := os.ReadFile("/proc/cpuinfo")
	if err == nil {
		for _, line := range strings.Split(string(data), "\n") {
			if key, value, ok := strings.Cut(line, ":"); ok && strings.TrimSpace(key) == "model name" {
				return strings.TrimSpace(value)
			}
		}
	}
	return nil
}
