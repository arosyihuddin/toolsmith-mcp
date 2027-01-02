package brain

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/arosyihuddin/toolsmith-mcp/backend-go/internal/database"
	"github.com/arosyihuddin/toolsmith-mcp/backend-go/internal/events"
	"github.com/google/uuid"
)

func brainTestManager(t *testing.T) (*Manager, *database.Store, string) {
	t.Helper()
	store, err := database.OpenPath(context.Background(), filepath.Join(t.TempDir(), "brain.db"))
	if err != nil {
		t.Fatal(err)
	}
	project := uuid.NewString()
	now := time.Now().UTC().Format(time.RFC3339Nano)
	if _, err := store.DB().Exec(`INSERT INTO projects(id,name,root,created_at,updated_at) VALUES(?,?,?,?,?)`, project, "test", t.TempDir(), now, now); err != nil {
		t.Fatal(err)
	}
	m := New(store.DB(), events.New())
	t.Cleanup(func() { _ = store.Close() })
	return m, store, project
}
func brainCall(m *Manager, method, path, body, token string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	rec := httptest.NewRecorder()
	if strings.HasPrefix(path, "/brain/v1/") {
		m.ServeHub(rec, req, strings.TrimPrefix(path, "/brain/v1/"))
	} else {
		parts := strings.Split(strings.Trim(path, "/"), "/")
		m.ServeProject(rec, req, parts[2], parts[4])
	}
	return rec
}
func decodeMap(t *testing.T, r *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var v map[string]any
	if e := json.Unmarshal(r.Body.Bytes(), &v); e != nil {
		t.Fatalf("decode %s: %v", r.Body.String(), e)
	}
	return v
}

func TestBrainStatusSerializesNullableSyncedAsStringOrNull(t *testing.T) {
	m, store, project := brainTestManager(t)
	created := brainCall(m, http.MethodPost, "/api/projects/"+project+"/brain/hub", `{"confirm":true,"categories":["knowledge"]}`, "")
	if created.Code != http.StatusOK {
		t.Fatalf("hub create %d %s", created.Code, created.Body.String())
	}

	status := brainCall(m, http.MethodGet, "/api/projects/"+project+"/brain/status", "", "")
	if status.Code != http.StatusOK {
		t.Fatalf("status with null synced %d %s", status.Code, status.Body.String())
	}
	body := decodeMap(t, status)
	if synced, ok := body["synced"]; !ok || synced != nil {
		t.Fatalf("synced should be JSON null, got %#v (%s)", synced, status.Body.String())
	}

	const syncedAt = "2027-01-01T08:15:31.123Z"
	if _, err := store.DB().Exec("UPDATE brain_links SET synced=? WHERE project=?", syncedAt, project); err != nil {
		t.Fatal(err)
	}
	status = brainCall(m, http.MethodGet, "/api/projects/"+project+"/brain/status", "", "")
	if status.Code != http.StatusOK {
		t.Fatalf("status with synced timestamp %d %s", status.Code, status.Body.String())
	}
	body = decodeMap(t, status)
	if synced, ok := body["synced"]; !ok || synced != syncedAt {
		t.Fatalf("synced should be ISO string %q, got %#v (%s)", syncedAt, synced, status.Body.String())
	}
	if strings.Contains(status.Body.String(), `"String"`) || strings.Contains(status.Body.String(), `"Valid"`) {
		t.Fatalf("sql.Null* internals leaked into status response: %s", status.Body.String())
	}
	if _, ok := body["checkpoint"]; ok {
		t.Fatalf("internal checkpoint must not be exposed: %s", status.Body.String())
	}
}

func TestBrainHubInvitePreviewJoinAndJournalExchange(t *testing.T) {
	m, store, project := brainTestManager(t)
	created := brainCall(m, http.MethodPost, "/api/projects/"+project+"/brain/hub", `{"confirm":true,"categories":["decision","knowledge"]}`, "")
	if created.Code != 200 {
		t.Fatalf("hub create %d %s", created.Code, created.Body.String())
	}
	state := decodeMap(t, created)
	brainID := state["brain"].(string)
	invite := brainCall(m, http.MethodPost, "/api/projects/"+project+"/brain/invite", `{}`, "")
	if invite.Code != 200 {
		t.Fatalf("invite %d %s", invite.Code, invite.Body.String())
	}
	inv := decodeMap(t, invite)
	key := inv["invitation"].(string)
	preview := brainCall(m, http.MethodPost, "/brain/v1/preview", `{"protocol":1,"brain":"`+brainID+`"}`, key)
	if preview.Code != 200 {
		t.Fatalf("preview %d %s", preview.Code, preview.Body.String())
	}
	replica := uuid.NewString()
	credential := strings.Repeat("x", 43)
	wrongCategories := brainCall(m, http.MethodPost, "/brain/v1/join", `{"protocol":1,"brain":"`+brainID+`","replica":"`+replica+`","credential":"`+credential+`","categories":["knowledge","summary"]}`, key)
	if wrongCategories.Code != 400 {
		t.Fatalf("different category set accepted: %d %s", wrongCategories.Code, wrongCategories.Body.String())
	}
	joined := brainCall(m, http.MethodPost, "/brain/v1/join", `{"protocol":1,"brain":"`+brainID+`","replica":"`+replica+`","credential":"`+credential+`","categories":["knowledge","decision"]}`, key)
	if joined.Code != 200 {
		t.Fatalf("join %d %s", joined.Code, joined.Body.String())
	}
	change := Change{Revision: uuid.NewString(), Origin: replica, Author: "replica", At: time.Now().UTC().Format(time.RFC3339Nano), Parents: []string{}, Kind: "knowledge", ID: uuid.NewString(), Value: json.RawMessage(`{"kind":"knowledge","text":"# Synced knowledge\n\nJournal entry"}`)}
	payload, _ := json.Marshal(map[string]any{"protocol": 1, "brain": brainID, "replica": replica, "cursor": 0, "checkpoint": nil, "changes": []Change{change}})
	exchange := brainCall(m, http.MethodPost, "/brain/v1/exchange", string(payload), credential)
	if exchange.Code != 200 {
		t.Fatalf("exchange %d %s", exchange.Code, exchange.Body.String())
	}
	var count int
	if err := store.DB().QueryRow("SELECT count(*) FROM brain_events WHERE project=? AND brain=? AND revision=? AND pending=0", project, brainID, change.Revision).Scan(&count); err != nil || count != 1 {
		t.Fatalf("journal persisted count=%d err=%v", count, err)
	}
	var content string
	if err := store.DB().QueryRow("SELECT content FROM brain_memory WHERE project=? AND id=?", project, change.ID).Scan(&content); err != nil || !strings.Contains(content, "Journal entry") {
		t.Fatalf("projection=%q err=%v", content, err)
	}
}

func TestBrainConflictDetectionAndResolutionRequiresCurrentTips(t *testing.T) {
	m, store, project := brainTestManager(t)
	created := brainCall(m, http.MethodPost, "/api/projects/"+project+"/brain/hub", `{"confirm":true,"categories":["knowledge"]}`, "")
	state := decodeMap(t, created)
	l, err := m.link(project)
	if err != nil {
		t.Fatal(err)
	}
	id := uuid.NewString()
	originA, originB := uuid.NewString(), uuid.NewString()
	now := time.Now().UTC().Format(time.RFC3339Nano)
	for _, v := range []struct{ origin, text string }{{originA, "# Alpha\n\nFirst"}, {originB, "# Beta\n\nSecond"}} {
		ev := Change{Revision: uuid.NewString(), Origin: v.origin, Author: "test", At: now, Parents: []string{}, Kind: "knowledge", ID: id, Value: json.RawMessage(`{"kind":"knowledge","text":"` + strings.ReplaceAll(v.text, "\n", "\\n") + `"}`)}
		if err := m.append(project, l.Brain, ev, false, true); err != nil {
			t.Fatal(err)
		}
	}
	conflicts, err := m.conflicts(l)
	if err != nil || len(conflicts) != 1 {
		t.Fatalf("conflicts=%v err=%v", conflicts, err)
	}
	var tips []Change
	if err := store.DB().QueryRow("SELECT payload FROM brain_events WHERE project=? AND brain=? AND item=? ORDER BY seq LIMIT 1", project, l.Brain, "knowledge:"+id).Scan(new(string)); err != nil {
		t.Fatal(err)
	}
	rows, err := store.DB().Query("SELECT payload FROM brain_events WHERE project=? AND brain=? AND item=?", project, l.Brain, "knowledge:"+id)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var raw string
		var ev Change
		if err := rows.Scan(&raw); err != nil {
			t.Fatal(err)
		}
		_ = json.Unmarshal([]byte(raw), &ev)
		tips = append(tips, ev)
	}
	rows.Close()
	parents := []string{tips[0].Revision, tips[1].Revision}
	value := json.RawMessage(`{"kind":"knowledge","text":"# Resolved\n\nMerged"}`)
	if _, err := m.commit(context.Background(), project, l, "knowledge", id, value, "Console", []string{tips[0].Revision}, true); err == nil {
		t.Fatal("stale conflict parents accepted")
	}
	if _, err := m.commit(context.Background(), project, l, "knowledge", id, value, "Console", parents, true); err != nil {
		t.Fatal(err)
	}
	conflicts, err = m.conflicts(l)
	if err != nil || len(conflicts) != 0 {
		t.Fatalf("conflicts after resolve=%v err=%v", conflicts, err)
	}
	_ = state
}

func TestBrainInvitationExpiresAndRejectsInvalidEndpoints(t *testing.T) {
	m, store, project := brainTestManager(t)
	_, err := store.DB().Exec(`INSERT INTO brain_links(project,brain,replica,mode,categories,state) VALUES(?,?,?,'hub','["knowledge"]','ready')`, project, uuid.NewString(), uuid.NewString())
	if err != nil {
		t.Fatal(err)
	}
	key := strings.Repeat("a", 43)
	_, err = store.DB().Exec("INSERT INTO brain_peers(digest,project,expires) VALUES(?,?,?)", digest(key), project, time.Now().Add(-time.Minute).UnixMilli())
	if err != nil {
		t.Fatal(err)
	}
	response := brainCall(m, http.MethodPost, "/brain/v1/preview", `{"protocol":1,"brain":"`+uuid.NewString()+`"}`, key)
	if response.Code != 403 {
		t.Fatalf("expired invitation status=%d body=%s", response.Code, response.Body.String())
	}
	for _, endpoint := range []string{"http://example.com", "https://user:pass@example.com", "https://example.com/path", "file:///tmp"} {
		if validEndpoint(endpoint) {
			t.Errorf("unsafe endpoint accepted: %s", endpoint)
		}
	}
	for _, endpoint := range []string{"https://hub.example", "http://127.0.0.1:48766", "http://192.168.1.2"} {
		if !validEndpoint(endpoint) {
			t.Errorf("valid endpoint rejected: %s", endpoint)
		}
	}
}

func TestBrainHubRejectsWritesFromPullOnlyReplica(t *testing.T) {
	m, _, project := brainTestManager(t)
	created := brainCall(m, http.MethodPost, "/api/projects/"+project+"/brain/hub", `{"confirm":true,"categories":["knowledge"]}`, "")
	if created.Code != http.StatusOK {
		t.Fatalf("hub status=%d body=%s", created.Code, created.Body.String())
	}
	brainID := decodeMap(t, created)["brain"].(string)
	invited := brainCall(m, http.MethodPost, "/api/projects/"+project+"/brain/invite", `{}`, "")
	if invited.Code != http.StatusOK {
		t.Fatalf("invite status=%d body=%s", invited.Code, invited.Body.String())
	}
	invitation := decodeMap(t, invited)["invitation"].(string)
	replica, credential := uuid.NewString(), strings.Repeat("c", 43)
	joined := brainCall(m, http.MethodPost, "/brain/v1/join", mustTestJSON(map[string]any{"protocol": 1, "brain": brainID, "replica": replica, "credential": credential, "categories": []string{"knowledge"}, "pullOnly": true}), invitation)
	if joined.Code != http.StatusOK {
		t.Fatalf("join status=%d body=%s", joined.Code, joined.Body.String())
	}
	change := Change{Revision: uuid.NewString(), Origin: replica, Author: "Dev", At: time.Now().UTC().Format(time.RFC3339Nano), Parents: []string{}, Kind: "knowledge", ID: uuid.NewString(), Value: json.RawMessage(`{"kind":"knowledge","text":"must not reach production"}`)}
	exchange := brainCall(m, http.MethodPost, "/brain/v1/exchange", mustTestJSON(map[string]any{"protocol": 1, "brain": brainID, "replica": replica, "cursor": 0, "changes": []Change{change}}), credential)
	if exchange.Code != http.StatusForbidden {
		t.Fatalf("pull-only hub accepted replica write: status=%d body=%s", exchange.Code, exchange.Body.String())
	}
}

func mustTestJSON(v any) string { raw, _ := json.Marshal(v); return string(raw) }

func TestBrainReplicaPairingAndManualSync(t *testing.T) {
	m, store, project := brainTestManager(t)
	brainID := uuid.NewString()
	invitation := strings.Repeat("i", 43)
	hub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			t.Errorf("method=%s", r.Method)
		}
		switch r.URL.Path {
		case "/brain/v1/preview":
			json.NewEncoder(w).Encode(map[string]any{"protocol": 1, "brain": brainID, "replica": uuid.NewString(), "categories": []string{"todo", "summary", "knowledge", "handoff", "decision"}, "counts": map[string]int{"summary": 1, "handoff": 36, "todo": 32, "decision": 8, "knowledge": 2}})
		case "/brain/v1/join":
			var input struct {
				Categories []string `json:"categories"`
			}
			_ = json.NewDecoder(r.Body).Decode(&input)
			if !sameOrderedStringsForTest(input.Categories, []string{"todo", "summary", "knowledge", "handoff", "decision"}) {
				http.Error(w, "hub category order was not preserved", http.StatusBadRequest)
				return
			}
			json.NewEncoder(w).Encode(map[string]any{"protocol": 1, "brain": brainID})
		case "/brain/v1/exchange":
			json.NewEncoder(w).Encode(page{Protocol: 1, Brain: brainID, Entries: []Entry{}, More: false})
		default:
			http.NotFound(w, r)
		}
	}))
	defer hub.Close()
	body, _ := json.Marshal(map[string]any{"confirm": true, "endpoint": hub.URL, "brain": brainID, "invitation": invitation, "categories": []string{"summary", "handoff", "todo", "decision", "knowledge"}})
	joined := brainCall(m, http.MethodPost, "/api/projects/"+project+"/brain/join", string(body), "")
	if joined.Code != 200 {
		t.Fatalf("join status=%d body=%s", joined.Code, joined.Body.String())
	}
	state := decodeMap(t, joined)
	if state["mode"] != "replica" || state["state"] != "ready" {
		t.Fatalf("replica status=%v", state)
	}
	var links int
	if err := store.DB().QueryRow("SELECT count(*) FROM brain_links WHERE project=? AND mode='replica'", project).Scan(&links); err != nil || links != 1 {
		t.Fatalf("replica link count=%d err=%v", links, err)
	}
}

func TestBrainTwoWayRePairUsesHubBaselineAndSyncsNewChangesBothWays(t *testing.T) {
	hubManager, hubStore, hubProject := brainTestManager(t)
	replicaManager, replicaStore, replicaProject := brainTestManager(t)
	now := time.Now().UTC().Format(time.RFC3339Nano)
	sharedTodoID := uuid.NewString()
	if _, err := hubStore.DB().Exec("UPDATE projects SET summary=? WHERE id=?", "Authoritative hub summary", hubProject); err != nil {
		t.Fatal(err)
	}
	if _, err := hubStore.DB().Exec(`INSERT INTO project_todos(id,project_id,title,status,position,created_at,updated_at) VALUES(?,?,?,?,?,?,?)`, sharedTodoID, hubProject, "Hub copy", "pending", 1, now, now); err != nil {
		t.Fatal(err)
	}
	created := brainCall(hubManager, http.MethodPost, "/api/projects/"+hubProject+"/brain/hub", `{"confirm":true,"categories":["summary","todo","knowledge"]}`, "")
	if created.Code != http.StatusOK {
		t.Fatalf("hub create=%d %s", created.Code, created.Body.String())
	}
	hubState := decodeMap(t, created)
	brainID := hubState["brain"].(string)

	// The replica already contains a local copy of the same project data.
	// It must be treated as baseline, not as changes authored after pairing.
	if _, err := replicaStore.DB().Exec("UPDATE projects SET summary=? WHERE id=?", "Stale local summary", replicaProject); err != nil {
		t.Fatal(err)
	}
	if _, err := replicaStore.DB().Exec(`INSERT INTO project_todos(id,project_id,title,status,position,created_at,updated_at) VALUES(?,?,?,?,?,?,?)`, sharedTodoID, replicaProject, "Stale local todo", "pending", 1, now, now); err != nil {
		t.Fatal(err)
	}
	// Model the exact live failure: a previous seedSnapshot left the hub's
	// revisions in this replica journal as pending=1 before re-pairing.
	hubLink, err := hubManager.link(hubProject)
	if err != nil {
		t.Fatal(err)
	}
	baseline, err := hubManager.journalPage(hubLink, 0, false)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range baseline.Entries {
		if err := replicaManager.append(replicaProject, brainID, entry.Event, true, true); err != nil {
			t.Fatalf("seed stale pending baseline: %v", err)
		}
	}
	var stalePending int
	if err := replicaStore.DB().QueryRow("SELECT count(*) FROM brain_events WHERE project=? AND brain=? AND pending=1", replicaProject, brainID).Scan(&stalePending); err != nil || stalePending == 0 {
		t.Fatalf("test did not create stale pending baseline: count=%d err=%v", stalePending, err)
	}

	invite := brainCall(hubManager, http.MethodPost, "/api/projects/"+hubProject+"/brain/invite", `{}`, "")
	if invite.Code != http.StatusOK {
		t.Fatalf("invite=%d %s", invite.Code, invite.Body.String())
	}
	invitation := decodeMap(t, invite)["invitation"].(string)
	hub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rec := httptest.NewRecorder()
		hubManager.ServeHub(rec, r, strings.TrimPrefix(r.URL.Path, "/brain/v1/"))
		if rec.Code < 200 || rec.Code >= 300 {
			t.Errorf("hub %s status=%d body=%s", r.URL.Path, rec.Code, rec.Body.String())
		}
		for k, values := range rec.Header() {
			for _, value := range values {
				w.Header().Add(k, value)
			}
		}
		w.WriteHeader(rec.Code)
		_, _ = w.Write(rec.Body.Bytes())
	}))
	defer hub.Close()
	body, _ := json.Marshal(map[string]any{"confirm": true, "endpoint": hub.URL, "brain": brainID, "invitation": invitation, "categories": []string{"summary", "todo", "knowledge"}, "pullOnly": false})
	joined := brainCall(replicaManager, http.MethodPost, "/api/projects/"+replicaProject+"/brain/join", string(body), "")
	if joined.Code != http.StatusOK {
		t.Fatalf("two-way re-pair=%d %s", joined.Code, joined.Body.String())
	}
	link, err := replicaManager.link(replicaProject)
	if err != nil {
		t.Fatal(err)
	}
	if link.PullOnly {
		t.Fatalf("expected two-way link, link=%+v", link)
	}
	var pending int
	if err := replicaStore.DB().QueryRow("SELECT count(*) FROM brain_events WHERE project=? AND brain=? AND pending=1", replicaProject, brainID).Scan(&pending); err != nil || pending != 0 {
		t.Fatalf("pairing exported local baseline: pending=%d err=%v", pending, err)
	}
	var summary string
	if err := replicaStore.DB().QueryRow("SELECT summary FROM projects WHERE id=?", replicaProject).Scan(&summary); err != nil || summary != "Authoritative hub summary" {
		t.Fatalf("hub summary not applied: %q err=%v", summary, err)
	}
	var title string
	if err := replicaStore.DB().QueryRow("SELECT title FROM project_todos WHERE project_id=? AND id=?", replicaProject, sharedTodoID).Scan(&title); err != nil || title != "Hub copy" {
		t.Fatalf("hub todo not applied: %q err=%v", title, err)
	}
	conflicts, err := replicaManager.conflictCount(link)
	if err != nil || conflicts != 0 {
		t.Fatalf("false conflicts=%d err=%v", conflicts, err)
	}

	// A real change made after pairing must flow from replica to hub.
	localID := uuid.NewString()
	localRevision, err := replicaManager.commit(context.Background(), replicaProject, link, "todo", localID, json.RawMessage(`{"kind":"todo","title":"New replica task","status":"pending","position":2}`), "replica", nil, false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = replicaManager.sync(context.Background(), link); err != nil {
		t.Fatalf("replica -> hub sync: %v", err)
	}
	var received int
	if err := hubStore.DB().QueryRow("SELECT count(*) FROM brain_events WHERE project=? AND brain=? AND revision=?", hubProject, brainID, localRevision).Scan(&received); err != nil || received != 1 {
		t.Fatalf("replica change not received exactly once: count=%d err=%v", received, err)
	}

	// A subsequent hub change must flow back to the replica.
	hubLink, err = hubManager.link(hubProject)
	if err != nil {
		t.Fatal(err)
	}
	remoteID := uuid.NewString()
	_, err = hubManager.commit(context.Background(), hubProject, hubLink, "knowledge", remoteID, json.RawMessage(`{"kind":"knowledge","text":"# Hub update\n\nReceived by replica"}`), "hub", nil, false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = replicaManager.sync(context.Background(), link); err != nil {
		t.Fatalf("hub -> replica sync: %v", err)
	}
	var content string
	if err := replicaStore.DB().QueryRow("SELECT content FROM brain_memory WHERE project=? AND id=?", replicaProject, remoteID).Scan(&content); err != nil || !strings.Contains(content, "Received by replica") {
		t.Fatalf("hub change not received: content=%q err=%v", content, err)
	}
	conflicts, err = replicaManager.conflictCount(link)
	if err != nil || conflicts != 0 {
		t.Fatalf("conflicts after bidirectional sync=%d err=%v", conflicts, err)
	}
}

func TestBrainPullOnlyReplicaNeverPushesLocalChanges(t *testing.T) {
	m, _, project := brainTestManager(t)
	brainID := uuid.NewString()
	invitation := strings.Repeat("p", 43)
	receivedChanges := -1
	hub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/brain/v1/preview":
			json.NewEncoder(w).Encode(map[string]any{"protocol": 1, "brain": brainID, "categories": []string{"summary"}})
		case "/brain/v1/join":
			json.NewEncoder(w).Encode(map[string]any{"protocol": 1, "brain": brainID})
		case "/brain/v1/exchange":
			var input struct {
				Changes []Change `json:"changes"`
			}
			_ = json.NewDecoder(r.Body).Decode(&input)
			receivedChanges = len(input.Changes)
			json.NewEncoder(w).Encode(page{Protocol: 1, Brain: brainID, Entries: []Entry{}})
		default:
			http.NotFound(w, r)
		}
	}))
	defer hub.Close()
	body, _ := json.Marshal(map[string]any{"confirm": true, "endpoint": hub.URL, "brain": brainID, "invitation": invitation, "categories": []string{"summary"}, "pullOnly": true})
	joined := brainCall(m, http.MethodPost, "/api/projects/"+project+"/brain/join", string(body), "")
	if joined.Code != http.StatusOK {
		t.Fatalf("join status=%d body=%s", joined.Code, joined.Body.String())
	}
	link, err := m.link(project)
	if err != nil {
		t.Fatal(err)
	}
	if !link.PullOnly {
		t.Fatal("pull_only was not persisted")
	}
	ev := Change{Revision: uuid.NewString(), Origin: uuid.NewString(), Author: "local", At: time.Now().UTC().Format(time.RFC3339Nano), Parents: []string{}, Kind: "summary", ID: "summary", Value: json.RawMessage(`{"kind":"summary","text":"local"}`)}
	if err := m.append(project, brainID, ev, true, false); err != nil {
		t.Fatal(err)
	}
	if _, err := m.commit(context.Background(), project, link, "summary", "summary", json.RawMessage(`{"kind":"summary","text":"blocked"}`), "Console", nil, false); err == nil {
		t.Fatal("pull-only replica accepted a local shared write")
	}
	if _, err := m.sync(context.Background(), link); err != nil {
		t.Fatal(err)
	}
	if receivedChanges != 0 {
		t.Fatalf("replica pushed %d changes to hub", receivedChanges)
	}
}

func TestBrainHubCanRevokeReplicaAccess(t *testing.T) {
	m, store, project := brainTestManager(t)
	created := brainCall(m, http.MethodPost, "/api/projects/"+project+"/brain/hub", `{"confirm":true,"categories":["knowledge"]}`, "")
	if created.Code != http.StatusOK {
		t.Fatalf("hub status=%d body=%s", created.Code, created.Body.String())
	}
	state := decodeMap(t, created)
	replica := uuid.NewString()
	key := strings.Repeat("r", 43)
	if _, err := store.DB().Exec("INSERT INTO brain_peers(digest,project,replica,revoked) VALUES(?,?,?,0)", digest(key), project, replica); err != nil {
		t.Fatal(err)
	}
	revoked := brainCall(m, http.MethodPost, "/api/projects/"+project+"/brain/revoke", `{"replica":"`+replica+`"}`, "")
	if revoked.Code != http.StatusOK {
		t.Fatalf("revoke status=%d body=%s", revoked.Code, revoked.Body.String())
	}
	var flag int
	if err := store.DB().QueryRow("SELECT revoked FROM brain_peers WHERE project=? AND replica=?", project, replica).Scan(&flag); err != nil || flag != 1 {
		t.Fatalf("revoked=%d err=%v", flag, err)
	}
	_ = state
}

func TestBrainHubCreationSeedsSelectedProjectSnapshot(t *testing.T) {
	m, store, project := brainTestManager(t)
	now := time.Now().UTC().Format(time.RFC3339Nano)
	_, err := store.DB().Exec("UPDATE projects SET summary='Project summary' WHERE id=?", project)
	if err != nil {
		t.Fatal(err)
	}
	_, err = store.DB().Exec(`INSERT INTO project_todos(id,project_id,title,status,position,created_at,updated_at) VALUES(?,?,?,?,?,?,?)`, uuid.NewString(), project, "Snapshot todo", "pending", 1, now, now)
	if err != nil {
		t.Fatal(err)
	}
	_, err = store.DB().Exec(`INSERT INTO project_notes(id,project_id,kind,agent,summary,done,next,files,pinned,created_at,updated_at) VALUES(?,?,'handoff','test','Snapshot handoff','[]','[]','[]',0,?,?)`, uuid.NewString(), project, now, now)
	if err != nil {
		t.Fatal(err)
	}
	_, err = store.DB().Exec(`INSERT INTO brain_memory(project,id,kind,content,revision,author,updated,title,status) VALUES(?,?,?,?,?,?,?,?,?)`, project, uuid.NewString(), "knowledge", "# Existing knowledge\n\nBody", uuid.NewString(), "test", now, "Existing knowledge", "active")
	if err != nil {
		t.Fatal(err)
	}
	created := brainCall(m, http.MethodPost, "/api/projects/"+project+"/brain/hub", `{"confirm":true,"categories":["summary","todo","handoff","knowledge"]}`, "")
	if created.Code != 200 {
		t.Fatalf("hub create=%d %s", created.Code, created.Body.String())
	}
	state := decodeMap(t, created)
	var count int
	if err := store.DB().QueryRow("SELECT count(*) FROM brain_events WHERE project=? AND brain=?", project, state["brain"]).Scan(&count); err != nil || count != 4 {
		t.Fatalf("snapshot journal count=%d err=%v", count, err)
	}
}

func TestBrainMemoryPostCreateUpdateDelete(t *testing.T) {
	m, store, project := brainTestManager(t)
	created := brainCall(m, http.MethodPost, "/api/projects/"+project+"/brain/memory", `{"kind":"knowledge","text":"Initial body"}`, "")
	if created.Code != http.StatusOK {
		t.Fatalf("create status=%d body=%s", created.Code, created.Body.String())
	}
	createdBody := decodeMap(t, created)
	id, _ := createdBody["id"].(string)
	revision, _ := createdBody["revision"].(string)
	if !validUUID(id) || !validUUID(revision) {
		t.Fatalf("create response missing id/revision: %#v", createdBody)
	}
	var title, content, author string
	if err := store.DB().QueryRow("SELECT title,content,author FROM brain_memory WHERE project=? AND id=?", project, id).Scan(&title, &content, &author); err != nil {
		t.Fatal(err)
	}
	if title != "Initial body" || !strings.Contains(content, "Initial body") || author != "Console" {
		t.Fatalf("created memory title=%q content=%q author=%q", title, content, author)
	}

	updated := brainCall(m, http.MethodPost, "/api/projects/"+project+"/brain/memory", `{"id":"`+id+`","revision":"`+revision+`","kind":"knowledge","title":"Updated title","status":"stale","text":"Updated body"}`, "")
	if updated.Code != http.StatusOK {
		t.Fatalf("update status=%d body=%s", updated.Code, updated.Body.String())
	}
	updatedBody := decodeMap(t, updated)
	updatedRevision, _ := updatedBody["revision"].(string)
	if updatedBody["id"] != id || !validUUID(updatedRevision) || updatedRevision == revision {
		t.Fatalf("unexpected update response: %#v", updatedBody)
	}
	var status string
	if err := store.DB().QueryRow("SELECT title,content,status FROM brain_memory WHERE project=? AND id=?", project, id).Scan(&title, &content, &status); err != nil {
		t.Fatal(err)
	}
	if title != "Updated title" || !strings.Contains(content, "Updated body") || status != "stale" {
		t.Fatalf("updated memory title=%q content=%q status=%q", title, content, status)
	}
	staleUpdate := brainCall(m, http.MethodPost, "/api/projects/"+project+"/brain/memory", `{"id":"`+id+`","revision":"`+revision+`","kind":"knowledge","title":"Stale overwrite","text":"Must be rejected"}`, "")
	if staleUpdate.Code != http.StatusConflict {
		t.Fatalf("stale revision status=%d body=%s", staleUpdate.Code, staleUpdate.Body.String())
	}
	retained := brainCall(m, http.MethodPost, "/api/projects/"+project+"/brain/memory", `{"id":"`+id+`","revision":"`+updatedRevision+`","kind":"knowledge","text":"Body only update"}`, "")
	if retained.Code != http.StatusOK {
		t.Fatalf("partial update status=%d body=%s", retained.Code, retained.Body.String())
	}
	retainedRevision := decodeMap(t, retained)["revision"].(string)
	if err := store.DB().QueryRow("SELECT title,status FROM brain_memory WHERE project=? AND id=?", project, id).Scan(&title, &status); err != nil {
		t.Fatal(err)
	}
	if title != "Updated title" || status != "stale" {
		t.Fatalf("partial update did not retain title/status: title=%q status=%q", title, status)
	}

	deleted := brainCall(m, http.MethodPost, "/api/projects/"+project+"/brain/memory", `{"id":"`+id+`","revision":"`+retainedRevision+`","kind":"knowledge","text":null}`, "")
	if deleted.Code != http.StatusOK {
		t.Fatalf("delete status=%d body=%s", deleted.Code, deleted.Body.String())
	}
	deletedBody := decodeMap(t, deleted)
	if deletedBody["id"] != id || !validUUID(deletedBody["revision"].(string)) {
		t.Fatalf("unexpected delete response: %#v", deletedBody)
	}
	var count int
	if err := store.DB().QueryRow("SELECT count(*) FROM brain_memory WHERE project=? AND id=?", project, id).Scan(&count); err != nil || count != 0 {
		t.Fatalf("deleted memory count=%d err=%v", count, err)
	}
	if err := store.DB().QueryRow("SELECT count(*) FROM brain_events WHERE project=? AND item=?", project, "knowledge:"+id).Scan(&count); err != nil || count != 4 {
		t.Fatalf("memory journal event count=%d err=%v", count, err)
	}
}

func TestBrainMemoryPostPublishesAndJournalsForLinkedProject(t *testing.T) {
	m, store, project := brainTestManager(t)
	linked := brainCall(m, http.MethodPost, "/api/projects/"+project+"/brain/hub", `{"confirm":true,"categories":["knowledge"]}`, "")
	if linked.Code != http.StatusOK {
		t.Fatalf("hub create status=%d body=%s", linked.Code, linked.Body.String())
	}
	link := decodeMap(t, linked)
	brainID := link["brain"].(string)
	changes, unsubscribe := m.bus.SubscribeBrain()
	defer unsubscribe()

	created := brainCall(m, http.MethodPost, "/api/projects/"+project+"/brain/memory", `{"kind":"knowledge","title":"Linked memory","text":"Shared through Brain"}`, "")
	if created.Code != http.StatusOK {
		t.Fatalf("create status=%d body=%s", created.Code, created.Body.String())
	}
	response := decodeMap(t, created)
	id := response["id"].(string)
	revision := response["revision"].(string)
	var count int
	if err := store.DB().QueryRow("SELECT count(*) FROM brain_events WHERE project=? AND brain=? AND item=? AND revision=? AND pending=0", project, brainID, "knowledge:"+id, revision).Scan(&count); err != nil || count != 1 {
		t.Fatalf("linked journal count=%d err=%v", count, err)
	}
	select {
	case change := <-changes:
		if change.Project != project || change.Brain != brainID || change.Source != "local" {
			t.Fatalf("unexpected Brain event: %#v", change)
		}
	default:
		t.Fatal("linked memory write did not publish a Brain change")
	}
	if err := store.DB().QueryRow("SELECT count(*) FROM project_activity WHERE project_id=? AND action='brain_memory' AND detail=?", project, "knowledge:"+id).Scan(&count); err != nil || count != 1 {
		t.Fatalf("memory audit count=%d err=%v", count, err)
	}
}

func TestBrainMemoryPostRejectsInvalidKind(t *testing.T) {
	m, store, project := brainTestManager(t)
	response := brainCall(m, http.MethodPost, "/api/projects/"+project+"/brain/memory", `{"kind":"summary","title":"Invalid","text":"Body"}`, "")
	if response.Code != http.StatusBadRequest {
		t.Fatalf("invalid kind status=%d body=%s", response.Code, response.Body.String())
	}
	var count int
	if err := store.DB().QueryRow("SELECT count(*) FROM brain_memory WHERE project=?", project).Scan(&count); err != nil || count != 0 {
		t.Fatalf("invalid kind wrote memory count=%d err=%v", count, err)
	}
}

func TestBrainMemorySearchUsesProjectFTSRanking(t *testing.T) {
	m, store, project := brainTestManager(t)
	now := time.Now().UTC().Format(time.RFC3339Nano)
	rows := []struct{ title, body string }{
		{"TailRemote pairing architecture", "Direct Network session cookie and viewer proxy details"},
		{"Unrelated terminal notes", "PTY resize and process cleanup"},
	}
	for _, row := range rows {
		_, err := store.DB().Exec(`INSERT INTO brain_memory(project,id,kind,content,revision,author,updated,title,status) VALUES(?,?,?,?,?,?,?,?,?)`, project, uuid.NewString(), "knowledge", row.title+"\n\n"+row.body, uuid.NewString(), func() string {
			if row.title == "TailRemote pairing architecture" {
				return "toolsmith-go"
			}
			return "test"
		}(), now, row.title, "active")
		if err != nil {
			t.Fatal(err)
		}
	}
	req := httptest.NewRequest(http.MethodGet, "/api/projects/"+project+"/brain/memory?q=TailRemote+pairing", nil)
	rec := httptest.NewRecorder()
	m.ServeProject(rec, req, project, "memory")
	if rec.Code != http.StatusOK {
		t.Fatalf("search=%d %s", rec.Code, rec.Body.String())
	}
	result := decodeMap(t, rec)
	items, _ := result["items"].([]any)
	if len(items) != 1 {
		t.Fatalf("items=%#v", result["items"])
	}
	item, _ := items[0].(map[string]any)
	if item["title"] != "TailRemote pairing architecture" || item["snippet"] == nil || item["score"] == nil {
		t.Fatalf("FTS result=%#v", item)
	}
	if item["author"] != "toolsmith" {
		t.Fatalf("display author=%v", item["author"])
	}
	var persistedAuthor string
	if err := store.DB().QueryRow("SELECT author FROM brain_memory WHERE project=? AND title=?", project, "TailRemote pairing architecture").Scan(&persistedAuthor); err != nil {
		t.Fatal(err)
	}
	if persistedAuthor != "toolsmith-go" {
		t.Fatalf("persisted Brain author=%q", persistedAuthor)
	}
}

func TestBrainJournalRejectsMalformedContentAndDuplicateParents(t *testing.T) {
	m, _, project := brainTestManager(t)
	id := uuid.NewString()
	origin := uuid.NewString()
	now := time.Now().UTC().Format(time.RFC3339Nano)
	bad := []Change{
		{Revision: uuid.NewString(), Origin: origin, Author: "test", At: now, Parents: []string{}, Kind: "knowledge", ID: id, Value: json.RawMessage(`{"kind":"todo","title":"wrong kind","status":"pending","position":0}`)},
		{Revision: uuid.NewString(), Origin: origin, Author: "test", At: now, Parents: []string{id, id}, Kind: "knowledge", ID: id, Value: json.RawMessage(`{"kind":"knowledge","text":"bad parents"}`)},
		{Revision: uuid.NewString(), Origin: origin, Author: "test", At: now, Parents: []string{}, Kind: "knowledge", ID: id, Value: json.RawMessage(`{"kind":"knowledge","text":""}`)},
	}
	for i, event := range bad {
		if err := m.append(project, "local", event, false, true); err == nil {
			t.Errorf("malformed event %d accepted", i)
		}
	}
}

func sameOrderedStringsForTest(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// This fixture intentionally follows the production Bun hub's zod wire schema,
// rather than calling the Go ServeHub implementation on both sides.
func TestBrainExchangeMatchesProductionBunHubWireFormat(t *testing.T) {
	m, store, project := brainTestManager(t)
	brainID, replicaID := uuid.NewString(), uuid.NewString()
	legacyTodoID := "0123456789abcdef0123456789abcdef"
	now := time.Now().UTC().Format(time.RFC3339Nano)
	if _, err := store.DB().Exec("INSERT INTO brain_links(project,brain,replica,mode,categories,endpoint,credential,cursor,state,pull_only) VALUES(?,?,?,'replica',?,?,?,0,'ready',0)", project, brainID, replicaID, `["todo"]`, "https://hub.example", strings.Repeat("k", 43)); err != nil {
		t.Fatal(err)
	}
	if _, err := store.DB().Exec("INSERT INTO project_todos(id,project_id,title,status,position,created_at,updated_at) VALUES(?,?,?,'pending',1,?,?)", legacyTodoID, project, "TES2-DARI-DEV-20270101", now, now); err != nil {
		t.Fatal(err)
	}
	legacy := Change{Revision: uuid.NewString(), Origin: replicaID, Author: "toolsmith-go", At: now, Parents: []string{}, Kind: "todo", ID: legacyTodoID, Value: json.RawMessage(`{"kind":"todo","title":"TES2-DARI-DEV-20270101","status":"pending","position":1}`)}
	if err := m.append(project, brainID, legacy, true, false); err != nil {
		t.Fatal(err)
	}
	remoteID := uuid.NewString()
	remoteEvent := Change{Revision: uuid.NewString(), Origin: uuid.NewString(), Author: "production-bun", At: now, Parents: []string{}, Kind: "todo", ID: remoteID, Value: json.RawMessage(`{"kind":"todo","title":"TES2-DARI-PROD-20270101","status":"pending","position":2}`)}
	var received Change
	var requestFields map[string]json.RawMessage
	hub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/brain/v1/exchange" || r.Header.Get("Authorization") != "Bearer "+strings.Repeat("k", 43) {
			http.Error(w, "invalid Bun hub request", http.StatusForbidden)
			return
		}
		if err := json.NewDecoder(r.Body).Decode(&requestFields); err != nil {
			http.Error(w, "invalid JSON", 400)
			return
		}
		var protocol int
		var gotBrain, gotReplica string
		var cursor int64
		var changes []Change
		_ = json.Unmarshal(requestFields["protocol"], &protocol)
		_ = json.Unmarshal(requestFields["brain"], &gotBrain)
		_ = json.Unmarshal(requestFields["replica"], &gotReplica)
		_ = json.Unmarshal(requestFields["cursor"], &cursor)
		_ = json.Unmarshal(requestFields["changes"], &changes)
		if protocol != 1 || gotBrain != brainID || gotReplica != replicaID || cursor != 0 || string(requestFields["checkpoint"]) != "null" || len(changes) != 1 {
			http.Error(w, "Bun exchange schema mismatch", 400)
			return
		}
		received = changes[0]
		parsed, err := uuid.Parse(received.ID)
		if err != nil || parsed.String() != received.ID || received.Kind != "todo" || received.Value == nil {
			http.Error(w, "Bun event schema rejected id/value", 422)
			return
		}
		json.NewEncoder(w).Encode(page{Protocol: 1, Brain: brainID, Entries: []Entry{{Seq: 1, Event: remoteEvent}}, More: false})
	}))
	defer hub.Close()
	link, err := m.link(project)
	if err != nil {
		t.Fatal(err)
	}
	link.Endpoint = hub.URL
	if _, err = store.DB().Exec("UPDATE brain_links SET endpoint=? WHERE project=?", hub.URL, project); err != nil {
		t.Fatal(err)
	}
	if _, err = m.sync(context.Background(), link); err != nil {
		t.Fatalf("Bun-compatible exchange: %v", err)
	}
	if received.ID == legacyTodoID || received.ID == "" {
		t.Fatalf("legacy item ID was not upgraded for Bun: %+v", received)
	}
	var localID string
	if err := store.DB().QueryRow("SELECT id FROM project_todos WHERE project_id=? AND title=?", project, "TES2-DARI-DEV-20270101").Scan(&localID); err != nil {
		t.Fatalf("legacy todo was not preserved: %v", err)
	}
	if parsed, err := uuid.Parse(localID); err != nil || parsed.String() != localID {
		t.Fatalf("local todo ID not canonical UUID: %q (%v)", localID, err)
	}
	var remoteTitle string
	if err := store.DB().QueryRow("SELECT title FROM project_todos WHERE project_id=? AND id=?", project, remoteID).Scan(&remoteTitle); err != nil || remoteTitle != "TES2-DARI-PROD-20270101" {
		t.Fatalf("production todo not applied: title=%q err=%v", remoteTitle, err)
	}
	var pending int
	if err := store.DB().QueryRow("SELECT count(*) FROM brain_events WHERE project=? AND brain=? AND pending=1", project, brainID).Scan(&pending); err != nil || pending != 0 {
		t.Fatalf("pending=%d err=%v", pending, err)
	}
	var protocol int
	if err := json.Unmarshal(requestFields["protocol"], &protocol); err != nil || protocol != 1 {
		t.Fatalf("missing protocol 1: %s", requestFields["protocol"])
	}
}

func TestBrainPullFromProductionBunAfterNonZeroCursor(t *testing.T) {
	m, store, project := brainTestManager(t)
	brainID, replicaID := uuid.NewString(), uuid.NewString()
	credential := strings.Repeat("p", 43)
	now := time.Now().UTC().Format(time.RFC3339Nano)
	if _, err := store.DB().Exec("INSERT INTO brain_links(project,brain,replica,mode,categories,endpoint,credential,cursor,checkpoint,state,pull_only) VALUES(?,?,?,'replica',?,?,?,80,?,'ready',0)", project, brainID, replicaID, "[\"todo\"]", "https://hub.example", credential, uuid.NewString()); err != nil {
		t.Fatal(err)
	}
	ownID := uuid.NewString()
	own := Change{Revision: uuid.NewString(), Origin: replicaID, Author: "toolsmith-go", At: now, Parents: []string{}, Kind: "todo", ID: ownID, Value: json.RawMessage("{\"kind\":\"todo\",\"position\":1,\"status\":\"pending\",\"title\":\"TES2-DARI-DEV-20270101\"}")}
	if err := m.append(project, brainID, own, false, false); err != nil {
		t.Fatal(err)
	}
	productionA := Change{Revision: uuid.NewString(), Origin: uuid.NewString(), Author: "production-bun", At: now, Parents: []string{}, Kind: "todo", ID: uuid.NewString(), Value: json.RawMessage("{\"kind\":\"todo\",\"title\":\"TES2-DARI-PROD-20270101\",\"status\":\"pending\",\"position\":2}")}
	productionB := Change{Revision: uuid.NewString(), Origin: uuid.NewString(), Author: "production-bun", At: now, Parents: []string{}, Kind: "todo", ID: uuid.NewString(), Value: json.RawMessage("{\"kind\":\"todo\",\"title\":\"TES3-DARI-PROD-20270101\",\"status\":\"pending\",\"position\":3}")}
	var gotCursor int64
	hub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/brain/v1/exchange" || r.Header.Get("Authorization") != "Bearer "+credential {
			http.Error(w, "unauthorized", 403)
			return
		}
		var req map[string]json.RawMessage
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, "bad request", 400)
			return
		}
		var protocol int
		var brain, replica string
		var cursor int64
		var changes []Change
		_ = json.Unmarshal(req["protocol"], &protocol)
		_ = json.Unmarshal(req["brain"], &brain)
		_ = json.Unmarshal(req["replica"], &replica)
		_ = json.Unmarshal(req["cursor"], &cursor)
		_ = json.Unmarshal(req["changes"], &changes)
		if protocol != 1 || brain != brainID || replica != replicaID || cursor != 80 || len(changes) != 0 {
			http.Error(w, "Bun request schema mismatch", 400)
			return
		}
		gotCursor = cursor
		json.NewEncoder(w).Encode(map[string]any{"protocol": 1, "brain": brainID, "entries": []any{
			map[string]any{"seq": 81, "event": own},
			map[string]any{"seq": 82, "event": productionA},
			map[string]any{"seq": 83, "event": productionB},
		}, "more": false})
	}))
	defer hub.Close()
	if _, err := store.DB().Exec("UPDATE brain_links SET endpoint=? WHERE project=?", hub.URL, project); err != nil {
		t.Fatal(err)
	}
	link, err := m.link(project)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = m.sync(context.Background(), link); err != nil {
		t.Fatalf("Bun inbound exchange failed: %v", err)
	}
	if gotCursor != 80 {
		t.Fatalf("request cursor=%d", gotCursor)
	}
	for _, title := range []string{"TES2-DARI-PROD-20270101", "TES3-DARI-PROD-20270101"} {
		var count int
		if err := store.DB().QueryRow("SELECT count(*) FROM project_todos WHERE project_id=? AND title=?", project, title).Scan(&count); err != nil || count != 1 {
			t.Fatalf("production todo %q count=%d err=%v", title, count, err)
		}
	}
	var cursor int64
	if err := store.DB().QueryRow("SELECT cursor FROM brain_links WHERE project=?", project).Scan(&cursor); err != nil || cursor != 83 {
		t.Fatalf("cursor=%d err=%v", cursor, err)
	}
}
