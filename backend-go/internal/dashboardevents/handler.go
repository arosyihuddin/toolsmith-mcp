package dashboardevents

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/json"
	"fmt"
	"github.com/arosyihuddin/toolsmith-mcp/backend-go/internal/apitoken"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/arosyihuddin/toolsmith-mcp/backend-go/internal/controlplane"
	"github.com/arosyihuddin/toolsmith-mcp/backend-go/internal/database"
	"github.com/arosyihuddin/toolsmith-mcp/backend-go/internal/events"
)

type watchDataError struct {
	Status int `json:"status"`
	Data   any `json:"data,omitempty"`
}

type watchDataEvent struct {
	Topic string          `json:"topic"`
	Data  any             `json:"data,omitempty"`
	Error *watchDataError `json:"error,omitempty"`
	At    string          `json:"at"`
}

type SnapshotFunc func(context.Context, string) (int, any, error)
type watchRule struct{ every time.Duration }
type watchSession struct{ topics map[string]watchRule }
type watchCollector struct {
	every     time.Duration
	watchers  map[string]bool
	last      string
	lastEvent any
	lastAt    time.Time
	busy      bool
	again     bool
}
type Handler struct {
	store            *database.Store
	bus              *events.Bus
	token            string
	policy           *controlplane.Manager
	mu               sync.Mutex
	watches          map[string]*watchSession
	collectors       map[string]*watchCollector
	senders          map[string]func(string, any) bool
	watchUnsubscribe func()
	snapshot         SnapshotFunc
	telemetryMu      sync.Mutex
	telemetryAt      time.Time
	telemetryData    any
}

func New(store *database.Store, bus *events.Bus, token string, managers ...*controlplane.Manager) *Handler {
	h := &Handler{store: store, bus: bus, token: token, watches: map[string]*watchSession{}, collectors: map[string]*watchCollector{}, senders: map[string]func(string, any) bool{}}
	if len(managers) > 0 {
		h.policy = managers[0]
	}
	return h
}

func (h *Handler) SetSnapshot(snapshot SnapshotFunc) {
	h.mu.Lock()
	h.snapshot = snapshot
	h.mu.Unlock()
}
func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == "/api/events/watch" {
		h.serveWatch(w, r)
		return
	}
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", http.MethodGet)
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	expectedToken := apitoken.Current(h.token)
	if expectedToken == "" {
		http.Error(w, "API token is not configured", http.StatusServiceUnavailable)
		return
	}
	parts := strings.Fields(r.Header.Get("Authorization"))
	provided := ""
	if len(parts) == 2 && strings.EqualFold(parts[0], "Bearer") {
		provided = parts[1]
	}
	if len(provided) != len(expectedToken) || subtle.ConstantTimeCompare([]byte(provided), []byte(expectedToken)) != 1 {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	calls, err := h.store.CountToolCallsToday(r.Context())
	if err != nil {
		http.Error(w, "dashboard snapshot unavailable", http.StatusServiceUnavailable)
		return
	}
	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming unsupported", http.StatusInternalServerError)
		return
	}
	// watch.data is emitted by collector goroutines while the stream loop also
	// writes telemetry, process metrics, bus events and pings. net/http's
	// ResponseWriter is not safe for concurrent writes; serialize every frame
	// or concurrent SSE frames can interleave and disappear in EventSource.
	var writeMu sync.Mutex
	sendEvent := func(event string, data any) bool {
		select {
		case <-r.Context().Done():
			return false
		default:
		}
		writeMu.Lock()
		defer writeMu.Unlock()
		select {
		case <-r.Context().Done():
			return false
		default:
		}
		return send(w, flusher, event, data)
	}
	eventsCh, unsubscribe := h.bus.SubscribeDashboard()
	defer unsubscribe()
	w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache, no-store, must-revalidate")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	id := make([]byte, 16)
	_, _ = rand.Read(id)
	id[6] = (id[6] & 0x0f) | 0x40
	id[8] = (id[8] & 0x3f) | 0x80
	streamID := fmt.Sprintf("%x-%x-%x-%x-%x", id[0:4], id[4:6], id[6:8], id[8:10], id[10:16])
	h.mu.Lock()
	h.watches[streamID] = &watchSession{topics: map[string]watchRule{}}
	h.senders[streamID] = sendEvent
	h.mu.Unlock()
	defer h.closeWatchStream(streamID)
	if !sendEvent("stream.ready", map[string]any{"id": streamID, "watch": true}) {
		return
	}
	var approvals any = []any{}
	if h.policy != nil {
		approvals = h.policy.ListApprovals()
	}
	if !sendEvent("dashboard.snapshot", map[string]any{"approvals": approvals, "toolCallsToday": calls}) {
		return
	}
	h.sendTelemetry(r.Context(), sendEvent)
	telemetryTick := time.NewTicker(2 * time.Second)
	defer telemetryTick.Stop()
	processMetricsTick := time.NewTicker(time.Second)
	defer processMetricsTick.Stop()
	h.sendProcessMetrics(r.Context(), sendEvent)
	ping := time.NewTicker(20 * time.Second)
	defer ping.Stop()
	watchTick := time.NewTicker(time.Second)
	defer watchTick.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case <-h.bus.Done():
			return
		case event := <-eventsCh:
			if !sendEvent(event.Type, event.Data) {
				return
			}
		case <-processMetricsTick.C:
			h.sendProcessMetrics(r.Context(), sendEvent)
		case now := <-ping.C:
			if !sendEvent("ping", map[string]string{"time": now.UTC().Format(time.RFC3339Nano)}) {
				return
			}
		case now := <-watchTick.C:
			h.collectWatchCollectors(r.Context(), now)
		}
	}
}

func (h *Handler) sendTelemetry(ctx context.Context, send func(string, any) bool) {
	h.telemetryMu.Lock()
	defer h.telemetryMu.Unlock()
	var raw any
	if h.telemetryData != nil && time.Since(h.telemetryAt) < 1900*time.Millisecond {
		raw = h.telemetryData
	} else {
		h.mu.Lock()
		snapshot := h.snapshot
		h.mu.Unlock()
		if snapshot == nil {
			return
		}
		_, data, err := snapshot(ctx, "/api/dashboard")
		if err != nil {
			return
		}
		raw = data
		h.telemetryData = data
		h.telemetryAt = time.Now()
	}
	root, ok := raw.(map[string]any)
	if !ok {
		return
	}
	host, _ := root["host"].(map[string]any)
	if host == nil {
		return
	}
	_ = send("telemetry.updated", map[string]any{"system": host["system"], "service": host["service"]})
}

func (h *Handler) sendProcessMetrics(ctx context.Context, send func(string, any) bool) {
	h.mu.Lock()
	snapshot := h.snapshot
	h.mu.Unlock()
	if snapshot == nil {
		return
	}
	status, raw, err := snapshot(ctx, "/api/processes")
	if err != nil || status < 200 || status >= 300 {
		return
	}
	root, ok := raw.(map[string]any)
	if !ok {
		return
	}
	processes, ok := root["processes"]
	if !ok {
		return
	}
	active := false
	switch items := processes.(type) {
	case []any:
		for _, raw := range items {
			if item, ok := raw.(map[string]any); ok && (item["status"] == "running" || item["status"] == "stopping") {
				active = true
				break
			}
		}
	case []map[string]any:
		for _, item := range items {
			if item["status"] == "running" || item["status"] == "stopping" {
				active = true
				break
			}
		}
	}
	if active {
		_ = send("process.metrics", map[string]any{"processes": processes})
	}
}

func (h *Handler) serveWatch(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if !h.authorized(r) {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	var body struct {
		Stream string   `json:"stream"`
		Topics []string `json:"topics"`
	}
	if json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&body) != nil {
		writeJSONError(w, 400, "Body harus JSON")
		return
	}
	if body.Stream == "" {
		writeJSONError(w, 400, "stream wajib diisi")
		return
	}
	if len(body.Topics) > 16 {
		writeJSONError(w, 400, "Topik harus array (maksimal 16)")
		return
	}
	rules := map[string]time.Duration{"/api/dashboard": 5 * time.Second, "/api/shortcuts": 5 * time.Second, "/api/server/overview": 5 * time.Second, "/api/server/processes": 3 * time.Second, "/api/server/ports": 10 * time.Second, "/api/server/schedule": 30 * time.Second, "/api/server/disk": 30 * time.Second, "/api/processes": 3 * time.Second, "/api/processes/memory": 10 * time.Second, "/api/tunnels": 5 * time.Second, "/api/upstream": 10 * time.Second, "/api/logs": 15 * time.Second, "/api/mcp/connections": 10 * time.Second, "/api/remote-desktop": 10 * time.Second, "/api/workspace/git-status": 15 * time.Second}
	wanted := map[string]watchRule{}
	for _, raw := range body.Topics {
		if len(raw) > 1000 || !strings.HasPrefix(raw, "/") {
			writeJSONError(w, 400, "Topik tidak valid")
			return
		}
		u, err := url.Parse(raw)
		if err != nil {
			writeJSONError(w, 400, "Topik tidak valid")
			return
		}
		every, ok := rules[u.Path]
		if !ok {
			writeJSONError(w, 400, "Topik tidak bisa dipantau: "+u.Path)
			return
		}
		u.RawQuery = u.Query().Encode()
		wanted[u.Path+func() string {
			if u.RawQuery != "" {
				return "?" + u.RawQuery
			}
			return ""
		}()] = watchRule{every: every}
	}
	h.mu.Lock()
	session := h.watches[body.Stream]
	if session == nil {
		h.mu.Unlock()
		writeJSONError(w, 404, "Stream tidak ditemukan, sambungkan ulang")
		return
	}
	for topic := range session.topics {
		if _, keep := wanted[topic]; !keep {
			if c := h.collectors[topic]; c != nil {
				delete(c.watchers, body.Stream)
				if len(c.watchers) == 0 {
					delete(h.collectors, topic)
				}
			}
		}
	}
	newTopics := make([]string, 0, len(wanted))
	for topic, rule := range wanted {
		if _, exists := session.topics[topic]; !exists {
			c := h.collectors[topic]
			if c == nil {
				if len(h.collectors) >= 48 {
					h.mu.Unlock()
					writeJSONError(w, 429, "Terlalu banyak topik yang dipantau")
					return
				}
				c = &watchCollector{every: rule.every, watchers: map[string]bool{}}
				h.collectors[topic] = c
			}
			c.watchers[body.Stream] = true
			h.ensureWatchEventHook()
			if c.lastEvent != nil {
				if send := h.senders[body.Stream]; send != nil {
					go send("watch.data", c.lastEvent)
				}
			} else {
				go h.collectWatchTopic(context.Background(), topic)
			}
		}
		newTopics = append(newTopics, topic)
	}
	session.topics = wanted
	sort.Strings(newTopics)
	h.mu.Unlock()
	writeJSON(w, 200, map[string]any{"topics": newTopics})
}
func (h *Handler) authorized(r *http.Request) bool {
	parts := strings.Fields(r.Header.Get("Authorization"))
	if len(parts) != 2 || !strings.EqualFold(parts[0], "Bearer") || len(parts[1]) != len(apitoken.Current(h.token)) {
		return false
	}
	expected := apitoken.Current(h.token)
	return len(parts[1]) == len(expected) && subtle.ConstantTimeCompare([]byte(parts[1]), []byte(expected)) == 1
}
func (h *Handler) closeWatchStream(id string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if session := h.watches[id]; session != nil {
		for topic := range session.topics {
			if c := h.collectors[topic]; c != nil {
				delete(c.watchers, id)
				if len(c.watchers) == 0 {
					delete(h.collectors, topic)
				}
			}
		}
	}
	delete(h.watches, id)
	delete(h.senders, id)
	if len(h.collectors) == 0 && h.watchUnsubscribe != nil {
		h.watchUnsubscribe()
		h.watchUnsubscribe = nil
	}
}
func (h *Handler) ensureWatchEventHook() {
	if h.watchUnsubscribe != nil || h.bus == nil {
		return
	}
	ch, unsubscribe := h.bus.SubscribeDashboard()
	h.watchUnsubscribe = unsubscribe
	go func() {
		for event := range ch {
			h.refreshWatchCollectors(context.Background(), event.Type)
		}
	}()
}
func refreshEvents(topic string) []string {
	switch topic {
	case "/api/dashboard":
		return []string{"approval.created", "approval.updated", "approval.cleared", "tool_call.created", "process.updated"}
	case "/api/processes", "/api/processes/memory":
		return []string{"process.updated"}
	case "/api/logs":
		return []string{"tool_call.created", "tool_call.updated"}
	}
	return nil
}
func (h *Handler) refreshWatchCollectors(ctx context.Context, event string) {
	h.mu.Lock()
	topics := []string{}
	for topic := range h.collectors {
		for _, e := range refreshEvents(topic) {
			if e == event {
				topics = append(topics, topic)
				break
			}
		}
	}
	h.mu.Unlock()
	for _, topic := range topics {
		go h.collectWatchTopic(ctx, topic)
	}
}
func (h *Handler) collectWatchCollectors(ctx context.Context, now time.Time) {
	h.mu.Lock()
	topics := []string{}
	for topic, c := range h.collectors {
		if c.lastAt.IsZero() || now.Sub(c.lastAt) >= c.every {
			topics = append(topics, topic)
		}
	}
	h.mu.Unlock()
	for _, topic := range topics {
		go h.collectWatchTopic(ctx, topic)
	}
}
func (h *Handler) collectWatchTopic(ctx context.Context, topic string) {
	h.mu.Lock()
	c := h.collectors[topic]
	snapshot := h.snapshot
	if c == nil || snapshot == nil {
		h.mu.Unlock()
		return
	}
	if c.busy {
		c.again = true
		h.mu.Unlock()
		return
	}
	c.busy = true
	c.lastAt = time.Now()
	h.mu.Unlock()
	status, data, err := snapshot(ctx, topic)
	now := time.Now().UTC()
	var event watchDataEvent
	var key string
	event.Topic = topic
	event.At = now.Format(time.RFC3339Nano)
	if err != nil {
		event.Error = &watchDataError{Status: http.StatusInternalServerError, Data: map[string]string{"error": err.Error()}}
	} else if status >= 400 {
		event.Error = &watchDataError{Status: status, Data: data}
	} else {
		event.Data = data
	}
	encoded, _ := json.Marshal(data)
	if err != nil {
		key = "error " + err.Error()
	} else {
		key = fmt.Sprintf("%d %s", status, encoded)
	}
	h.mu.Lock()
	c = h.collectors[topic]
	if c == nil {
		h.mu.Unlock()
		return
	}
	changed := key != c.last
	if changed {
		c.last = key
		c.lastEvent = event
	}
	watchers := make([]func(string, any) bool, 0, len(c.watchers))
	for id := range c.watchers {
		if send := h.senders[id]; send != nil {
			watchers = append(watchers, send)
		}
	}
	again := c.again
	c.again = false
	c.busy = false
	h.mu.Unlock()
	if changed {
		for _, send := range watchers {
			send("watch.data", event)
		}
	}
	if again {
		go h.collectWatchTopic(ctx, topic)
	}
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}
func writeJSONError(w http.ResponseWriter, status int, message string) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": message})
}

func send(w http.ResponseWriter, flusher http.Flusher, event string, data any) bool {
	encoded, err := json.Marshal(data)
	if err != nil {
		return false
	}
	if _, err := fmt.Fprintf(w, "event: %s\ndata: %s\n\n", event, encoded); err != nil {
		return false
	}
	flusher.Flush()
	return true
}
