package brainwatch

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/arosyihuddin/toolsmith-mcp/backend-go/internal/database"
	"github.com/arosyihuddin/toolsmith-mcp/backend-go/internal/events"
)

func TestWatchStreamAuthenticatesAndPublishesLatestSequence(t *testing.T) {
	store, err := database.OpenPath(context.Background(), t.TempDir()+"/brain.db")
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	const project = "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"
	const brain = "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb"
	const replica = "cccccccc-cccc-4ccc-8ccc-cccccccccccc"
	const key = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQ"
	digest := sha256.Sum256([]byte(key))
	if _, err := store.DB().Exec(`INSERT INTO projects(id,name,root,created_at,updated_at) VALUES(?,?,?,?,?)`, project, "p", "/tmp/p", "now", "now"); err != nil {
		t.Fatal(err)
	}
	if _, err := store.DB().Exec(`INSERT INTO brain_links(project,brain,replica,mode,categories,state) VALUES(?,?,?,?,?,?)`, project, brain, "dddddddd-dddd-4ddd-8ddd-dddddddddddd", "hub", `["decision"]`, "ready"); err != nil {
		t.Fatal(err)
	}
	if _, err := store.DB().Exec(`INSERT INTO brain_peers(digest,project,replica,expires,revoked) VALUES(?,?,?,NULL,0)`, hex.EncodeToString(digest[:]), project, replica); err != nil {
		t.Fatal(err)
	}
	bus := events.New()
	handler := New(store, bus)
	server := httptest.NewServer(handler)
	defer server.Close()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	payload, _ := json.Marshal(watchRequest{Protocol: 1, Brain: brain, Replica: replica})
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, server.URL, strings.NewReader(string(payload)))
	req.Header.Set("Authorization", "Bearer "+key)
	req.Header.Set("Accept", "text/event-stream")
	response, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(response.Body)
		t.Fatalf("watch status=%d body=%s", response.StatusCode, body)
	}
	reader := bufio.NewReader(response.Body)
	first := readSSEFrame(t, reader)
	if !strings.Contains(first, `"seq":0`) {
		t.Fatalf("initial position = %q", first)
	}
	if handler.WatcherCount() != 1 {
		t.Fatalf("watcher count=%d, want 1", handler.WatcherCount())
	}

	bus.PublishBrain(events.BrainChange{Project: project, Brain: brain, Origin: "eeeeeeee-eeee-4eee-8eee-eeeeeeeeeeee", Source: "remote"})
	updated := readSSEFrame(t, reader)
	if !strings.Contains(updated, `"seq":0`) {
		t.Fatalf("updated position = %q", updated)
	}
	bus.PublishPeerRevoked(replica)
	_ = response.Body.Close()
	cancel()
	deadline := time.Now().Add(time.Second)
	for handler.WatcherCount() != 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if handler.WatcherCount() != 0 {
		t.Fatalf("watcher leaked: %d", handler.WatcherCount())
	}
}

func TestWatchRejectsInvalidCredentialAndMethod(t *testing.T) {
	store, err := database.OpenPath(context.Background(), t.TempDir()+"/brain.db")
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	handler := New(store, events.New())
	bad := httptest.NewRecorder()
	handler.ServeHTTP(bad, httptest.NewRequest(http.MethodPost, "/brain/v1/watch", strings.NewReader(`{"protocol":1}`)))
	if bad.Code != http.StatusForbidden {
		t.Fatalf("invalid token status=%d", bad.Code)
	}
	method := httptest.NewRecorder()
	handler.ServeHTTP(method, httptest.NewRequest(http.MethodGet, "/brain/v1/watch", nil))
	if method.Code != http.StatusMethodNotAllowed {
		t.Fatalf("method status=%d", method.Code)
	}
}

func readSSEFrame(t *testing.T, reader *bufio.Reader) string {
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
