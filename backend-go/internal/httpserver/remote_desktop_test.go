package httpserver

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestRemoteRewriteMatchesViewerRoutingContract(t *testing.T) {
	html := `<html><head><title>Viewer</title></head><body><a href="/display/1">x</a><img src="/logo.svg"></body></html>`
	got := remoteRewriteHTML(html, remoteViewPrefix)
	for _, want := range []string{`href="` + remoteViewPrefix + `/display/1"`, `src="` + remoteViewPrefix + `/logo.svg"`, "window.__tsBase", "window.__tsUrl", "pushState", "replaceState", "toolsmith.remoteShowCursor", "showCursor=true", "__tsmSetShowCursor"} {
		if !strings.Contains(got, want) {
			t.Fatalf("HTML rewrite missing %q: %s", want, got)
		}
	}
	for _, quote := range []string{"'", `"`, "`"} {
		js := remoteRewriteScript("const p=location.pathname;location.assign(" + quote + "/display/2" + quote + ")")
		if !strings.Contains(js, "window.__tsPath()") || !strings.Contains(js, "location.assign(window.__tsBase+") {
			t.Fatalf("script rewrite for %s=%s", quote, js)
		}
	}
	cursor := remoteCursorScript()
	for _, want := range []string{"toolsmith.remoteShowCursor", "showCursor=true", "__tsmSetShowCursor", "/api/offer", "/api/sessions/"} {
		if !strings.Contains(cursor, want) {
			t.Fatalf("cursor script missing %q", want)
		}
	}
	if remoteViewBase(httptest.NewRequest(http.MethodGet, "/", nil)) != remoteViewPrefix {
		t.Fatal("default view base mismatch")
	}
	valid := httptest.NewRequest(http.MethodGet, "/", nil)
	valid.Header.Set("X-Toolsmith-Base", "/runtime"+remoteViewPrefix)
	if remoteViewBase(valid) != "/runtime"+remoteViewPrefix {
		t.Fatal("valid view base rejected")
	}
	valid.Header.Set("X-Toolsmith-Base", "/runtime/../evil"+remoteViewPrefix)
	if remoteViewBase(valid) != remoteViewPrefix {
		t.Fatal("traversal view base accepted")
	}
}
func TestRemoteProxyCachesPortSessionAndRetriesOnceAfter401(t *testing.T) {
	var exchanges, requests atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/T/") {
			n := exchanges.Add(1)
			http.SetCookie(w, &http.Cookie{Name: "tr_sess", Value: fmt.Sprintf("session%d", n), Path: "/"})
			w.WriteHeader(200)
			return
		}
		requests.Add(1)
		cookie := r.Header.Get("Cookie")
		body, _ := io.ReadAll(r.Body)
		if cookie != "tr_sess=session2" {
			w.WriteHeader(401)
			return
		}
		if r.Method == http.MethodPost && string(body) != "payload" {
			w.WriteHeader(422)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte(`<html><head></head><body>ok</body></html>`))
	}))
	defer upstream.Close()
	port := strings.TrimPrefix(upstream.URL, "http://127.0.0.1:")
	if port == upstream.URL {
		t.Skip("test server is not loopback IPv4")
	}
	bin := t.TempDir()
	script := filepath.Join(bin, "tailremote")
	marker := filepath.Join(bin, "status-count")
	status := fmt.Sprintf("#!/bin/sh\ncase \"$1\" in status) echo status >> \"$TAILREMOTE_STATUS_MARKER\"; echo 'TailRemote 2.6.0'; echo 'Status: running'; echo 'Direct: enabled port %s';; direct) echo 'pairing-code-123';; --version) echo 'TailRemote 2.6.0';; esac\n", port)
	t.Setenv("TAILREMOTE_STATUS_MARKER", marker)
	if err := os.WriteFile(script, []byte(status), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	remoteProxyCache.Lock()
	remoteProxyCache.port = 0
	remoteProxyCache.token = ""
	remoteProxyCache.cookie = ""
	remoteProxyCache.Unlock()
	defer func() {
		remoteProxyCache.Lock()
		remoteProxyCache.port = 0
		remoteProxyCache.token = ""
		remoteProxyCache.cookie = ""
		remoteProxyCache.Unlock()
	}()
	h := &consoleExtraAPI{}
	call := func() *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodPost, remoteViewPrefix+"/api/offer", strings.NewReader("payload"))
		w := httptest.NewRecorder()
		h.proxyRemoteDesktop(w, r, remoteViewPrefix+"/")
		return w
	}
	first := call()
	if first.Code != 200 || !strings.Contains(first.Body.String(), "window.__tsmSetShowCursor") {
		t.Fatalf("first proxy status=%d body=%s", first.Code, first.Body.String())
	}
	if exchanges.Load() != 2 {
		t.Fatalf("401 should force one fresh session exchange, got %d", exchanges.Load())
	}
	second := call()
	if second.Code != 200 {
		t.Fatalf("second proxy status=%d body=%s", second.Code, second.Body.String())
	}
	if exchanges.Load() != 2 {
		t.Fatalf("session cookie not cached, exchanges=%d", exchanges.Load())
	}
	if requests.Load() != 3 {
		t.Fatalf("upstream requests=%d want 3", requests.Load())
	}
	statusCalls, _ := os.ReadFile(marker)
	if strings.Count(string(statusCalls), "status") != 1 {
		t.Fatalf("port status cache calls=%q", statusCalls)
	}
	if remoteProxyTimeout("/api/files/upload") != 10*time.Minute || remoteProxyTimeout("/api/offer") != 60*time.Second {
		t.Fatal("remote proxy timeout parity mismatch")
	}
}
