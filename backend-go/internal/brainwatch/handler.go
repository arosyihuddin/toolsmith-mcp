package brainwatch

import (
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/arosyihuddin/toolsmith-mcp/backend-go/internal/database"
	"github.com/arosyihuddin/toolsmith-mcp/backend-go/internal/events"
)

const maxRequestBytes = 12_000_000
const maxWatchers = 64

var tokenPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{43}$`)
var uuidPattern = regexp.MustCompile(`(?i)^[0-9a-f]{8}-[0-9a-f]{4}-[1-8][0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`)

type watchRequest struct {
	Protocol int    `json:"protocol"`
	Brain    string `json:"brain"`
	Replica  string `json:"replica"`
}

type watchTarget struct {
	project string
	brain   string
	replica string
}

type Handler struct {
	db   *sql.DB
	bus  *events.Bus
	mu   sync.Mutex
	open int
}

func New(db *database.Store, bus *events.Bus) *Handler {
	return &Handler{db: db.DB(), bus: bus}
}

func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	key := bearer(r.Header.Get("Authorization"))
	if !tokenPattern.MatchString(key) {
		http.Error(w, "Akses ditolak", http.StatusForbidden)
		return
	}
	body := http.MaxBytesReader(w, r.Body, maxRequestBytes)
	defer body.Close()
	var input watchRequest
	if err := json.NewDecoder(body).Decode(&input); err != nil {
		status := http.StatusBadRequest
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			status = http.StatusRequestEntityTooLarge
		}
		http.Error(w, "Permintaan sinkronisasi ditolak", status)
		return
	}
	if input.Protocol != 1 || !uuidPattern.MatchString(input.Brain) || !uuidPattern.MatchString(input.Replica) {
		http.Error(w, "Permintaan sinkronisasi ditolak", http.StatusBadRequest)
		return
	}
	target, err := h.authorize(r, key, input)
	if err != nil {
		http.Error(w, "Akses ditolak", http.StatusForbidden)
		return
	}
	if !h.acquire() {
		http.Error(w, "Terlalu banyak replika yang terhubung", http.StatusTooManyRequests)
		return
	}
	defer h.release()
	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming unsupported", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	flusher.Flush()

	changes, cancelChanges := h.bus.SubscribeBrain()
	defer cancelChanges()
	revoked, cancelRevoked := h.bus.SubscribeRevoked()
	defer cancelRevoked()
	if !h.sendPosition(w, flusher, target) {
		return
	}
	ping := time.NewTicker(25 * time.Second)
	defer ping.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case <-h.bus.Done():
			return
		case replica := <-revoked:
			if replica == target.replica {
				return
			}
		case change := <-changes:
			if change.Project == target.project && change.Brain == target.brain && change.Origin != target.replica {
				if !h.sendPosition(w, flusher, target) {
					return
				}
			}
		case <-ping.C:
			if _, err := io.WriteString(w, ": ping\n\n"); err != nil {
				return
			}
			flusher.Flush()
		}
	}
}

func (h *Handler) authorize(r *http.Request, key string, input watchRequest) (watchTarget, error) {
	digest := sha256.Sum256([]byte(key))
	var target watchTarget
	var replica sql.NullString
	var expires sql.NullInt64
	var brain, mode string
	err := h.db.QueryRowContext(r.Context(), `SELECT p.project,p.replica,p.expires,l.brain,l.mode
		FROM brain_peers p JOIN brain_links l ON l.project=p.project
		WHERE p.digest=? AND p.revoked=0`, hex.EncodeToString(digest[:])).Scan(
		&target.project, &replica, &expires, &brain, &mode,
	)
	if err != nil {
		return watchTarget{}, err
	}
	if !replica.Valid || (expires.Valid && expires.Int64 <= time.Now().UnixMilli()) || mode != "hub" || brain != input.Brain || replica.String != input.Replica {
		return watchTarget{}, fmt.Errorf("access denied")
	}
	target.brain, target.replica = brain, replica.String
	return target, nil
}

func (h *Handler) sendPosition(w http.ResponseWriter, flusher http.Flusher, target watchTarget) bool {
	var seq int64
	if err := h.db.QueryRow("SELECT COALESCE(max(seq),0) FROM brain_events WHERE project=? AND brain=?", target.project, target.brain).Scan(&seq); err != nil {
		return false
	}
	encoded, _ := json.Marshal(map[string]int64{"seq": seq})
	if _, err := fmt.Fprintf(w, "data: %s\n\n", encoded); err != nil {
		return false
	}
	flusher.Flush()
	return true
}

func (h *Handler) acquire() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.open >= maxWatchers {
		return false
	}
	h.open++
	return true
}

func (h *Handler) release() {
	h.mu.Lock()
	h.open--
	h.mu.Unlock()
}

func (h *Handler) WatcherCount() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.open
}

func bearer(header string) string {
	parts := strings.Fields(header)
	if len(parts) != 2 || !strings.EqualFold(parts[0], "Bearer") {
		return ""
	}
	return parts[1]
}
