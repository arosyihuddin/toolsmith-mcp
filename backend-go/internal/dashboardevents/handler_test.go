package dashboardevents

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/arosyihuddin/toolsmith-mcp/backend-go/internal/database"
	"github.com/arosyihuddin/toolsmith-mcp/backend-go/internal/events"
)

func TestDashboardEventStreamSendsSnapshotAndEvents(t *testing.T) {
	store, err := database.OpenPath(context.Background(), t.TempDir()+"/dashboard.db")
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	bus := events.New()
	server := httptest.NewServer(New(store, bus, "dashboard-secret"))
	defer server.Close()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, server.URL, nil)
	req.Header.Set("Authorization", "Bearer dashboard-secret")
	response, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(response.Body)
		t.Fatalf("status=%d body=%s", response.StatusCode, body)
	}
	reader := bufio.NewReader(response.Body)
	ready := readFrame(t, reader)
	if !strings.Contains(ready, "stream.ready") {
		t.Fatalf("ready frame=%q", ready)
	}
	snapshot := readFrame(t, reader)
	if !strings.Contains(snapshot, "dashboard.snapshot") || !strings.Contains(snapshot, `"toolCallsToday":0`) {
		t.Fatalf("snapshot=%q", snapshot)
	}
	bus.PublishDashboard(events.DashboardEvent{Type: "brain.updated", Data: map[string]string{"project": "p"}})
	updated := readFrame(t, reader)
	if !strings.Contains(updated, "brain.updated") {
		t.Fatalf("update frame=%q", updated)
	}
	cancel()
}

func TestDashboardStreamRequiresBearer(t *testing.T) {
	store, err := database.OpenPath(context.Background(), t.TempDir()+"/dashboard.db")
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	handler := New(store, events.New(), "secret")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/events", nil))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("status=%d", rec.Code)
	}
}

func readFrame(t *testing.T, reader *bufio.Reader) string {
	t.Helper()
	var frame strings.Builder
	for {
		line, err := reader.ReadString('\n')
		if err != nil {
			t.Fatalf("read SSE frame: %v", err)
		}
		if line == "\n" {
			return frame.String()
		}
		frame.WriteString(line)
	}
}

func TestDashboardWatchRegistersTopicsAndStreamsSnapshots(t *testing.T) {
	store, err := database.OpenPath(context.Background(), t.TempDir()+"/watch.db")
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	h := New(store, events.New(), "watch-secret")
	h.SetSnapshot(func(_ context.Context, topic string) (int, any, error) {
		return 200, map[string]any{"ok": true}, nil
	})
	server := httptest.NewServer(h)
	defer server.Close()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, server.URL+"/api/events", nil)
	req.Header.Set("Authorization", "Bearer watch-secret")
	response, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	reader := bufio.NewReader(response.Body)
	ready := readFrame(t, reader)
	match := regexp.MustCompile(`"id":"([^"]+)"`).FindStringSubmatch(ready)
	if len(match) != 2 {
		t.Fatalf("stream id missing from ready frame %q", ready)
	}
	_ = readFrame(t, reader)
	body, _ := json.Marshal(map[string]any{"stream": match[1], "topics": []string{"/api/dashboard?z=2&a=1"}})
	post, _ := http.NewRequest(http.MethodPost, server.URL+"/api/events/watch", strings.NewReader(string(body)))
	post.Header.Set("Authorization", "Bearer watch-secret")
	post.Header.Set("Content-Type", "application/json")
	registered, err := http.DefaultClient.Do(post)
	if err != nil {
		t.Fatal(err)
	}
	var registration map[string]any
	_ = json.NewDecoder(registered.Body).Decode(&registration)
	_ = registered.Body.Close()
	if registered.StatusCode != 200 {
		t.Fatalf("register status=%d response=%v", registered.StatusCode, registration)
	}
	frame := readFrame(t, reader)
	if !strings.Contains(frame, "watch.data") {
		t.Fatalf("watch frame=%q", frame)
	}
	dataLine := ""
	for _, line := range strings.Split(frame, "\n") {
		if strings.HasPrefix(line, "data: ") {
			dataLine = strings.TrimPrefix(line, "data: ")
			break
		}
	}
	var payload struct {
		Topic string         `json:"topic"`
		Data  map[string]any `json:"data"`
		At    string         `json:"at"`
	}
	if err := json.Unmarshal([]byte(dataLine), &payload); err != nil {
		t.Fatalf("decode watch.data payload %q: %v", dataLine, err)
	}
	if payload.Topic != "/api/dashboard?a=1&z=2" || payload.Data["ok"] != true || payload.At == "" {
		t.Fatalf("watch.data contract=%+v", payload)
	}
	badBody := `{"stream":"` + match[1] + `","topics":["/api/credentials"]}`
	bad, _ := http.NewRequest(http.MethodPost, server.URL+"/api/events/watch", strings.NewReader(badBody))
	bad.Header.Set("Authorization", "Bearer watch-secret")
	bad.Header.Set("Content-Type", "application/json")
	badResp, err := http.DefaultClient.Do(bad)
	if err != nil {
		t.Fatal(err)
	}
	_ = badResp.Body.Close()
	if badResp.StatusCode != 400 {
		t.Fatalf("invalid topic status=%d", badResp.StatusCode)
	}
	cancel()
}

func TestDashboardStreamEmitsProcessMetrics(t *testing.T) {
	store, err := database.OpenPath(context.Background(), t.TempDir()+"/metrics.db")
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	h := New(store, events.New(), "metrics-secret")
	h.SetSnapshot(func(_ context.Context, topic string) (int, any, error) {
		if topic == "/api/processes" {
			return 200, map[string]any{"processes": []any{map[string]any{"id": "p1", "status": "running", "cpuPercent": 1.5, "memoryRssBytes": 2048}}}, nil
		}
		return 200, map[string]any{}, nil
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, "http://example.test/api/events", nil)
	req.Header.Set("Authorization", "Bearer metrics-secret")
	rec := httptest.NewRecorder()
	done := make(chan struct{})
	go func() { h.ServeHTTP(rec, req); close(done) }()
	deadline := time.Now().Add(2 * time.Second)
	for !strings.Contains(rec.Body.String(), "process.metrics") && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if !strings.Contains(rec.Body.String(), "process.metrics") || !strings.Contains(rec.Body.String(), `"memoryRssBytes":2048`) {
		cancel()
		<-done
		t.Fatalf("process metrics event missing: %s", rec.Body.String())
	}
	cancel()
	<-done
}

func TestWatchCollectorsAreSharedDeduplicatedAndRefreshOnProcessEvents(t *testing.T) {
	store, err := database.OpenPath(context.Background(), t.TempDir()+"/shared-watch.db")
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	h := New(store, events.New(), "secret")
	var calls atomic.Int32
	var sentA, sentB atomic.Int32
	var value atomic.Int32
	h.SetSnapshot(func(_ context.Context, topic string) (int, any, error) {
		calls.Add(1)
		return 200, map[string]any{"value": value.Load()}, nil
	})
	h.mu.Lock()
	h.watches["a"] = &watchSession{topics: map[string]watchRule{"/api/processes": {every: 3 * time.Second}}}
	h.watches["b"] = &watchSession{topics: map[string]watchRule{"/api/processes": {every: 3 * time.Second}}}
	h.collectors["/api/processes"] = &watchCollector{every: 3 * time.Second, watchers: map[string]bool{"a": true, "b": true}}
	h.senders["a"] = func(string, any) bool { sentA.Add(1); return true }
	h.senders["b"] = func(string, any) bool { sentB.Add(1); return true }
	h.mu.Unlock()
	h.collectWatchTopic(context.Background(), "/api/processes")
	if calls.Load() != 1 || sentA.Load() != 1 || sentB.Load() != 1 {
		t.Fatalf("shared collection calls=%d sent=%d/%d", calls.Load(), sentA.Load(), sentB.Load())
	}
	h.collectWatchTopic(context.Background(), "/api/processes")
	if calls.Load() != 2 || sentA.Load() != 1 || sentB.Load() != 1 {
		t.Fatalf("unchanged payload was resent: calls=%d sent=%d/%d", calls.Load(), sentA.Load(), sentB.Load())
	}
	value.Store(1)
	h.refreshWatchCollectors(context.Background(), "process.updated")
	deadline := time.Now().Add(time.Second)
	for sentA.Load() != 2 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if sentA.Load() != 2 || sentB.Load() != 2 || calls.Load() != 3 {
		t.Fatalf("event refresh calls=%d sent=%d/%d", calls.Load(), sentA.Load(), sentB.Load())
	}
	h.closeWatchStream("a")
	h.mu.Lock()
	c := h.collectors["/api/processes"]
	remaining := c != nil && c.watchers["b"]
	h.mu.Unlock()
	if !remaining {
		t.Fatal("closing one stream removed shared collector still watched by another")
	}
	h.closeWatchStream("b")
	h.mu.Lock()
	_, exists := h.collectors["/api/processes"]
	h.mu.Unlock()
	if exists {
		t.Fatal("collector leaked after last stream closed")
	}
}

func TestProcessMetricsOnlyEmitsForRunningOrStoppingProcess(t *testing.T) {
	store, err := database.OpenPath(context.Background(), t.TempDir()+"/inactive.db")
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	h := New(store, events.New(), "secret")
	emitted := 0
	h.SetSnapshot(func(context.Context, string) (int, any, error) {
		return 200, map[string]any{"processes": []any{map[string]any{"id": "done", "status": "exited"}}}, nil
	})
	h.sendProcessMetrics(context.Background(), func(string, any) bool { emitted++; return true })
	if emitted != 0 {
		t.Fatalf("inactive process emitted metrics %d times", emitted)
	}
}

func TestDashboardStreamProcessMetricsImmediateAndOneSecondCadence(t *testing.T) {
	store, err := database.OpenPath(context.Background(), t.TempDir()+"/metrics-cadence.db")
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	h := New(store, events.New(), "secret")
	h.SetSnapshot(func(_ context.Context, topic string) (int, any, error) {
		if topic == "/api/processes" {
			return 200, map[string]any{"processes": []any{map[string]any{"id": "running", "status": "running"}}}, nil
		}
		return 200, map[string]any{"host": map[string]any{"system": map[string]any{"cpu": map[string]any{}}, "service": map[string]any{"version": "test"}}}, nil
	})
	server := httptest.NewServer(h)
	defer server.Close()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, server.URL+"/api/events", nil)
	req.Header.Set("Authorization", "Bearer secret")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	reader := bufio.NewReader(resp.Body)
	metrics := 0
	deadline := time.Now().Add(2500 * time.Millisecond)
	for metrics < 2 && time.Now().Before(deadline) {
		frame := readFrame(t, reader)
		if strings.Contains(frame, "process.metrics") {
			metrics++
		}
	}
	if metrics < 2 {
		t.Fatalf("expected immediate and 1-second process.metrics, got %d", metrics)
	}
	cancel()
}

func TestWatchEventHookIsSingleSharedSubscriptionAndCleansUp(t *testing.T) {
	store, err := database.OpenPath(context.Background(), t.TempDir()+"/event-hook.db")
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	bus := events.New()
	h := New(store, bus, "secret")
	var calls, sent atomic.Int32
	h.SetSnapshot(func(context.Context, string) (int, any, error) {
		calls.Add(1)
		return 200, map[string]any{"value": 1}, nil
	})
	h.mu.Lock()
	for _, id := range []string{"one", "two"} {
		h.watches[id] = &watchSession{topics: map[string]watchRule{"/api/processes": {every: time.Hour}}}
		h.senders[id] = func(string, any) bool { sent.Add(1); return true }
	}
	h.collectors["/api/processes"] = &watchCollector{every: time.Hour, watchers: map[string]bool{"one": true, "two": true}}
	h.ensureWatchEventHook()
	h.mu.Unlock()
	bus.PublishDashboard(events.DashboardEvent{Type: "process.updated"})
	deadline := time.Now().Add(time.Second)
	for sent.Load() < 2 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if calls.Load() != 1 || sent.Load() != 2 {
		t.Fatalf("shared hook calls=%d sent=%d", calls.Load(), sent.Load())
	}
	h.closeWatchStream("one")
	h.closeWatchStream("two")
	if h.watchUnsubscribe != nil {
		t.Fatal("shared event subscription was not cleaned up")
	}
	bus.PublishDashboard(events.DashboardEvent{Type: "process.updated"})
	time.Sleep(10 * time.Millisecond)
	if calls.Load() != 1 {
		t.Fatalf("event hook remained active after last watcher closed: %d", calls.Load())
	}
}

func TestWatchTopicAllowlistAndIntervalsMatchTypeScriptMain(t *testing.T) {
	store, err := database.OpenPath(context.Background(), t.TempDir()+"/rules.db")
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	h := New(store, events.New(), "secret")
	h.SetSnapshot(func(context.Context, string) (int, any, error) { return 200, map[string]any{}, nil })
	h.mu.Lock()
	h.watches["stream"] = &watchSession{topics: map[string]watchRule{}}
	h.senders["stream"] = func(string, any) bool { return true }
	h.mu.Unlock()
	topics := []string{"/api/dashboard", "/api/shortcuts", "/api/server/overview", "/api/server/processes", "/api/server/ports", "/api/server/schedule", "/api/server/disk", "/api/processes?z=1&a=2", "/api/processes/memory", "/api/tunnels", "/api/upstream", "/api/logs", "/api/mcp/connections", "/api/remote-desktop", "/api/workspace/git-status"}
	body, _ := json.Marshal(map[string]any{"stream": "stream", "topics": topics})
	req := httptest.NewRequest(http.MethodPost, "/api/events/watch", bytes.NewReader(body))
	req.Header.Set("Authorization", "Bearer secret")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != 200 {
		t.Fatalf("watch registration %d %s", rec.Code, rec.Body.String())
	}
	expected := map[string]time.Duration{"/api/dashboard": 5 * time.Second, "/api/shortcuts": 5 * time.Second, "/api/server/overview": 5 * time.Second, "/api/server/processes": 3 * time.Second, "/api/server/ports": 10 * time.Second, "/api/server/schedule": 30 * time.Second, "/api/server/disk": 30 * time.Second, "/api/processes?a=2&z=1": 3 * time.Second, "/api/processes/memory": 10 * time.Second, "/api/tunnels": 5 * time.Second, "/api/upstream": 10 * time.Second, "/api/logs": 15 * time.Second, "/api/mcp/connections": 10 * time.Second, "/api/remote-desktop": 10 * time.Second, "/api/workspace/git-status": 15 * time.Second}
	h.mu.Lock()
	if len(h.collectors) != len(expected) {
		t.Fatalf("collector count=%d want %d", len(h.collectors), len(expected))
	}
	for topic, every := range expected {
		if c := h.collectors[topic]; c == nil || c.every != every {
			h.mu.Unlock()
			t.Fatalf("topic %s collector=%#v want interval %s", topic, c, every)
		}
	}
	h.mu.Unlock()
	h.closeWatchStream("stream")
}

func TestTelemetrySnapshotIsSharedForNineteenHundredMilliseconds(t *testing.T) {
	store, err := database.OpenPath(context.Background(), t.TempDir()+"/telemetry-cache.db")
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	h := New(store, events.New(), "secret")
	var calls, sent atomic.Int32
	h.SetSnapshot(func(context.Context, string) (int, any, error) {
		calls.Add(1)
		return 200, map[string]any{"host": map[string]any{"system": map[string]any{"cpu": 1}, "service": map[string]any{"version": "dev"}}}, nil
	})
	send := func(string, any) bool { sent.Add(1); return true }
	h.sendTelemetry(context.Background(), send)
	h.sendTelemetry(context.Background(), send)
	if calls.Load() != 1 || sent.Load() != 2 {
		t.Fatalf("telemetry cache calls=%d sends=%d", calls.Load(), sent.Load())
	}
}

func TestDashboardWatchFramesStayValidAlongsideConcurrentDashboardEvents(t *testing.T) {
	store, err := database.OpenPath(context.Background(), t.TempDir()+"/concurrent-watch.db")
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	bus := events.New()
	h := New(store, bus, "concurrent-watch-secret")
	snapshotStarted := make(chan struct{})
	releaseSnapshot := make(chan struct{})
	h.SetSnapshot(func(_ context.Context, topic string) (int, any, error) {
		if topic == "/api/server/overview" {
			close(snapshotStarted)
			<-releaseSnapshot
			return 200, map[string]any{"services": []any{map[string]any{"id": "systemd:test"}}}, nil
		}
		return 200, map[string]any{"host": map[string]any{"system": map[string]any{}, "service": map[string]any{}}}, nil
	})
	server := httptest.NewServer(h)
	defer server.Close()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, server.URL+"/api/events", nil)
	req.Header.Set("Authorization", "Bearer concurrent-watch-secret")
	response, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	reader := bufio.NewReader(response.Body)
	ready := readFrame(t, reader)
	match := regexp.MustCompile(`"id":"([^"]+)"`).FindStringSubmatch(ready)
	if len(match) != 2 {
		t.Fatalf("stream id missing from ready frame %q", ready)
	}
	_ = readFrame(t, reader) // dashboard.snapshot
	body, _ := json.Marshal(map[string]any{"stream": match[1], "topics": []string{"/api/server/overview"}})
	post, _ := http.NewRequest(http.MethodPost, server.URL+"/api/events/watch", strings.NewReader(string(body)))
	post.Header.Set("Authorization", "Bearer concurrent-watch-secret")
	post.Header.Set("Content-Type", "application/json")
	registered, err := http.DefaultClient.Do(post)
	if err != nil {
		t.Fatal(err)
	}
	if registered.StatusCode != http.StatusOK {
		t.Fatalf("watch registration status=%d", registered.StatusCode)
	}
	_ = registered.Body.Close()
	select {
	case <-snapshotStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("watch snapshot did not start")
	}

	const eventCount = 32
	go func() {
		for i := 0; i < eventCount; i++ {
			bus.PublishDashboard(events.DashboardEvent{Type: "test.concurrent", Data: map[string]any{"index": i, "padding": strings.Repeat("x", 2048)}})
		}
	}()
	close(releaseSnapshot)

	seenEvents, seenWatch := 0, false
	deadline := time.After(5 * time.Second)
	for seenEvents < eventCount || !seenWatch {
		select {
		case <-deadline:
			t.Fatalf("timed out waiting for concurrent frames: events=%d watch=%v", seenEvents, seenWatch)
		default:
		}
		frame := readFrame(t, reader)
		var eventName, dataLine string
		for _, line := range strings.Split(frame, "\n") {
			if strings.HasPrefix(line, "event: ") {
				eventName = strings.TrimPrefix(line, "event: ")
			}
			if strings.HasPrefix(line, "data: ") {
				dataLine = strings.TrimPrefix(line, "data: ")
			}
		}
		if dataLine == "" {
			t.Fatalf("SSE frame has no data: %q", frame)
		}
		var payload map[string]any
		if err := json.Unmarshal([]byte(dataLine), &payload); err != nil {
			t.Fatalf("concurrent SSE frame %q is invalid JSON: %v", frame, err)
		}
		if eventName == "test.concurrent" {
			seenEvents++
		}
		if eventName == "watch.data" {
			seenWatch = payload["topic"] == "/api/server/overview"
		}
	}
}

func TestDashboardWatchShortcutsEmitsInitialSnapshotMatchingGETPayload(t *testing.T) {
	store, err := database.OpenPath(context.Background(), t.TempDir()+"/shortcuts-watch.db")
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	want := map[string]any{"shortcuts": []any{map[string]any{"id": "shortcut-1", "name": "Terminal", "keys": "Super + Enter"}}}
	h := New(store, events.New(), "shortcuts-watch-secret")
	h.SetSnapshot(func(_ context.Context, topic string) (int, any, error) {
		if topic != "/api/shortcuts" {
			return http.StatusNotFound, nil, nil
		}
		return http.StatusOK, want, nil
	})
	server := httptest.NewServer(h)
	defer server.Close()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	request, _ := http.NewRequestWithContext(ctx, http.MethodGet, server.URL+"/api/events", nil)
	request.Header.Set("Authorization", "Bearer shortcuts-watch-secret")
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	reader := bufio.NewReader(response.Body)
	ready := readFrame(t, reader)
	match := regexp.MustCompile(`"id":"([^"]+)"`).FindStringSubmatch(ready)
	if len(match) != 2 {
		t.Fatalf("stream id missing from ready frame %q", ready)
	}
	body, _ := json.Marshal(map[string]any{"stream": match[1], "topics": []string{"/api/shortcuts"}})
	post, _ := http.NewRequest(http.MethodPost, server.URL+"/api/events/watch", bytes.NewReader(body))
	post.Header.Set("Authorization", "Bearer shortcuts-watch-secret")
	post.Header.Set("Content-Type", "application/json")
	registered, err := http.DefaultClient.Do(post)
	if err != nil {
		t.Fatal(err)
	}
	if registered.StatusCode != http.StatusOK {
		t.Fatalf("shortcuts watch registration status=%d", registered.StatusCode)
	}
	_ = registered.Body.Close()
	deadline := time.After(2 * time.Second)
	for {
		select {
		case <-deadline:
			t.Fatal("initial /api/shortcuts watch.data was not received")
		default:
		}
		frame := readFrame(t, reader)
		var eventName, dataLine string
		for _, line := range strings.Split(frame, "\n") {
			if strings.HasPrefix(line, "event: ") {
				eventName = strings.TrimPrefix(line, "event: ")
			}
			if strings.HasPrefix(line, "data: ") {
				dataLine = strings.TrimPrefix(line, "data: ")
			}
		}
		if eventName != "watch.data" {
			continue
		}
		var payload struct {
			Topic string         `json:"topic"`
			Data  map[string]any `json:"data"`
		}
		if err := json.Unmarshal([]byte(dataLine), &payload); err != nil {
			t.Fatalf("decode shortcuts watch.data %q: %v", dataLine, err)
		}
		if payload.Topic != "/api/shortcuts" || !reflect.DeepEqual(payload.Data, want) {
			t.Fatalf("shortcuts watch.data topic=%q data=%#v want=%#v", payload.Topic, payload.Data, want)
		}
		return
	}
}
