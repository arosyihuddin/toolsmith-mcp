package dashboardevents

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/arosyihuddin/toolsmith-mcp/backend-go/internal/controlplane"
	"github.com/arosyihuddin/toolsmith-mcp/backend-go/internal/database"
	"github.com/arosyihuddin/toolsmith-mcp/backend-go/internal/events"
)

type Handler struct {
	store  *database.Store
	bus    *events.Bus
	token  string
	policy *controlplane.Manager
}

func New(store *database.Store, bus *events.Bus, token string, managers ...*controlplane.Manager) *Handler {
	h := &Handler{store: store, bus: bus, token: token}
	if len(managers) > 0 {
		h.policy = managers[0]
	}
	return h
}

func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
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
	provided := ""
	if len(parts) == 2 && strings.EqualFold(parts[0], "Bearer") {
		provided = parts[1]
	}
	if len(provided) != len(h.token) || subtle.ConstantTimeCompare([]byte(provided), []byte(h.token)) != 1 {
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
	if !send(w, flusher, "stream.ready", map[string]any{"id": streamID, "watch": true}) {
		return
	}
	var approvals any = []any{}
	if h.policy != nil {
		approvals = h.policy.ListApprovals()
	}
	if !send(w, flusher, "dashboard.snapshot", map[string]any{"approvals": approvals, "toolCallsToday": calls}) {
		return
	}
	ping := time.NewTicker(20 * time.Second)
	defer ping.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case <-h.bus.Done():
			return
		case event := <-eventsCh:
			if !send(w, flusher, event.Type, event.Data) {
				return
			}
		case now := <-ping.C:
			if !send(w, flusher, "ping", map[string]string{"time": now.UTC().Format(time.RFC3339Nano)}) {
				return
			}
		}
	}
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
