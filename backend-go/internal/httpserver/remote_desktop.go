package httpserver

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

const remoteViewPrefix = "/api/remote-desktop/view"
const remoteViewCookie = "toolsmith_rd_view"
const remoteMinVersion = "2.5.1"

type remoteTicketStore struct {
	mu       sync.Mutex
	tickets  map[string]time.Time
	sessions map[string]time.Time
}

var remoteTickets = remoteTicketStore{tickets: map[string]time.Time{}, sessions: map[string]time.Time{}}

func randomRemoteToken() string {
	b := make([]byte, 32)
	if _, e := rand.Read(b); e != nil {
		return ""
	}
	return base64.RawURLEncoding.EncodeToString(b)
}
func (s *remoteTicketStore) issue() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	for k, v := range s.tickets {
		if !v.After(now) {
			delete(s.tickets, k)
		}
	}
	for len(s.tickets) >= 19 {
		for k := range s.tickets {
			delete(s.tickets, k)
			break
		}
	}
	t := randomRemoteToken()
	s.tickets[t] = now.Add(time.Minute)
	return t
}
func (s *remoteTicketStore) exchange(t string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	var exp time.Time
	matched := false
	wanted := []byte(t)
	for key, expires := range s.tickets {
		candidate := []byte(key)
		if len(candidate) == len(wanted) && subtleCompare(candidate, wanted) {
			exp, matched = expires, true
			delete(s.tickets, key)
			break
		}
	}
	if !matched || !exp.After(time.Now()) {
		return false
	}
	for k, v := range s.sessions {
		if !v.After(time.Now()) {
			delete(s.sessions, k)
		}
	}
	return true
}
func subtleCompare(a, b []byte) bool { return subtle.ConstantTimeCompare(a, b) == 1 }
func (s *remoteTicketStore) valid(v string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	exp, ok := s.sessions[v]
	return ok && exp.After(time.Now())
}
func remoteViewerGate(w http.ResponseWriter, r *http.Request) bool {
	if r.URL.Path != remoteViewPrefix && !strings.HasPrefix(r.URL.Path, remoteViewPrefix+"/") {
		return false
	}
	t := r.URL.Query().Get("ticket")
	if t != "" {
		if !regexp.MustCompile(`^[A-Za-z0-9_-]{20,100}$`).MatchString(t) {
			http.Error(w, "Invalid viewer ticket", 403)
			return true
		}
		if !remoteTickets.exchange(t) {
			http.Error(w, "Viewer ticket invalid or expired", 403)
			return true
		}
		session := randomRemoteToken()
		remoteTickets.mu.Lock()
		for key, expires := range remoteTickets.sessions {
			if !expires.After(time.Now()) {
				delete(remoteTickets.sessions, key)
			}
		}
		for len(remoteTickets.sessions) >= 49 {
			for key := range remoteTickets.sessions {
				delete(remoteTickets.sessions, key)
				break
			}
		}
		remoteTickets.sessions[session] = time.Now().Add(12 * time.Hour)
		remoteTickets.mu.Unlock()
		u := *r.URL
		q := u.Query()
		q.Del("ticket")
		u.RawQuery = q.Encode()
		secure := ""
		if r.TLS != nil || strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https") {
			secure = "; Secure"
		}
		http.SetCookie(w, &http.Cookie{Name: remoteViewCookie, Value: session, Path: remoteViewPrefix, MaxAge: 43200, HttpOnly: true, SameSite: http.SameSiteLaxMode, Secure: secure != ""})
		http.Redirect(w, r, u.String(), http.StatusSeeOther)
		return true
	}
	c, e := r.Cookie(remoteViewCookie)
	if e != nil || !remoteTickets.valid(c.Value) {
		http.Error(w, "Viewer session required", http.StatusUnauthorized)
		return true
	}
	return false
}

func tailRemoteBinary() (string, error) {
	if path, err := exec.LookPath("tailremote"); err == nil {
		return path, nil
	}
	for _, path := range []string{"/usr/bin/tailremote", "/usr/local/bin/tailremote", "/opt/homebrew/bin/tailremote", "/Applications/TailRemote.app/Contents/MacOS/tailremote"} {
		if info, err := os.Stat(path); err == nil && info.Mode().IsRegular() && info.Mode()&0111 != 0 {
			return path, nil
		}
	}
	return "", fmt.Errorf("TailRemote belum terpasang di server ini.")
}
func runTailRemote(args ...string) (string, string, int, error) {
	timeout := 15 * time.Second
	if len(args) > 0 && (args[0] == "start" || args[0] == "stop") {
		timeout = 30 * time.Second
	}
	return runTailRemoteTimeout(timeout, args...)
}
func runTailRemoteTimeout(timeout time.Duration, args ...string) (string, string, int, error) {
	binary, err := tailRemoteBinary()
	if err != nil {
		return "", "", 1, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, binary, args...)
	out, e := cmd.Output()
	if e != nil {
		code := 1
		if x, ok := e.(*exec.ExitError); ok {
			code = x.ExitCode()
			return string(out), string(x.Stderr), code, nil
		}
		if ctx.Err() != nil {
			return "", "", code, fmt.Errorf("tailremote command timed out")
		}
		return "", "", code, e
	}
	return string(out), "", 0, nil
}
func remoteVersion(s string) string {
	m := regexp.MustCompile(`(?i)tailremote\s+([0-9][\w.+-]*)`).FindStringSubmatch(s)
	if len(m) > 1 {
		return m[1]
	}
	return ""
}
func versionAtLeast(v string) bool {
	parse := func(s string) []int {
		parts := strings.Split(s, ".")
		out := []int{}
		for _, p := range parts {
			n, _ := strconv.Atoi(regexp.MustCompile(`^\d+`).FindString(p))
			out = append(out, n)
		}
		return out
	}
	a, b := parse(v), parse(remoteMinVersion)
	for i := 0; i < 3; i++ {
		x, y := 0, 0
		if i < len(a) {
			x = a[i]
		}
		if i < len(b) {
			y = b[i]
		}
		if x != y {
			return x > y
		}
	}
	return true
}
func tailRemoteStatus() map[string]any {
	if _, binaryErr := tailRemoteBinary(); binaryErr != nil {
		return map[string]any{"installed": false, "version": "", "minVersion": remoteMinVersion, "supported": false, "running": false, "url": "", "direct": map[string]any{"enabled": false, "port": nil}, "displays": []any{}, "sessions": "", "system": "", "encoder": ""}
	}
	out, errout, code, e := runTailRemote("status")
	if e != nil {
		return map[string]any{"installed": true, "version": "", "minVersion": remoteMinVersion, "supported": false, "running": false, "url": "", "direct": map[string]any{"enabled": false, "port": nil}, "displays": []any{}, "sessions": "", "system": "", "encoder": "", "error": e.Error()}
	}
	if code != 0 {
		out = errout
	}
	lines := strings.Split(out, "\n")
	field := func(name string) string {
		re := regexp.MustCompile(`(?i)^` + regexp.QuoteMeta(name) + `:\s*`)
		for _, l := range lines {
			if re.MatchString(l) {
				return strings.TrimSpace(re.ReplaceAllString(l, ""))
			}
		}
		return ""
	}
	v := ""
	if len(lines) > 0 {
		v = remoteVersion(lines[0])
	}
	if v == "" {
		ver, _, _, _ := runTailRemoteTimeout(5*time.Second, "--version")
		v = remoteVersion(ver)
	}
	direct := field("Direct")
	pm := regexp.MustCompile(`(?i)port\s+(\d{1,5})`).FindStringSubmatch(direct)
	var port any
	if len(pm) > 1 {
		port, _ = strconv.Atoi(pm[1])
	}
	displays := []map[string]any{}
	start := -1
	for i, l := range lines {
		if strings.HasPrefix(strings.ToLower(l), "displays:") {
			start = i + 1
			break
		}
	}
	if start >= 0 {
		for _, l := range lines[start:] {
			m := regexp.MustCompile(`^\s+-\s+(.*)$`).FindStringSubmatch(l)
			if len(m) < 2 {
				break
			}
			d := m[1]
			dm := regexp.MustCompile(`\(([^)]*)\)\s*$`).FindStringSubmatch(d)
			detail := ""
			if len(dm) > 1 {
				detail = strings.TrimSpace(regexp.MustCompile(`(?i),?\s*primary\s*$`).ReplaceAllString(dm[1], ""))
			}
			displays = append(displays, map[string]any{"name": strings.TrimSpace(regexp.MustCompile(`\s*\([^)]*\)\s*$`).ReplaceAllString(d, "")), "detail": detail, "primary": strings.Contains(strings.ToLower(d), "primary")})
		}
	}
	remoteURL := field("URL")
	if !strings.HasPrefix(remoteURL, "http://") && !strings.HasPrefix(remoteURL, "https://") {
		remoteURL = ""
	}
	return map[string]any{"installed": true, "version": v, "minVersion": remoteMinVersion, "supported": versionAtLeast(v), "running": strings.HasPrefix(strings.ToLower(field("Status")), "running"), "url": remoteURL, "direct": map[string]any{"enabled": strings.HasPrefix(strings.ToLower(direct), "enabled"), "port": port}, "displays": displays, "sessions": field("Sessions"), "system": field("System"), "encoder": func() string {
		m := regexp.MustCompile(`encoder=([^,\s]+)`).FindStringSubmatch(field("GPU/Enc"))
		if len(m) > 1 {
			return m[1]
		}
		return ""
	}()}
}
func (h *consoleExtraAPI) remoteDesktop(w http.ResponseWriter, r *http.Request, p string) {
	noStore := func() { w.Header().Set("Cache-Control", "no-store") }
	noStore()
	if p == "/api/remote-desktop" {
		if r.Method != http.MethodGet {
			methodNotAllowed(w, "GET")
			return
		}
		writeJSON(w, 200, map[string]any{"remoteDesktop": tailRemoteStatus(), "viewPath": remoteViewPrefix + "/"})
		return
	}
	if p == "/api/remote-desktop/view-ticket" {
		if r.Method != http.MethodPost {
			methodNotAllowed(w, "POST")
			return
		}
		t := remoteTickets.issue()
		writeJSON(w, 200, map[string]any{"ticket": t, "path": remoteViewPrefix + "/?ticket=" + t, "expiresInSeconds": 60})
		return
	}
	if p == "/api/remote-desktop/start" || p == "/api/remote-desktop/stop" {
		if r.Method != http.MethodPost {
			methodNotAllowed(w, "POST")
			return
		}
		action := strings.TrimPrefix(p, "/api/remote-desktop/")
		out, errout, code, e := runTailRemote(action)
		if e != nil {
			writeDashboardError(w, 502, e.Error())
			return
		}
		if code != 0 {
			writeDashboardError(w, 502, strings.TrimSpace(errout+out))
			return
		}
		remoteResetPort()
		remoteForgetAuth()
		writeJSON(w, 200, map[string]any{"remoteDesktop": tailRemoteStatus()})
		return
	}
	if p == remoteViewPrefix || strings.HasPrefix(p, remoteViewPrefix+"/") {
		h.proxyRemoteDesktop(w, r, p)
		return
	}
	protocolNotFound(w, r)
}

var remoteProxyCache = struct {
	sync.Mutex
	port    int
	portAt  time.Time
	token   string
	tokenAt time.Time
	cookie  string
}{}

func remoteUpstreamPort() (int, error) {
	remoteProxyCache.Lock()
	defer remoteProxyCache.Unlock()
	if remoteProxyCache.port > 0 && time.Since(remoteProxyCache.portAt) < 10*time.Second {
		return remoteProxyCache.port, nil
	}
	status := tailRemoteStatus()
	if status["installed"] != true {
		return 0, fmt.Errorf("TailRemote belum terpasang di server ini.")
	}
	if status["supported"] != true {
		version, _ := status["version"].(string)
		if version == "" {
			version = "versi tidak dikenal"
		}
		return 0, fmt.Errorf("TailRemote %s terlalu lama. Toolsmith butuh TailRemote %s atau lebih baru; perbarui TailRemote, lalu muat ulang.", version, remoteMinVersion)
	}
	if status["running"] != true {
		return 0, fmt.Errorf("TailRemote host tidak berjalan.")
	}
	direct, _ := status["direct"].(map[string]any)
	port, ok := direct["port"].(int)
	if !ok || port < 1 || direct["enabled"] != true {
		return 0, fmt.Errorf("Direct Network TailRemote belum aktif. Jalankan: tailremote direct on")
	}
	remoteProxyCache.port = port
	remoteProxyCache.portAt = time.Now()
	return port, nil
}
func remoteDirectAuthCookie(origin string, fresh bool) (string, error) {
	remoteProxyCache.Lock()
	defer remoteProxyCache.Unlock()
	if !fresh && remoteProxyCache.cookie != "" {
		return remoteProxyCache.cookie, nil
	}
	if fresh {
		remoteProxyCache.token = ""
		remoteProxyCache.cookie = ""
	}
	if remoteProxyCache.token == "" || time.Since(remoteProxyCache.tokenAt) >= 60*time.Second {
		out, errout, code, err := runTailRemote("direct", "token")
		if err != nil {
			return "", err
		}
		fields := strings.Fields(out)
		if code != 0 || len(fields) == 0 {
			return "", fmt.Errorf("Token Direct Network TailRemote tidak bisa dibaca: %s", strings.TrimSpace(errout))
		}
		token := fields[len(fields)-1]
		if !regexp.MustCompile(`^[A-Za-z0-9_-]{4,128}$`).MatchString(token) {
			return "", fmt.Errorf("Token Direct Network TailRemote tidak bisa dibaca. Jalankan: tailremote direct on")
		}
		remoteProxyCache.token = token
		remoteProxyCache.tokenAt = time.Now()
	}
	token := remoteProxyCache.token
	cookie := "tr_auth=" + token
	client := &http.Client{Timeout: 15 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	req, err := http.NewRequest(http.MethodGet, origin+"/T/"+url.PathEscape(token), nil)
	if err == nil {
		req.Header.Set("User-Agent", "Toolsmith Remote Desktop")
		if res, e := client.Do(req); e == nil {
			for _, c := range res.Cookies() {
				if c.Name == "tr_sess" && regexp.MustCompile(`^[A-Za-z0-9_-]+$`).MatchString(c.Value) {
					cookie = "tr_sess=" + c.Value
					break
				}
			}
			res.Body.Close()
		}
	}
	remoteProxyCache.cookie = cookie
	return cookie, nil
}
func remoteForgetAuth() {
	remoteProxyCache.Lock()
	remoteProxyCache.token = ""
	remoteProxyCache.cookie = ""
	remoteProxyCache.Unlock()
}
func remoteResetPort() {
	remoteProxyCache.Lock()
	remoteProxyCache.port = 0
	remoteProxyCache.portAt = time.Time{}
	remoteProxyCache.Unlock()
}

func remoteShimScript(base string) string {
	b, _ := json.Marshal(base)
	safe := strings.ReplaceAll(string(b), "<", `\u003c`)
	return `<script>(function(){var B=` + safe + `;window.__tsBase=B;function fix(u){if(typeof u!=='string'||u.charAt(0)!=='/'||u.charAt(1)==='/')return u;if(u===B||u.indexOf(B+'/')===0||u.indexOf(B+'?')===0)return u;return B+u;}window.__tsUrl=fix;window.__tsPath=function(){var p=location.pathname;return p.indexOf(B)===0?(p.slice(B.length)||'/'):p;};var f=window.fetch;if(f)window.fetch=function(i,o){if(typeof i==='string')i=fix(i);else if(i instanceof URL&&i.origin===location.origin)i=new URL(fix(i.pathname)+i.search+i.hash,location.origin);return f.call(this,i,o);};var x=XMLHttpRequest.prototype.open;XMLHttpRequest.prototype.open=function(m,u){var a=Array.prototype.slice.call(arguments);a[1]=fix(String(u));return x.apply(this,a);};['pushState','replaceState'].forEach(function(k){var o=history[k];history[k]=function(s,t,u){return o.call(this,s,t,typeof u==='string'?fix(u):u);};});})();</script>`
}
func remoteCursorScript() string {
	return `<script>(function(){var K='toolsmith.remoteShowCursor',on=false,sid=null;try{on=window.__tsmShowCursor!==undefined?!!window.__tsmShowCursor:localStorage.getItem(K)==='1';}catch(e){}var f=window.fetch;if(!f)return;function path(i){try{return new URL(typeof i==='string'?i:i.url,location.href).pathname;}catch(e){return '';}}window.fetch=function(i,o){var p=path(i),m=((o&&o.method)||'GET').toUpperCase();var offer=m==='POST'&&p.slice(-10)==='/api/offer',disp=m==='POST'&&p.split('/').length===5&&p.split('/')[2]==='sessions'&&p.split('/')[3]!==''&&p.split('/')[4]==='display';if((offer||disp)&&on&&o&&typeof o.body==='string'){try{var b=JSON.parse(o.body);b.showCursor=true;o=Object.assign({},o,{body:JSON.stringify(b)});}catch(e){}}var r=f.call(this,i,o);if(offer)r.then(function(res){return res.clone().json();}).then(function(j){if(j&&j.sessionID)sid=j.sessionID;}).catch(function(){});return r;};window.__tsmShowCursorOn=function(){return on;};window.__tsmSetShowCursor=function(v){on=!!v;try{localStorage.setItem(K,on?'1':'0');}catch(e){}if(!sid)return Promise.resolve(false);return f.call(window,window.__tsUrl('/api/sessions/'+encodeURIComponent(sid)+'/stream'),{method:'POST',headers:{'Content-Type':'application/json'},body:JSON.stringify({showCursor:on})}).then(function(res){return res.ok;}).catch(function(){return false;});};})();</script>`
}
func remoteRewriteHTML(html, base string) string {
	linksRE := regexp.MustCompile(`(?i)(\s(?:href|src)=['"])([^'"]*)`)
	links := linksRE.ReplaceAllStringFunc(html, func(match string) string {
		parts := linksRE.FindStringSubmatch(match)
		if len(parts) != 3 {
			return match
		}
		value := parts[2]
		if strings.HasPrefix(value, "/") && !strings.HasPrefix(value, "//") {
			return parts[1] + base + value
		}
		return match
	})
	shim := remoteShimScript(base) + remoteCursorScript()
	head := regexp.MustCompile(`(?i)<head[^>]*>`)
	loc := head.FindStringIndex(links)
	if loc != nil {
		return links[:loc[1]] + shim + links[loc[1]:]
	}
	return shim + links
}
func remoteRewriteScript(js string) string {
	js = regexp.MustCompile(`\blocation\.pathname\b`).ReplaceAllString(js, "window.__tsPath()")
	return regexp.MustCompile(`\blocation\.assign\((['"`+"`"+`])\/`).ReplaceAllString(js, "location.assign(window.__tsBase+$1/")
}

func remoteProxyTimeout(rest string) time.Duration {
	if strings.HasPrefix(rest, "/api/files/") {
		return 10 * time.Minute
	}
	return 60 * time.Second
}
func remoteViewBase(r *http.Request) string {
	base := r.Header.Get("X-Toolsmith-Base")
	if base == "" || !regexp.MustCompile(`^/[A-Za-z0-9._~%/-]*$`).MatchString(base) || !strings.HasSuffix(base, remoteViewPrefix) || strings.Contains(base, "..") {
		return remoteViewPrefix
	}
	return base
}
func remoteWriteError(w http.ResponseWriter, status int, message string) {
	w.Header().Set("X-Frame-Options", "SAMEORIGIN")
	w.Header().Set("Content-Security-Policy", "frame-ancestors 'self'")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	writeDashboardError(w, status, message)
}
func (h *consoleExtraAPI) proxyRemoteDesktop(w http.ResponseWriter, r *http.Request, p string) {
	rest := strings.TrimPrefix(p, remoteViewPrefix)
	if rest == "" {
		rest = "/"
	}
	if !strings.HasPrefix(rest, "/") || strings.Contains(rest, "\\") || regexp.MustCompile(`(?i)%2e|%5c`).MatchString(rest) || strings.Contains(rest, "/../") {
		remoteWriteError(w, 400, "Path tidak valid.")
		return
	}
	port, err := remoteUpstreamPort()
	if err != nil {
		status := 409
		if strings.Contains(err.Error(), "belum terpasang") {
			status = 404
		}
		remoteWriteError(w, status, err.Error())
		return
	}
	origin := fmt.Sprintf("http://127.0.0.1:%d", port)
	timeout := remoteProxyTimeout(rest)
	body, bodyErr := io.ReadAll(r.Body)
	if bodyErr != nil {
		remoteWriteError(w, 400, "Request body tidak bisa dibaca.")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), timeout)
	defer cancel()
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	send := func(fresh bool) (*http.Response, error) {
		cookie, e := remoteDirectAuthCookie(origin, fresh)
		if e != nil {
			return nil, e
		}
		target, e := url.Parse(origin + rest)
		if e != nil {
			return nil, e
		}
		target.RawQuery = r.URL.RawQuery
		var requestBody io.Reader
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			requestBody = bytes.NewReader(body)
		}
		req, e := http.NewRequestWithContext(ctx, r.Method, target.String(), requestBody)
		if e != nil {
			return nil, e
		}
		for _, k := range []string{"Accept", "Accept-Language", "Content-Type", "Range", "If-None-Match", "If-Modified-Since", "X-Filename", "X-Entry-Type", "X-Relative-Path", "X-Transfer-Id", "X-Destination", "X-Destination-Path"} {
			if v := r.Header.Get(k); v != "" {
				req.Header.Set(k, v)
			}
		}
		req.Header.Set("Cookie", cookie)
		if r.Method != "GET" && r.Method != "HEAD" {
			req.Header.Set("Origin", origin)
		}
		return client.Do(req)
	}
	res, err := send(false)
	if err == nil && res.StatusCode == http.StatusUnauthorized {
		res.Body.Close()
		remoteForgetAuth()
		res, err = send(true)
	}
	if err != nil {
		remoteResetPort()
		remoteWriteError(w, 502, "TailRemote tidak bisa dihubungi: "+err.Error())
		return
	}
	defer res.Body.Close()
	for _, k := range []string{"Content-Type", "Cache-Control", "Content-Disposition", "ETag", "Last-Modified", "Accept-Ranges", "Content-Range", "Retry-After"} {
		if v := res.Header.Get(k); v != "" {
			w.Header().Set(k, v)
		}
	}
	w.Header().Set("X-Frame-Options", "SAMEORIGIN")
	w.Header().Set("Content-Security-Policy", "frame-ancestors 'self'")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	if loc := res.Header.Get("Location"); loc != "" {
		base := remoteViewBase(r)
		if strings.HasPrefix(loc, "/") && !strings.HasPrefix(loc, "//") {
			w.Header().Set("Location", base+loc)
		} else {
			w.Header().Set("Location", base+"/")
		}
	}
	w.WriteHeader(res.StatusCode)
	if r.Method == http.MethodHead || res.StatusCode == 204 || res.StatusCode == 304 {
		return
	}
	typ := strings.ToLower(res.Header.Get("Content-Type"))
	if strings.Contains(typ, "text/html") || strings.Contains(typ, "javascript") {
		data, e := io.ReadAll(io.LimitReader(res.Body, 32<<20))
		if e != nil {
			return
		}
		base := remoteViewBase(r)
		if strings.Contains(typ, "text/html") {
			data = []byte(remoteRewriteHTML(string(data), base))
		} else {
			data = []byte(remoteRewriteScript(string(data)))
		}
		_, _ = w.Write(data)
		return
	}
	_, _ = io.Copy(w, res.Body)
}
