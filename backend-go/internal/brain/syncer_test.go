package brain

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
)

func insertReplicaLink(t *testing.T, m *Manager, project, brainID, replica, endpoint, credential string) {
	t.Helper()
	// Keep the SQL setup close to the schema so these tests exercise the same
	// persistent link state that the application scheduler reads at startup.
	_, err := m.db.Exec(`INSERT INTO brain_links(project,brain,replica,mode,categories,endpoint,credential,cursor,state,pull_only) VALUES(?,?,?,'replica','["todo"]',?,?,0,'ready',0)`, project, brainID, replica, endpoint, credential)
	if err != nil {
		t.Fatal(err)
	}
}

func TestBrainSchedulerSyncsLocalChangesAndReconnectsWatch(t *testing.T) {
	m, store, project := brainTestManager(t)
	brainID, replica := uuid.NewString(), uuid.NewString()
	credential := strings.Repeat("s", 43)
	var watchAttempts atomic.Int32
	var received atomic.Int32
	watchReady := make(chan struct{})
	hub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/brain/v1/watch":
			if watchAttempts.Add(1) == 1 {
				http.Error(w, "temporary", http.StatusServiceUnavailable)
				return
			}
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			_, _ = fmt.Fprint(w, "data: {\"seq\":0}\n\n")
			if f, ok := w.(http.Flusher); ok {
				f.Flush()
			}
			select {
			case <-r.Context().Done():
			case <-time.After(4 * time.Second):
			}
		case "/brain/v1/exchange":
			var in struct {
				Changes []Change `json:"changes"`
			}
			_ = json.NewDecoder(r.Body).Decode(&in)
			if len(in.Changes) > 0 {
				received.Add(int32(len(in.Changes)))
				close(watchReady)
			}
			_ = json.NewEncoder(w).Encode(page{Protocol: 1, Brain: brainID, Entries: []Entry{}})
		default:
			http.NotFound(w, r)
		}
	}))
	defer hub.Close()
	insertReplicaLink(t, m, project, brainID, replica, hub.URL, credential)
	stop := m.StartBackgroundSync(context.Background())
	defer stop()
	deadline := time.Now().Add(3 * time.Second)
	for watchAttempts.Load() < 2 && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	if watchAttempts.Load() < 2 {
		t.Fatalf("watch did not reconnect; attempts=%d", watchAttempts.Load())
	}
	link, err := m.link(project)
	if err != nil {
		t.Fatal(err)
	}
	id := uuid.NewString()
	if _, err = m.commit(context.Background(), project, link, "todo", id, json.RawMessage(`{"kind":"todo","title":"scheduled local change","status":"pending","position":1}`), "test", nil, false); err != nil {
		t.Fatal(err)
	}
	m.publish(project, brainID, replica, "local")
	select {
	case <-watchReady:
	case <-time.After(3 * time.Second):
		t.Fatal("scheduler did not exchange the local journal")
	}
	if received.Load() != 1 {
		t.Fatalf("hub received %d local changes, want 1", received.Load())
	}
	deadline = time.Now().Add(time.Second)
	var pending int
	for time.Now().Before(deadline) {
		if err := store.DB().QueryRow("SELECT count(*) FROM brain_events WHERE project=? AND brain=? AND pending=1", project, brainID).Scan(&pending); err != nil {
			t.Fatal(err)
		}
		if pending == 0 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if pending != 0 {
		t.Fatalf("pending=%d after scheduled exchange", pending)
	}
}

func TestBrainSchedulerMarksRevokedPeerAndStops(t *testing.T) {
	m, _, project := brainTestManager(t)
	brainID, replica := uuid.NewString(), uuid.NewString()
	credential := strings.Repeat("v", 43)
	var exchangeCalls atomic.Int32
	hub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/brain/v1/watch" {
			http.Error(w, "revoked", http.StatusForbidden)
			return
		}
		if r.URL.Path == "/brain/v1/exchange" {
			exchangeCalls.Add(1)
			http.Error(w, "revoked", http.StatusForbidden)
			return
		}
		http.NotFound(w, r)
	}))
	defer hub.Close()
	insertReplicaLink(t, m, project, brainID, replica, hub.URL, credential)
	stop := m.StartBackgroundSync(context.Background())
	defer stop()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		l, err := m.link(project)
		if err == nil && l.State == "revoked" {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	l, _ := m.link(project)
	t.Fatalf("revocation not reflected locally: state=%s exchanges=%d", l.State, exchangeCalls.Load())
}

func TestBrainRecoveryReplaysLocalChangesAfterRemoteBaseline(t *testing.T) {
	m, store, project := brainTestManager(t)
	brainID, replica := uuid.NewString(), uuid.NewString()
	credential := strings.Repeat("w", 43)
	remoteID := uuid.NewString()
	var replayed atomic.Int32
	remoteEvent := Change{Revision: uuid.NewString(), Origin: uuid.NewString(), Author: "hub", At: time.Now().UTC().Format(time.RFC3339Nano), Parents: []string{}, Kind: "todo", ID: remoteID, Value: json.RawMessage(`{"kind":"todo","title":"remote recovery","status":"pending","position":1}`)}
	hub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/brain/v1/exchange" {
			http.NotFound(w, r)
			return
		}
		var in struct {
			Cursor  int64    `json:"cursor"`
			Changes []Change `json:"changes"`
		}
		_ = json.NewDecoder(r.Body).Decode(&in)
		if len(in.Changes) > 0 {
			replayed.Add(int32(len(in.Changes)))
		}
		entries := []Entry{}
		if in.Cursor == 0 {
			entries = append(entries, Entry{Seq: 1, Event: remoteEvent})
		}
		_ = json.NewEncoder(w).Encode(page{Protocol: 1, Brain: brainID, Entries: entries})
	}))
	defer hub.Close()
	insertReplicaLink(t, m, project, brainID, replica, hub.URL, credential)
	_, _ = store.DB().Exec("UPDATE brain_links SET state='restore_required',cursor=7 WHERE project=?", project)
	link, _ := m.link(project)
	localID := uuid.NewString()
	localEvent := Change{Revision: uuid.NewString(), Origin: uuid.NewString(), Author: "old-peer", At: time.Now().UTC().Format(time.RFC3339Nano), Parents: []string{}, Kind: "todo", ID: localID, Value: json.RawMessage(`{"kind":"todo","title":"local recovery","status":"pending","position":2}`)}
	if err := m.append(project, brainID, localEvent, false, true); err != nil {
		t.Fatal(err)
	}
	ownedEvent := Change{Revision: uuid.NewString(), Origin: replica, Author: "replica", At: time.Now().UTC().Format(time.RFC3339Nano), Parents: []string{localEvent.Revision}, Kind: "todo", ID: localID, Value: json.RawMessage(`{"kind":"todo","title":"replica recovery","status":"pending","position":3}`)}
	if err := m.append(project, brainID, ownedEvent, false, true); err != nil {
		t.Fatal(err)
	}
	if _, err := m.recover(context.Background(), link); err != nil {
		t.Fatal(err)
	}
	var remoteTitle, localTitle string
	if err := store.DB().QueryRow("SELECT title FROM project_todos WHERE project_id=? AND id=?", project, remoteID).Scan(&remoteTitle); err != nil || remoteTitle != "remote recovery" {
		t.Fatalf("remote recovery title=%q err=%v", remoteTitle, err)
	}
	if err := store.DB().QueryRow("SELECT title FROM project_todos WHERE project_id=? AND id=?", project, localID).Scan(&localTitle); err != nil || localTitle != "replica recovery" {
		t.Fatalf("local recovery title=%q err=%v", localTitle, err)
	}
	var pending int
	if err := store.DB().QueryRow("SELECT count(*) FROM brain_events WHERE project=? AND brain=? AND pending=1", project, brainID).Scan(&pending); err != nil {
		t.Fatal(err)
	}
	if pending != 0 {
		t.Fatalf("replayed pending=%d; recovery exchange did not drain the journal", pending)
	}
	if replayed.Load() != 2 {
		t.Fatalf("hub received %d replayed local revisions, want 2", replayed.Load())
	}
}

func TestBrainSchedulerRetriesPendingPeerLeave(t *testing.T) {
	m, _, project := brainTestManager(t)
	brainID, replica := uuid.NewString(), uuid.NewString()
	credential := strings.Repeat("l", 43)
	var leaves atomic.Int32
	hub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/brain/v1/leave" {
			http.NotFound(w, r)
			return
		}
		if leaves.Add(1) == 1 {
			http.Error(w, "temporary", http.StatusServiceUnavailable)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]bool{"ok": true})
	}))
	defer hub.Close()
	insertReplicaLink(t, m, project, brainID, replica, hub.URL, credential)
	_, _ = m.db.Exec("UPDATE brain_links SET state='disconnecting' WHERE project=?", project)
	stop := m.StartBackgroundSync(context.Background())
	defer stop()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		_, err := m.link(project)
		if err != nil && leaves.Load() >= 2 {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	link, err := m.link(project)
	t.Fatalf("pending leave did not complete: link=%+v err=%v calls=%d", link, err, leaves.Load())
}
