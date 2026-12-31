package dashboardevents

import (
	"bufio"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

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
