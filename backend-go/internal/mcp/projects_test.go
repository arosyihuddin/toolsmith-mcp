package mcp

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/arosyihuddin/toolsmith-mcp/backend-go/internal/brain"
	"github.com/arosyihuddin/toolsmith-mcp/backend-go/internal/database"
	"github.com/arosyihuddin/toolsmith-mcp/backend-go/internal/events"
)

func TestProjectToolsCRUDAndSearchOnTemporaryDatabase(t *testing.T) {
	ctx := context.Background()
	workspace := t.TempDir()
	store, err := database.OpenPath(ctx, filepath.Join(t.TempDir(), "project.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	registry, err := RegisterCoreTools(ToolConfig{Workspace: workspace, DB: store.DB()})
	if err != nil {
		t.Fatal(err)
	}
	call := func(name string, args map[string]any) any {
		t.Helper()
		value, e := registry.Call(ctx, name, args)
		if e != nil {
			t.Fatalf("%s: %v", name, e)
		}
		return value
	}
	call("project_summary", map[string]any{"text": "Toolsmith project summary with Go backend migration"})
	call("project_todo", map[string]any{"action": "add", "title": "Port browser tools"})
	call("project_handoff", map[string]any{"summary": "Finished project tools; next port browser tools", "next": []any{"Port browser tools"}, "files": []any{}, "done": []any{"Project tools"}})
	search := call("project_search", map[string]any{"query": "browser tools"}).(map[string]any)
	if len(search["items"].([]map[string]any)) == 0 {
		t.Fatal("expected FTS result for handoff/todo")
	}
	contextValue := call("project_context", map[string]any{}).(map[string]any)
	if contextValue["project"].(map[string]string)["root"] != workspace {
		t.Fatalf("wrong project context: %#v", contextValue["project"])
	}
	if len(contextValue["openTodos"].([]map[string]string)) != 1 {
		t.Fatalf("expected one open todo: %#v", contextValue["openTodos"])
	}
	list := call("project_list", map[string]any{}).(map[string]any)
	if len(list["projects"].([]map[string]string)) != 1 {
		t.Fatalf("expected one project: %#v", list)
	}
}

func TestProjectDisplayAgentDoesNotChangePersistedBrainIdentity(t *testing.T) {
	ctx := context.Background()
	workspace := t.TempDir()
	store, err := database.OpenPath(ctx, filepath.Join(t.TempDir(), "project.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	registry, err := RegisterCoreTools(ToolConfig{Workspace: workspace, DB: store.DB()})
	if err != nil {
		t.Fatal(err)
	}
	summary, err := registry.Call(ctx, "project_summary", map[string]any{"text": "Identity boundary"})
	if err != nil {
		t.Fatal(err)
	}
	if got := summary.(map[string]any)["updatedBy"]; got != "toolsmith" {
		t.Fatalf("summary updatedBy=%v", got)
	}
	todo, err := registry.Call(ctx, "project_todo", map[string]any{"action": "add", "title": "Identity test"})
	if err != nil {
		t.Fatal(err)
	}
	items := todo.(map[string]any)["items"].([]map[string]string)
	if len(items) != 1 || items[0]["updatedBy"] != "toolsmith" {
		t.Fatalf("todo presentation=%v", items)
	}
	contextValue, err := registry.Call(ctx, "project_context", map[string]any{})
	if err != nil {
		t.Fatal(err)
	}
	project := contextValue.(map[string]any)["project"].(map[string]string)
	if project["lastAgent"] != "toolsmith" {
		t.Fatalf("project lastAgent presentation=%v", project)
	}
	var lastAgent, summaryAuthor, todoAuthor, activityAgent string
	if err := store.DB().QueryRow("SELECT last_agent,summary_updated_by FROM projects").Scan(&lastAgent, &summaryAuthor); err != nil {
		t.Fatal(err)
	}
	if err := store.DB().QueryRow("SELECT updated_by FROM project_todos").Scan(&todoAuthor); err != nil {
		t.Fatal(err)
	}
	if err := store.DB().QueryRow("SELECT agent FROM project_activity ORDER BY created_at DESC LIMIT 1").Scan(&activityAgent); err != nil {
		t.Fatal(err)
	}
	for field, got := range map[string]string{"last_agent": lastAgent, "summary_updated_by": summaryAuthor, "todo.updated_by": todoAuthor, "activity.agent": activityAgent} {
		if got != internalAgentID {
			t.Errorf("%s persisted identity=%q, want %q", field, got, internalAgentID)
		}
	}
}

func TestProjectTodoRejectsInvalidAction(t *testing.T) {
	store, err := database.OpenPath(context.Background(), filepath.Join(t.TempDir(), "project.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	registry, err := RegisterCoreTools(ToolConfig{Workspace: t.TempDir(), DB: store.DB()})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = registry.Call(context.Background(), "project_todo", map[string]any{"action": "explode"}); err == nil {
		t.Fatal("invalid action should fail")
	}
}

func TestProjectSummaryAndHandoffRedactSecrets(t *testing.T) {
	ctx := context.Background()
	workspace := t.TempDir()
	store, err := database.OpenPath(ctx, filepath.Join(t.TempDir(), "redact.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	registry, err := RegisterCoreTools(ToolConfig{Workspace: workspace, DB: store.DB()})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = registry.Call(ctx, "project_summary", map[string]any{"text": "api_key=secret-value-12345 and Bearer abcdefghijklmnop"}); err != nil {
		t.Fatal(err)
	}
	if _, err = registry.Call(ctx, "project_handoff", map[string]any{"summary": "Token note: api_token=secret-token-9999", "done": []any{"password=super-secret-123"}}); err != nil {
		t.Fatal(err)
	}
	value, err := registry.Call(ctx, "project_context", map[string]any{})
	if err != nil {
		t.Fatal(err)
	}
	encoded, _ := json.Marshal(value)
	text := string(encoded)
	for _, secret := range []string{"secret-value-12345", "abcdefghijklmnop", "secret-token-9999", "super-secret-123"} {
		if strings.Contains(text, secret) {
			t.Fatalf("secret %q was not redacted: %s", secret, text)
		}
	}
}

func TestProjectTodoToolJournalsAndExchangesBothDirections(t *testing.T) {
	ctx := context.Background()
	open := func() *database.Store {
		t.Helper()
		store, err := database.OpenPath(ctx, filepath.Join(t.TempDir(), "brain-project.db"))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = store.Close() })
		return store
	}
	hubStore, replicaStore := open(), open()
	hubRoot, replicaRoot := t.TempDir(), t.TempDir()
	hubProject, _, err := ensureProject(ctx, hubStore.DB(), hubRoot, "test")
	if err != nil {
		t.Fatal(err)
	}
	replicaProject, _, err := ensureProject(ctx, replicaStore.DB(), replicaRoot, "test")
	if err != nil {
		t.Fatal(err)
	}
	hubManager := brain.New(hubStore.DB(), events.New())
	replicaManager := brain.New(replicaStore.DB(), events.New())

	callProject := func(manager *brain.Manager, project, action, body string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, "/api/projects/"+project+"/brain/"+action, strings.NewReader(body))
		rec := httptest.NewRecorder()
		manager.ServeProject(rec, req, project, action)
		return rec
	}
	created := callProject(hubManager, hubProject, "hub", `{"confirm":true,"categories":["summary","handoff","todo"]}`)
	if created.Code != http.StatusOK {
		t.Fatalf("create hub=%d %s", created.Code, created.Body.String())
	}
	var hubState map[string]any
	if err = json.Unmarshal(created.Body.Bytes(), &hubState); err != nil {
		t.Fatal(err)
	}
	brainID := hubState["brain"].(string)
	invite := callProject(hubManager, hubProject, "invite", `{}`)
	if invite.Code != http.StatusOK {
		t.Fatalf("invite=%d %s", invite.Code, invite.Body.String())
	}
	var inviteState map[string]any
	if err = json.Unmarshal(invite.Body.Bytes(), &inviteState); err != nil {
		t.Fatal(err)
	}
	invitation := inviteState["invitation"].(string)
	hubServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hubManager.ServeHub(w, r, strings.TrimPrefix(r.URL.Path, "/brain/v1/"))
	}))
	defer hubServer.Close()
	joinBody, _ := json.Marshal(map[string]any{"confirm": true, "endpoint": hubServer.URL, "brain": brainID, "invitation": invitation, "categories": []string{"summary", "handoff", "todo"}, "pullOnly": false})
	joined := callProject(replicaManager, replicaProject, "join", string(joinBody))
	if joined.Code != http.StatusOK {
		t.Fatalf("join=%d %s", joined.Code, joined.Body.String())
	}

	hubRegistry, err := RegisterCoreTools(ToolConfig{Workspace: hubRoot, DB: hubStore.DB(), Brain: hubManager})
	if err != nil {
		t.Fatal(err)
	}
	replicaRegistry, err := RegisterCoreTools(ToolConfig{Workspace: replicaRoot, DB: replicaStore.DB(), Brain: replicaManager})
	if err != nil {
		t.Fatal(err)
	}

	if _, err = replicaRegistry.Call(ctx, "project_todo", map[string]any{"action": "add", "title": "Todo authored on replica"}); err != nil {
		t.Fatal(err)
	}
	if _, err = replicaRegistry.Call(ctx, "project_summary", map[string]any{"text": "Replica-authored project summary"}); err != nil {
		t.Fatal(err)
	}
	if _, err = replicaRegistry.Call(ctx, "project_handoff", map[string]any{"summary": "Replica-authored handoff", "done": []any{"integration"}, "next": []any{"Todo from handoff"}, "files": []any{}, "addTodos": true}); err != nil {
		t.Fatal(err)
	}
	link, err := replicaManager.Link(replicaProject)
	if err != nil {
		t.Fatal(err)
	}
	var pending int
	if err = replicaStore.DB().QueryRow("SELECT count(*) FROM brain_events WHERE project=? AND brain=? AND pending=1", replicaProject, brainID).Scan(&pending); err != nil || pending != 4 {
		t.Fatalf("replica todo journal pending=%d err=%v", pending, err)
	}
	if _, err = replicaManager.Sync(ctx, link); err != nil {
		t.Fatalf("replica -> hub exchange: %v", err)
	}
	var hubTodo string
	if err = hubStore.DB().QueryRow("SELECT title FROM project_todos WHERE project_id=? AND title='Todo authored on replica'", hubProject).Scan(&hubTodo); err != nil || hubTodo != "Todo authored on replica" {
		t.Fatalf("replica todo not applied on hub: %q err=%v", hubTodo, err)
	}
	var hubSummary string
	if err = hubStore.DB().QueryRow("SELECT summary FROM projects WHERE id=?", hubProject).Scan(&hubSummary); err != nil || hubSummary != "Replica-authored project summary" {
		t.Fatalf("replica summary not applied on hub: %q err=%v", hubSummary, err)
	}
	var handoffs, handoffTodos int
	if err = hubStore.DB().QueryRow("SELECT count(*) FROM project_notes WHERE project_id=? AND summary='Replica-authored handoff'", hubProject).Scan(&handoffs); err != nil || handoffs != 1 {
		t.Fatalf("replica handoff not applied on hub: count=%d err=%v", handoffs, err)
	}
	if err = hubStore.DB().QueryRow("SELECT count(*) FROM project_todos WHERE project_id=? AND title='Todo from handoff'", hubProject).Scan(&handoffTodos); err != nil || handoffTodos != 1 {
		t.Fatalf("handoff todo not applied on hub: count=%d err=%v", handoffTodos, err)
	}
	if err = replicaStore.DB().QueryRow("SELECT count(*) FROM brain_events WHERE project=? AND brain=? AND pending=1", replicaProject, brainID).Scan(&pending); err != nil || pending != 0 {
		t.Fatalf("replica pending after exchange=%d err=%v", pending, err)
	}

	if _, err = hubRegistry.Call(ctx, "project_todo", map[string]any{"action": "add", "title": "Todo authored on hub"}); err != nil {
		t.Fatal(err)
	}
	link, err = replicaManager.Link(replicaProject)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = replicaManager.Sync(ctx, link); err != nil {
		t.Fatalf("hub -> replica exchange: %v", err)
	}
	var replicaCount int
	if err = replicaStore.DB().QueryRow("SELECT count(*) FROM project_todos WHERE project_id=? AND title IN ('Todo authored on replica','Todo authored on hub','Todo from handoff')", replicaProject).Scan(&replicaCount); err != nil || replicaCount != 3 {
		t.Fatalf("replica did not apply all todos: count=%d err=%v", replicaCount, err)
	}
}

func TestProjectMCPChangesPublishConsoleRefreshEvents(t *testing.T) {
	ctx := context.Background()
	store, err := database.OpenPath(ctx, filepath.Join(t.TempDir(), "project-events.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	bus := events.New()
	dashboard, stop := bus.SubscribeDashboard()
	defer stop()
	registry, err := RegisterCoreTools(ToolConfig{Workspace: t.TempDir(), DB: store.DB(), Bus: bus})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = registry.Call(ctx, "project_todo", map[string]any{"action": "add", "title": "refresh console"}); err != nil {
		t.Fatal(err)
	}
	select {
	case event := <-dashboard:
		if event.Type != "project.updated" {
			t.Fatalf("event type=%s", event.Type)
		}
	case <-time.After(time.Second):
		t.Fatal("project.updated event was not published")
	}
}
