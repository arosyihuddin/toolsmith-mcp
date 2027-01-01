package mcp

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/arosyihuddin/toolsmith-mcp/backend-go/internal/database"
)

func TestUpstreamHTTPDiscoveryDynamicRegistrationAndCall(t *testing.T) {
	t.Setenv("TOOLSMITH_ENCRYPTION_KEY", "0123456789abcdef0123456789abcdef")
	encrypted := encryptTestUpstreamSecret(t, "0123456789abcdef0123456789abcdef", "upstream-secret")
	var sessionRequests int
	callCount := 0
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodDelete {
			w.WriteHeader(http.StatusOK)
			return
		}
		if r.Header.Get("Authorization") != "Bearer upstream-secret" {
			t.Errorf("missing upstream bearer auth")
		}
		var req struct {
			ID     int            `json:"id"`
			Method string         `json:"method"`
			Params map[string]any `json:"params"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
			return
		}
		sessionRequests++
		if req.Method != "initialize" && r.Header.Get("MCP-Protocol-Version") != "2025-03-26" {
			t.Errorf("missing negotiated MCP protocol header on %s", req.Method)
		}
		w.Header().Set("Mcp-Session-Id", "fake-session")
		w.Header().Set("Content-Type", "application/json")
		var result any = map[string]any{}
		switch req.Method {
		case "initialize":
			result = map[string]any{"protocolVersion": "2025-03-26", "capabilities": map[string]any{}, "serverInfo": map[string]string{"name": "fake", "version": "1"}}
		case "tools/list":
			result = map[string]any{"tools": []any{map[string]any{"name": "echo", "description": "Echo text", "inputSchema": map[string]any{"type": "object", "properties": map[string]any{"text": map[string]any{"type": "string", "minLength": 1}, "metadata": map[string]any{"type": "object", "properties": map[string]any{"source": map[string]any{"type": "string"}}}}, "required": []string{"text"}}, "annotations": map[string]any{"readOnlyHint": true}}, map[string]any{"name": "mutate", "description": "Mutate", "inputSchema": map[string]any{"type": "object", "properties": map[string]any{}}, "annotations": map[string]any{"readOnlyHint": false}}}}
		case "tools/call":
			callCount++
			if callCount == 1 {
				hijacker, ok := w.(http.Hijacker)
				if ok {
					conn, _, e := hijacker.Hijack()
					if e == nil {
						_ = conn.Close()
						return
					}
				}
			}
			result = map[string]any{"content": []any{map[string]any{"type": "text", "text": req.Params["arguments"].(map[string]any)["text"]}}}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": result})
	}))
	defer upstream.Close()
	store, err := database.OpenPath(context.Background(), filepath.Join(t.TempDir(), "db.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	_, err = store.DB().Exec(`INSERT INTO upstream_servers(id,name,transport,url,auth_type,auth_secret,headers,read_roots,write_roots,timeout_ms,enabled,status,created_at,updated_at) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?)`, "fake", "Fake", "streamable-http", upstream.URL, "bearer", encrypted, "{}", "[]", "[]", 3000, 1, "down", "now", "now")
	if err != nil {
		t.Fatal(err)
	}
	manager := newUpstreamManager(store.DB())
	registry, err := RegisterCoreTools(ToolConfig{Workspace: t.TempDir(), DB: store.DB(), Upstream: &UpstreamLifecycle{manager: manager}})
	if err != nil {
		t.Fatal(err)
	}
	tools := registry.List()
	found := false
	for _, tool := range tools {
		if tool.Name == "fake__echo" {
			found = true
			if tool.Risk != "low" {
				t.Fatalf("expected low risk, got %q", tool.Risk)
			}
		}
	}
	if !found {
		t.Fatal("dynamic upstream tool was not registered")
	}
	if !registry.Has("fake__mutate") || registry.Risk("fake__mutate") != "medium" {
		t.Fatal("mutating upstream tool did not receive medium-risk policy")
	}
	value, err := registry.Call(context.Background(), "fake__echo", map[string]any{"text": "hello", "metadata": map[string]any{"source": "test"}})
	if err != nil {
		t.Fatal(err)
	}
	encoded, _ := json.Marshal(value)
	if !containsString(string(encoded), "hello") {
		t.Fatalf("unexpected result: %s", encoded)
	}
	if sessionRequests < 6 {
		t.Fatalf("expected reconnect initialize/list/call requests, got %d", sessionRequests)
	}
	_, err = store.DB().Exec(`INSERT INTO upstream_servers(id,name,transport,url,auth_type,auth_secret,headers,read_roots,write_roots,timeout_ms,enabled,status,created_at,updated_at) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?)`, "fake-two", "Fake Two", "streamable-http", upstream.URL, "bearer", encrypted, "{}", "[]", "[]", 3000, 1, "down", "now", "now")
	if err != nil {
		t.Fatal(err)
	}
	if err := registry.RefreshUpstream(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !registry.Has("fake-two__echo") {
		t.Fatal("new upstream tool was not dynamically registered")
	}
	if _, err := store.DB().Exec(`UPDATE upstream_servers SET enabled=0 WHERE id='fake-two'`); err != nil {
		t.Fatal(err)
	}
	if err := registry.RefreshUpstream(context.Background()); err != nil {
		t.Fatal(err)
	}
	if registry.Has("fake-two__echo") {
		t.Fatal("disabled upstream tool remained registered")
	}
}
func containsString(s, sub string) bool { return strings.Contains(s, sub) }

func TestStdioUpstreamDiscoveryAndCall(t *testing.T) {
	script := filepath.Join(t.TempDir(), "fake-mcp.py")
	source := `#!/usr/bin/env python3
import json,sys,os
for line in sys.stdin:
 try: req=json.loads(line)
 except: continue
 method=req.get('method')
 if not method or 'id' not in req: continue
 if method=='initialize': result={'protocolVersion':'2025-03-26','capabilities':{},'serverInfo':{'name':'fake-stdio','version':'1'}}
 elif method=='tools/list': result={'tools':[{'name':'ping','description':'Ping','inputSchema':{'type':'object','properties':{},'required':[]},'annotations':{'readOnlyHint':True}}]}
 elif method=='tools/call': result={'content':[{'type':'text','text':os.getenv('CUSTOM','')+'|'+os.getenv('TOOLSMITH_API_TOKEN','')}]}
 else: result={}
 print(json.dumps({'jsonrpc':'2.0','id':req['id'],'result':result}),flush=True)
`
	if err := os.WriteFile(script, []byte(source), 0700); err != nil {
		t.Fatal(err)
	}
	c := upstreamConfig{ID: "stdio", Name: "Fake", Transport: "stdio", Command: sql.NullString{String: script, Valid: true}, Args: "[]", Env: `{"CUSTOM":"yes"}`, ReadRoots: "[]", WriteRoots: "[]", TimeoutMS: 3000, Enabled: true}
	client, err := newStdioUpstream(c, 3*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	tools, err := client.List(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(tools) != 1 || tools[0].Name != "ping" {
		t.Fatalf("tools=%+v", tools)
	}
	result, err := client.Call(context.Background(), "ping", map[string]any{})
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Content) != 1 || result.Content[0]["text"] != "yes|" {
		t.Fatalf("result=%+v", result)
	}
}

func TestDecryptUpstreamSecret(t *testing.T) {
	key := "0123456789abcdef0123456789abcdef"
	t.Setenv("TOOLSMITH_ENCRYPTION_KEY", key)
	block, err := aes.NewCipher([]byte(key))
	if err != nil {
		t.Fatal(err)
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		t.Fatal(err)
	}
	iv := make([]byte, gcm.NonceSize())
	if _, err = rand.Read(iv); err != nil {
		t.Fatal(err)
	}
	sealed := gcm.Seal(nil, iv, []byte("secret-value"), nil)
	tagStart := len(sealed) - gcm.Overhead()
	value := base64.StdEncoding.EncodeToString(iv) + "." + base64.StdEncoding.EncodeToString(sealed[tagStart:]) + "." + base64.StdEncoding.EncodeToString(sealed[:tagStart])
	plain, err := decryptUpstreamSecret(value)
	if err != nil || plain != "secret-value" {
		t.Fatalf("plain=%q err=%v", plain, err)
	}
}

func encryptTestUpstreamSecret(t *testing.T, key, plain string) string {
	t.Helper()
	block, err := aes.NewCipher([]byte(key))
	if err != nil {
		t.Fatal(err)
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		t.Fatal(err)
	}
	iv := make([]byte, gcm.NonceSize())
	if _, err = rand.Read(iv); err != nil {
		t.Fatal(err)
	}
	sealed := gcm.Seal(nil, iv, []byte(plain), nil)
	tagStart := len(sealed) - gcm.Overhead()
	return base64.StdEncoding.EncodeToString(iv) + "." + base64.StdEncoding.EncodeToString(sealed[tagStart:]) + "." + base64.StdEncoding.EncodeToString(sealed[:tagStart])
}

func TestUpstreamProcessSnapshotsAndStop(t *testing.T) {
	m := newUpstreamManager(nil)
	cmd := exec.Command("sleep", "60")
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	child := &stdioUpstream{cmd: cmd, stdin: stdin, startedAt: time.Now().UTC()}
	m.clients["test-upstream"] = &upstreamEntry{config: upstreamConfig{ID: "test-upstream", Name: "Test upstream"}, client: child}
	u := &UpstreamLifecycle{manager: m}
	items := u.ProcessSnapshots()
	if len(items) != 1 || items[0]["pid"] != cmd.Process.Pid || items[0]["source"] != "upstream" {
		t.Fatalf("snapshots=%#v", items)
	}
	if !u.StopProcess("test-upstream") {
		t.Fatal("upstream process was not stopped")
	}
	if len(u.ProcessSnapshots()) != 0 {
		t.Fatal("stopped upstream remains registered")
	}
}
