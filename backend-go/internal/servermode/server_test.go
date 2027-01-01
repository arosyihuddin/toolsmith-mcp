package servermode

import (
	"bufio"
	"context"
	"encoding/binary"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/arosyihuddin/toolsmith-mcp/backend-go/internal/database"
)

func fakeCommand(t *testing.T, dir, name, body string) {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"+body+"\n"), 0700); err != nil {
		t.Fatal(err)
	}
}
func serverTest(t *testing.T) (*Handler, *database.Store) {
	t.Helper()
	store, err := database.OpenPath(context.Background(), filepath.Join(t.TempDir(), "server.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	return New(store.DB(), "server-token"), store
}
func request(h *Handler, method, path, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer server-token")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}
func TestServerModeOverviewAndServiceDetail(t *testing.T) {
	dir := t.TempDir()
	fakeCommand(t, dir, "systemctl", `if [ "$1" = "--user" ]; then exit 0; fi
if [ "$1" = "list-units" ]; then echo 'demo.service loaded active running Demo service'; exit 0; fi
if [ "$1" = "show" ]; then echo 'Id=demo.service'; echo 'ActiveState=active'; echo 'MainPID=123'; exit 0; fi
exit 0`)
	dockerServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/containers/json":
			_ = json.NewEncoder(w).Encode([]map[string]any{{"Id": "1234567890abcdef", "Names": []string{"/web"}, "Image": "nginx:latest", "State": "running", "Status": "Up 1 hour", "Ports": []map[string]any{{"IP": "0.0.0.0", "PrivatePort": 80, "PublicPort": 8080, "Type": "tcp"}}, "Labels": map[string]string{"com.docker.compose.project": "demo"}}})
		case strings.Contains(r.URL.Path, "/stats"):
			_, _ = w.Write([]byte(`{"cpu_stats":{"cpu_usage":{"total_usage":200},"system_cpu_usage":1000,"online_cpus":2},"precpu_stats":{"cpu_usage":{"total_usage":100},"system_cpu_usage":500},"memory_stats":{"usage":1048576,"stats":{"inactive_file":262144}}}`))
		case strings.HasSuffix(r.URL.Path, "/json"):
			_ = json.NewEncoder(w).Encode(map[string]any{"RestartCount": 3, "Created": "2026-12-31T10:00:00Z", "Config": map[string]any{"Image": "nginx:latest", "Labels": map[string]string{"com.docker.compose.project": "demo"}}, "State": map[string]any{"StartedAt": "2026-12-31T10:00:00Z"}})
		case r.URL.Path == "/system/df":
			_ = json.NewEncoder(w).Encode(map[string]any{"Images": []any{}, "Containers": []any{}, "Volumes": []any{}, "BuildCache": []any{}})
		case r.Method == http.MethodPost:
			w.WriteHeader(http.StatusNoContent)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(dockerServer.Close)
	t.Setenv("DOCKER_HOST", dockerServer.URL)
	fakeCommand(t, dir, "pm2", `echo '[{"pm_id":3,"name":"api","pid":999,"pm2_env":{"status":"online","restart_time":2},"monit":{"cpu":1.2,"memory":1234}}]'`)
	fakeCommand(t, dir, "nginx", `echo 'nginx: configuration file /etc/nginx/nginx.conf test is successful' >&2
echo 'server {'
echo 'listen 80;'
echo 'server_name example.test www.example.test;'
echo '}'`)
	fakeCommand(t, dir, "ss", `echo 'tcp LISTEN 0 128 127.0.0.1:3000 0.0.0.0:* users:(("node",pid=321,fd=3))'
echo 'tcp LISTEN 0 128 0.0.0.0:3000 0.0.0.0:* users:(("node",pid=321,fd=4))'`)
	fakeCommand(t, dir, "journalctl", `echo '2026-12-31T10:00:00+07:00 demo[1]: hello world'`)
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	h, _ := serverTest(t)
	rec := request(h, http.MethodGet, "/api/server/overview", "")
	if rec.Code != 200 {
		t.Fatalf("overview status=%d %s", rec.Code, rec.Body.String())
	}
	var overview struct {
		Services []service               `json:"services"`
		Sources  map[string]sourceStatus `json:"sources"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &overview); err != nil {
		t.Fatal(err)
	}
	if len(overview.Services) < 5 {
		t.Fatalf("services=%+v", overview.Services)
	}
	found := map[string]bool{}
	for _, s := range overview.Services {
		found[s.ID] = true
	}
	for _, id := range []string{"systemd:system:demo.service", "docker:1234567890ab", "pm2:3", "nginx:site:example.test@80"} {
		if !found[id] {
			t.Fatalf("missing %s: %+v", id, overview.Services)
		}
	}
	var dockerService *service
	for i := range overview.Services {
		if overview.Services[i].Source == "docker" {
			dockerService = &overview.Services[i]
		}
	}
	if dockerService == nil || dockerService.Group != "demo" || len(dockerService.Ports) == 0 || dockerService.Ports[0].TargetPort != 80 {
		t.Fatalf("docker metadata=%+v", dockerService)
	}
	if dockerService.CPUPercent != 40 || dockerService.MemoryBytes != 786432 || dockerService.Restarts != 3 || dockerService.StartedAt == "" {
		t.Fatalf("docker metrics=%+v", dockerService)
	}
	for _, svc := range overview.Services {
		if svc.Source == "systemd" && svc.PID != 123 {
			t.Fatalf("systemd metadata=%+v", svc)
		}
		if svc.Source == "pm2" && svc.Status != "running" {
			t.Fatalf("pm2 status=%+v", svc)
		}
	}
	detail := request(h, http.MethodGet, "/api/server/service?id=systemd%3Asystem%3Ademo.service", "")
	if detail.Code != 200 || !strings.Contains(detail.Body.String(), "ActiveState") {
		t.Fatalf("detail=%d %s", detail.Code, detail.Body.String())
	}
	logs := request(h, http.MethodGet, "/api/server/logs?id=systemd%3Asystem%3Ademo.service&lines=20", "")
	if logs.Code != 200 || !strings.Contains(logs.Body.String(), "hello world") {
		t.Fatalf("logs=%d %s", logs.Code, logs.Body.String())
	}
	available := request(h, http.MethodGet, "/api/server/actions/available?id=systemd%3Asystem%3Ademo.service", "")
	if available.Code != 200 || !strings.Contains(available.Body.String(), `"actions"`) {
		t.Fatalf("available actions=%d %s", available.Code, available.Body.String())
	}
	ports := request(h, http.MethodGet, "/api/server/ports", "")
	if ports.Code != 200 || !strings.Contains(ports.Body.String(), "3000") {
		t.Fatalf("ports=%d %s", ports.Code, ports.Body.String())
	}
}
func TestServerModeRequiredServiceIDsMatchTypeScriptContract(t *testing.T) {
	h, _ := serverTest(t)
	for _, path := range []string{
		"/api/server/service",
		"/api/server/logs",
		"/api/server/nginx/summary",
		"/api/server/actions/available",
	} {
		rec := request(h, http.MethodGet, path, "")
		if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "id") {
			t.Errorf("%s: got %d %s, want 400 mentioning id", path, rec.Code, rec.Body.String())
		}
	}
}

func TestServerModeAuthAndSettings(t *testing.T) {
	h, _ := serverTest(t)
	req := httptest.NewRequest(http.MethodGet, "/api/server/actions/settings", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != 401 {
		t.Fatalf("unauthorized=%d", rec.Code)
	}
	settings := request(h, http.MethodGet, "/api/server/actions/settings", "")
	if settings.Code != 200 || !strings.Contains(settings.Body.String(), `"enabled":false`) {
		t.Fatalf("settings=%d %s", settings.Code, settings.Body.String())
	}
	updated := request(h, http.MethodPut, "/api/server/actions/settings", `{"enabled":true,"protected":["redis","nginx"]}`)
	if updated.Code != 200 || !strings.Contains(updated.Body.String(), `"enabled":true`) {
		t.Fatalf("update=%d %s", updated.Code, updated.Body.String())
	}
	history := request(h, http.MethodGet, "/api/server/actions/history", "")
	if history.Code != 200 {
		t.Fatal(history.Body.String())
	}
}
func TestServerModeCustomLogFiles(t *testing.T) {
	h, _ := serverTest(t)
	file := filepath.Join(t.TempDir(), "app.log")
	if err := os.WriteFile(file, []byte("first\nsecond\n"), 0600); err != nil {
		t.Fatal(err)
	}
	body, _ := json.Marshal(map[string]any{"files": []map[string]string{{"path": file, "label": "App"}}})
	saved := request(h, http.MethodPut, "/api/server/log-files", string(body))
	if saved.Code != 200 {
		t.Fatalf("save=%d %s", saved.Code, saved.Body.String())
	}
	loaded := request(h, http.MethodGet, "/api/server/log-files", "")
	if loaded.Code != 200 || !strings.Contains(loaded.Body.String(), "App") {
		t.Fatalf("load=%d %s", loaded.Code, loaded.Body.String())
	}
	logs := request(h, http.MethodGet, "/api/server/logs?id=file:"+file+"&lines=10", "")
	if logs.Code != 200 || !strings.Contains(logs.Body.String(), "second") {
		t.Fatalf("logs=%d %s", logs.Code, logs.Body.String())
	}
}
func TestServerModeProcessesAndUnsafeStopRefused(t *testing.T) {
	h, _ := serverTest(t)
	rec := request(h, http.MethodGet, "/api/server/processes", "")
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), "memoryTotalBytes") {
		t.Fatalf("processes=%d %s", rec.Code, rec.Body.String())
	}
	var list struct {
		Processes []map[string]any `json:"processes"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil {
		t.Fatal(err)
	}
	foundSelf := false
	for _, p := range list.Processes {
		if int(p["pid"].(float64)) == os.Getpid() {
			foundSelf = true
			if p["protectedReason"] == nil || p["user"] == nil || p["startedAt"] == nil || p["memoryPercent"] == nil {
				t.Fatalf("process details=%+v", p)
			}
		}
	}
	if !foundSelf {
		t.Fatal("current Go test process missing from /proc list")
	}
	stop := request(h, http.MethodPost, "/api/server/processes/stop", `{"pid":1,"startTicks":1,"signal":"TERM"}`)
	if stop.Code == 200 {
		t.Fatal("PID 1 stop was accepted")
	}
}

func TestDockerParsers(t *testing.T) {
	ports := parseDockerPorts("0.0.0.0:8080->80/tcp, [::]:5353->53/udp")
	if len(ports) != 2 || ports[0].Port != 8080 || ports[0].TargetPort != 80 || ports[1].Protocol != "udp" || ports[1].TargetPort != 53 {
		t.Fatalf("ports=%+v", ports)
	}
	if got := parseHumanBytes("1.5GiB"); got != 1610612736 {
		t.Fatalf("bytes=%d", got)
	}
	disk := parseDockerDisk("{\"Type\":\"Images\",\"TotalCount\":\"4\",\"Size\":\"1.5GB\",\"Reclaimable\":\"500MB (33%)\"}\n{\"Type\":\"Build Cache\",\"TotalCount\":\"2\",\"Size\":\"1GiB\",\"Reclaimable\":\"0B (0%)\"}")
	images := disk["images"].(map[string]uint64)
	if images["count"] != 4 || images["bytes"] != 1500000000 || images["reclaimableBytes"] != 500000000 {
		t.Fatalf("disk=%+v", disk)
	}
}
func TestServerModeScheduleDiskAndSecurityRoutes(t *testing.T) {
	h, _ := serverTest(t)
	for _, path := range []string{"/api/server/schedule", "/api/server/disk", "/api/server/security/firewall", "/api/server/security/certificates", "/api/server/processes"} {
		rec := request(h, http.MethodGet, path, "")
		if rec.Code != 200 {
			t.Errorf("%s status=%d body=%s", path, rec.Code, rec.Body.String())
		}
	}
	folderRoot := t.TempDir()
	_ = os.WriteFile(filepath.Join(folderRoot, "test-file"), []byte("x"), 0600)
	folders := request(h, http.MethodGet, "/api/server/disk/folders?path="+folderRoot, "")
	if folders.Code != 200 {
		t.Fatalf("folders=%d %s", folders.Code, folders.Body.String())
	}
}

func TestNginxParserAndSummaryHelpers(t *testing.T) {
	raw := `# configuration file /etc/nginx/nginx.conf:
http {
 server {
  listen 443 ssl;
  server_name example.test www.example.test;
  root /srv/www;
  access_log /tmp/access.log;
  error_log /tmp/error.log;
  ssl_certificate /etc/ssl/example.pem;
  location / {
   proxy_pass http://127.0.0.1:3000;
  }
 }
}`
	sites := parseNginxSites(raw)
	if len(sites) != 1 || sites[0].Listen != 443 || sites[0].Root != "/srv/www" || sites[0].ProxyPass != "http://127.0.0.1:3000" || !contains(sites[0].Names, "www.example.test") {
		t.Fatalf("sites=%+v", sites)
	}
	ips := topIPItems(map[string]int{"192.0.2.1": 4}, 10)
	if len(ips) != 1 || ips[0]["ip"] != "192.0.2.1" {
		t.Fatalf("ips=%+v", ips)
	}
	errors := topErrorItems(map[string]int{"502 /api": 3}, 10)
	if errors[0]["status"] != 502 || errors[0]["path"] != "/api" {
		t.Fatalf("errors=%+v", errors)
	}
}

func TestServerModeLogStreamOnlySendsNewLines(t *testing.T) {
	dir := t.TempDir()
	logPath := filepath.Join(dir, "journal.log")
	if err := os.WriteFile(logPath, []byte("2026-12-31T10:00:00+07:00 first\n"), 0600); err != nil {
		t.Fatal(err)
	}
	fakeCommand(t, dir, "journalctl", `cat "$TEST_JOURNAL_LOG"`)
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("TEST_JOURNAL_LOG", logPath)
	h, _ := serverTest(t)
	server := httptest.NewServer(h)
	defer server.Close()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, server.URL+"/api/server/logs/stream?id=systemd:system:demo.service", nil)
	req.Header.Set("Authorization", "Bearer server-token")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	lines := make(chan string, 64)
	done := make(chan struct{})
	go func() {
		defer close(done)
		scanner := bufio.NewScanner(resp.Body)
		for scanner.Scan() {
			select {
			case lines <- scanner.Text():
			case <-ctx.Done():
				return
			}
		}
	}()
	readUntil := func(want string, timeout time.Duration) bool {
		deadline := time.After(timeout)
		for {
			select {
			case line := <-lines:
				if strings.Contains(line, want) {
					return true
				}
			case <-deadline:
				return false
			case <-ctx.Done():
				return false
			}
		}
	}
	if !readUntil("event: ready", 2*time.Second) {
		t.Fatal("stream did not send ready event")
	}
	time.Sleep(1100 * time.Millisecond)
	select {
	case line := <-lines:
		if strings.Contains(line, "event: lines") {
			t.Fatalf("stream replayed historical lines: %s", line)
		}
	default:
	}
	f, err := os.OpenFile(logPath, os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = f.WriteString("2026-12-31T10:00:01+07:00 second\n")
	_ = f.Close()
	if !readUntil("second", 3*time.Second) {
		t.Fatal("new log line was not streamed")
	}
	cancel()
	_ = resp.Body.Close()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("stream did not stop")
	}
}

func TestNginxSummaryMatchesTypeScriptWhenNginxIsUnavailable(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("PATH", dir)
	h, _ := serverTest(t)
	cases := []struct{ id, message string }{
		{"nginx:server", "Service ini tidak punya access log nginx"},
		{"systemd:system:nginx.service", "Service ini tidak punya access log nginx"},
		{"nginx:site:missing.test@80", "Site nginx tidak ditemukan"},
	}
	for _, tc := range cases {
		rec := request(h, http.MethodGet, "/api/server/nginx/summary?id="+tc.id, "")
		if rec.Code != http.StatusInternalServerError || !strings.Contains(rec.Body.String(), `"error":"`+tc.message+`"`) {
			t.Errorf("%s: got %d %s", tc.id, rec.Code, rec.Body.String())
		}
	}
}

func TestNginxSummaryUsesConfiguredAccessLog(t *testing.T) {
	dir := t.TempDir()
	access := filepath.Join(dir, "access.log")
	content := "203.0.113.10 - - [31/Dec/2026:10:00:00 +0700] \"GET /home HTTP/1.1\" 200 123 \"-\" \"test\"\n203.0.113.11 - - [31/Dec/2026:10:00:01 +0700] \"POST /api HTTP/1.1\" 502 456 \"-\" \"test\"\n"
	if err := os.WriteFile(access, []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
	fakeCommand(t, dir, "nginx", `printf 'server {\n listen 80;\n server_name demo.test;\n access_log %s;\n}\n' "$TEST_NGINX_ACCESS_LOG"`)
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("TEST_NGINX_ACCESS_LOG", access)
	h, _ := serverTest(t)
	result, err := h.nginxSummary(context.Background(), "nginx:site:demo.test@80")
	if err != nil {
		t.Fatal(err)
	}
	summary := result.(map[string]any)
	if summary["requests"] != 2 || summary["bytes"] != 579 {
		t.Fatalf("summary=%+v", summary)
	}
	top := summary["topIps"].([]map[string]any)
	if len(top) != 2 || top[0]["ip"] == nil || top[1]["ip"] == nil {
		t.Fatalf("topIps=%+v", top)
	}
	errors := summary["topErrorPaths"].([]map[string]any)
	if len(errors) != 1 || errors[0]["status"] != 502 {
		t.Fatalf("errors=%+v", errors)
	}
}

func TestNginxSummaryUsesHTTPLevelAccessLogForServerAndInheritedSite(t *testing.T) {
	dir := t.TempDir()
	access := filepath.Join(dir, "logs", "access.log")
	if err := os.MkdirAll(filepath.Dir(access), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(access, []byte("203.0.113.7 - - [01/Jan/2027:10:00:00 +0700] \"GET /health HTTP/1.1\" 200 42 \"-\" \"test\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	config := filepath.Join(dir, "nginx.conf")
	if err := os.WriteFile(config, []byte("http {\n access_log logs/access.log;\n server {\n  listen 8080;\n  server_name demo.test;\n }\n}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	fakeCommand(t, dir, "nginx", `cat "$TEST_NGINX_CONF"`)
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("TEST_NGINX_CONF", config)
	t.Setenv("TOOLSMITH_NGINX_CONF", config)
	h, _ := serverTest(t)
	for _, id := range []string{"nginx:server", "nginx:site:demo.test@8080"} {
		result, err := h.nginxSummary(context.Background(), id)
		if err != nil {
			t.Fatalf("%s: %v", id, err)
		}
		if got := result.(map[string]any)["requests"]; got != 1 {
			t.Fatalf("%s requests=%v", id, got)
		}
	}
}

func TestDockerAPIActionsAndPrune(t *testing.T) {
	var restarts, composeRestarts, imagePrunes, cachePrunes int
	docker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/containers/json":
			_ = json.NewEncoder(w).Encode([]map[string]any{{"Id": "abcdef1234567890", "Names": []string{"/web"}, "Image": "nginx", "State": "running", "Status": "Up 1 minute", "Labels": map[string]string{"com.docker.compose.project": "demo"}}})
		case strings.Contains(r.URL.Path, "/stats"):
			_ = json.NewEncoder(w).Encode(map[string]any{})
		case strings.HasSuffix(r.URL.Path, "/json"):
			_ = json.NewEncoder(w).Encode(map[string]any{"RestartCount": 0, "State": map[string]any{"StartedAt": "2026-12-31T10:00:00Z"}})
		case r.URL.Path == "/system/df":
			_ = json.NewEncoder(w).Encode(map[string]any{"Images": []any{map[string]any{"RepoTags": []string{"<none>:<none>"}, "Containers": 0, "Size": 1000, "SharedSize": 100}}, "BuildCache": []any{map[string]any{"InUse": false, "Shared": false, "Size": 2000}}})
		case r.Method == http.MethodPost && strings.Contains(r.URL.Path, "/containers/") && strings.Contains(r.URL.Path, "/restart"):
			restarts++
			composeRestarts++
			w.WriteHeader(http.StatusNoContent)
		case r.Method == http.MethodPost && r.URL.Path == "/images/prune":
			imagePrunes++
			_ = json.NewEncoder(w).Encode(map[string]any{"ImagesDeleted": []any{"sha256:test"}, "SpaceReclaimed": 1000})
		case r.Method == http.MethodPost && r.URL.Path == "/build/prune":
			cachePrunes++
			_ = json.NewEncoder(w).Encode(map[string]any{"SpaceReclaimed": 2000})
		default:
			http.NotFound(w, r)
		}
	}))
	defer docker.Close()
	t.Setenv("DOCKER_HOST", docker.URL)
	h, _ := serverTest(t)
	if err := h.setPref("server-actions", map[string]any{"enabled": true, "protected": []string{}}); err != nil {
		t.Fatal(err)
	}
	preview := request(h, http.MethodGet, "/api/server/actions/docker-prune", "")
	if preview.Code != 200 || !strings.Contains(preview.Body.String(), `"danglingImages":1`) {
		t.Fatalf("preview=%d %s", preview.Code, preview.Body.String())
	}
	run := request(h, http.MethodPost, "/api/server/actions/run", `{"id":"docker:abcdef123456","action":"restart"}`)
	if run.Code != 200 || !strings.Contains(run.Body.String(), `"ok":true`) {
		t.Fatalf("restart=%d %s", run.Code, run.Body.String())
	}
	compose := request(h, http.MethodPost, "/api/server/actions/run", `{"id":"docker:abcdef123456","action":"compose-restart"}`)
	if compose.Code != 200 || !strings.Contains(compose.Body.String(), "di-restart") {
		t.Fatalf("compose=%d %s", compose.Code, compose.Body.String())
	}
	prune := request(h, http.MethodPost, "/api/server/actions/docker-prune", "")
	if prune.Code != 200 || !strings.Contains(prune.Body.String(), `"ok":true`) {
		t.Fatalf("prune=%d %s", prune.Code, prune.Body.String())
	}
	if restarts != 2 || composeRestarts != 2 || imagePrunes != 1 || cachePrunes != 1 {
		t.Fatalf("calls restart=%d compose=%d image=%d cache=%d", restarts, composeRestarts, imagePrunes, cachePrunes)
	}
}

func TestDockerLogMultiplexDecoder(t *testing.T) {
	header := make([]byte, 8)
	header[0] = 1
	binary.BigEndian.PutUint32(header[4:], uint32(len("2026-12-31T10:00:00Z hello\n")))
	raw := append(header, []byte("2026-12-31T10:00:00Z hello\n")...)
	frames := decodeDockerLogFrames(raw)
	if len(frames) != 1 || frames[0].stream != "stdout" || !strings.Contains(frames[0].data, "hello") {
		t.Fatalf("frames=%+v", frames)
	}
}

func TestDockerDetailsAndLogs(t *testing.T) {
	docker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if strings.Contains(r.URL.Path, "/logs") {
			line := "2026-12-31T10:00:00Z failed\n"
			frame := make([]byte, 8+len(line))
			frame[0] = 2
			binary.BigEndian.PutUint32(frame[4:], uint32(len(line)))
			copy(frame[8:], line)
			_, _ = w.Write(frame)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"Name": "/api", "Created": "2026-12-31T00:00:00Z", "RestartCount": 2, "Config": map[string]any{"Image": "app:latest", "Cmd": []string{"node", "server.js"}, "Env": []string{"A=1", "B=2"}, "WorkingDir": "/app", "Tty": false, "Labels": map[string]string{"com.docker.compose.project": "demo", "com.docker.compose.service": "api"}}, "State": map[string]any{"Status": "running", "StartedAt": "2026-12-31T10:00:00Z", "ExitCode": 0}, "HostConfig": map[string]any{"RestartPolicy": map[string]string{"Name": "unless-stopped"}}, "Mounts": []any{}, "NetworkSettings": map[string]any{"Networks": map[string]any{}}})
	}))
	defer docker.Close()
	t.Setenv("DOCKER_HOST", docker.URL)
	detail, err := dockerDetail(context.Background(), "abcdef123456")
	if err != nil {
		t.Fatal(err)
	}
	if detail.(map[string]any)["image"] != "app:latest" || detail.(map[string]any)["restarts"] != 2 {
		t.Fatalf("detail=%+v", detail)
	}
	lines, err := dockerLogs(context.Background(), "abcdef123456", 10, "", "")
	if err != nil {
		t.Fatal(err)
	}
	if len(lines) != 1 || lines[0].Stream != "stderr" || lines[0].Level != "error" || lines[0].T == "" {
		t.Fatalf("lines=%+v", lines)
	}
}

func TestParseDf(t *testing.T) {
	space := "Filesystem Type 1B-blocks Used Available Use% Mounted on\n/dev/sda1 ext4 1000 400 600 40% /\n/dev/sda1 ext4 1000 400 600 40% /data\ntmpfs tmpfs 100 10 90 10% /run\n"
	inodes := "Filesystem Inodes IUsed IFree IUse% Mounted on\n/dev/sda1 100 40 60 40% /\n/dev/sda1 100 40 60 40% /data\n"
	files := parseDf(space, inodes)
	if len(files) != 1 {
		t.Fatalf("files=%+v", files)
	}
	if files[0]["inodesTotal"] != uint64(100) || files[0]["inodesUsed"] != uint64(40) || len(files[0]["mounts"].([]string)) != 2 {
		t.Fatalf("filesystem=%+v", files[0])
	}
}

func TestServerActionPolicyParity(t *testing.T) {
	settings := actionSettings{Protected: []string{"my-database"}}
	cases := []struct {
		service service
		want    []string
	}{{service{Source: "systemd", Status: "running"}, []string{"restart", "stop"}}, {service{Source: "systemd", Status: "stopped"}, []string{"start"}}, {service{Source: "pm2", Status: "running"}, []string{"restart", "reload", "stop"}}, {service{Source: "docker", Status: "running", Group: "demo"}, []string{"restart", "stop", "compose-restart"}}, {service{Source: "nginx", ID: "nginx:server"}, []string{"nginx-test", "nginx-reload"}}}
	for _, tc := range cases {
		got := availableActionNames(tc.service)
		if strings.Join(got, ",") != strings.Join(tc.want, ",") {
			t.Fatalf("%+v actions=%v want=%v", tc.service, got, tc.want)
		}
	}
	if blockedServiceReason(service{Source: "systemd", Name: "sshd.service"}) == "" || blockedServiceReason(service{Source: "systemd", Name: "systemd-logind.service"}) == "" {
		t.Fatal("core service was not blocked")
	}
	if !criticalService(service{Source: "systemd", Name: "postgresql.service"}, settings) || !criticalService(service{Source: "docker", Name: "nginx"}, settings) || !criticalService(service{Source: "systemd", Name: "my-database"}, settings) {
		t.Fatal("critical service matching failed")
	}
}

func TestDockerSystemDiskAPI(t *testing.T) {
	docker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/system/df" {
			http.NotFound(w, r)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"LayersSize": 12345,
			"Images":     []any{map[string]any{"RepoTags": []string{"<none>:<none>"}, "Containers": 0, "Size": 9000, "SharedSize": 1000}},
			"Containers": []any{map[string]any{"SizeRw": 500}},
			"Volumes":    []any{map[string]any{"UsageData": map[string]any{"Size": 2000, "RefCount": 0}}},
			"BuildCache": []any{map[string]any{"InUse": false, "Shared": false, "Size": 3000}, map[string]any{"InUse": true, "Shared": true, "Size": 1000}},
		})
	}))
	defer docker.Close()
	t.Setenv("DOCKER_HOST", docker.URL)
	disk, err := dockerSystemDisk(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	images := disk["images"].(map[string]uint64)
	volumes := disk["volumes"].(map[string]uint64)
	cache := disk["buildCache"].(map[string]uint64)
	if images["bytes"] != 12345 || images["reclaimableBytes"] != 8000 || volumes["unusedCount"] != 1 || cache["bytes"] != 3000 || cache["reclaimableBytes"] != 3000 {
		t.Fatalf("disk=%+v", disk)
	}
	preview, err := dockerPrunePreviewAPI(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if preview["danglingImages"] != 1 || preview["buildCacheEntries"] != 1 {
		t.Fatalf("preview=%+v", preview)
	}
}

func TestProcessStopRejectsProtectedProcess(t *testing.T) {
	h, _ := serverTest(t)
	if err := h.setPref("server-actions", map[string]any{"enabled": true, "protected": []string{}}); err != nil {
		t.Fatal(err)
	}
	process, err := readProcess(1)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := json.Marshal(map[string]any{"pid": 1, "startTicks": process["startTicks"], "signal": "TERM", "confirm": "systemd"})
	rec := request(h, http.MethodPost, "/api/server/processes/stop", string(body))
	if rec.Code == 200 || !strings.Contains(rec.Body.String(), "PID 1") {
		t.Fatalf("protected process stop=%d %s", rec.Code, rec.Body.String())
	}
}

func TestSystemdFailedUnitBulletRowsKeepUnitNames(t *testing.T) {
	dir := t.TempDir()
	fakeCommand(t, dir, "systemctl", `if [ "$1" = "--user" ]; then
  if [ "$2" = "list-units" ]; then
    echo '● user-one.service loaded failed failed User one'
    echo '× user-two.service loaded failed failed User two'
  fi
  exit 0
fi
if [ "$1" = "list-units" ]; then
  echo '● one.service loaded failed failed One'
  echo '● two.service not-found inactive dead two.service'
  echo '* three.service loaded failed failed Three'
  echo '  demo.service loaded active running Demo service'
fi
exit 0`)
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	h, _ := serverTest(t)
	items, _, err := h.collect(context.Background(), "systemd", true)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, s := range items {
		if _, dup := got[s.ID]; dup {
			t.Fatalf("duplicate id %q", s.ID)
		}
		got[s.ID] = s.Name + "|" + s.State + "|" + s.Description
	}
	want := map[string]string{
		"systemd:system:one.service":    "one.service|failed/failed|One",
		"systemd:system:two.service":    "two.service|inactive/dead|two.service",
		"systemd:system:three.service":  "three.service|failed/failed|Three",
		"systemd:system:demo.service":   "demo.service|active/running|Demo service",
		"systemd:user:user-one.service": "user-one.service|failed/failed|User one",
		"systemd:user:user-two.service": "user-two.service|failed/failed|User two",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("services=%v", got)
	}
}
