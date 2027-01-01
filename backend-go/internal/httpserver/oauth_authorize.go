package httpserver

import (
	"crypto/subtle"
	"database/sql"
	"encoding/json"
	"html"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/arosyihuddin/toolsmith-mcp/backend-go/internal/oauthresource"
)

type oauthAuthorization struct {
	db   *sql.DB
	ui   *staticHandler
	mu   sync.Mutex
	csrf map[string]oauthAuthorizeCSRF
}

type oauthAuthorizeCSRF struct {
	requestHash string
	expires     int64
}

func newOAuthAuthorization(db *sql.DB, ui *staticHandler) *oauthAuthorization {
	return &oauthAuthorization{db: db, ui: ui, csrf: map[string]oauthAuthorizeCSRF{}}
}

func (a *oauthAuthorization) serveSession(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", http.MethodGet)
		oauthJSONError(w, http.StatusMethodNotAllowed, "invalid_request")
		return
	}
	csrf, err := newOAuthToken()
	if err != nil {
		oauthJSONError(w, http.StatusInternalServerError, "server_error")
		return
	}
	username, authenticated := a.session(r)
	configured := strings.TrimSpace(os.Getenv("TOOLSMITH_OAUTH_USERNAME")) != "" && os.Getenv("TOOLSMITH_OAUTH_PASSWORD") != ""
	cookie := "toolsmith_csrf=" + csrf + "; Path=/; HttpOnly; SameSite=Strict; Max-Age=3600"
	if oauthRequestIsSecure(r) {
		cookie += "; Secure"
	}
	w.Header().Set("Set-Cookie", cookie)
	writeOAuthJSON(w, http.StatusOK, map[string]any{"configured": configured, "authenticated": authenticated, "username": username, "csrfToken": csrf})
}

func (a *oauthAuthorization) serveAuthorize(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		a.authorizePage(w, r)
	case http.MethodPost:
		a.authorizeSubmit(w, r)
	default:
		w.Header().Set("Allow", "GET, POST")
		oauthJSONError(w, http.StatusMethodNotAllowed, "invalid_request")
	}
}

func (a *oauthAuthorization) authorizePage(w http.ResponseWriter, r *http.Request) {
	if a.db == nil || a.ui == nil || a.ui.fallback == "" {
		oauthJSONError(w, http.StatusServiceUnavailable, "server_error")
		return
	}
	params := r.URL.Query()
	clientID, redirect := params.Get("client_id"), params.Get("redirect_uri")
	var name, redirects string
	if err := a.db.QueryRowContext(r.Context(), "SELECT client_name,redirect_uris FROM oauth_clients WHERE client_id=?", clientID).Scan(&name, &redirects); err != nil {
		oauthJSONError(w, http.StatusBadRequest, "invalid_request")
		return
	}
	var allowed []string
	if json.Unmarshal([]byte(redirects), &allowed) != nil || !containsString(allowed, redirect) || params.Get("response_type") != "code" || params.Get("code_challenge_method") != "S256" || params.Get("code_challenge") == "" {
		oauthJSONError(w, http.StatusBadRequest, "invalid_request")
		return
	}
	resource := oauthresource.Resolve(r, envPublicURL(), envMCPPath())
	if resource == "" || (params.Get("resource") != "" && params.Get("resource") != resource) {
		oauthJSONError(w, http.StatusBadRequest, "invalid_target")
		return
	}
	csrf, err := newOAuthToken()
	if err != nil {
		oauthJSONError(w, http.StatusInternalServerError, "server_error")
		return
	}
	a.mu.Lock()
	a.csrf[hashOAuthToken(csrf)] = oauthAuthorizeCSRF{requestHash: oauthAuthorizeRequestHash(params), expires: time.Now().Unix() + 300}
	a.mu.Unlock()
	data, err := os.ReadFile(a.ui.fallback)
	if err != nil {
		oauthJSONError(w, http.StatusServiceUnavailable, "server_error")
		return
	}
	meta := `<meta name="toolsmith-oauth-csrf" content="` + html.EscapeString(csrf) + `"><meta name="toolsmith-oauth-client" content="` + html.EscapeString(name) + `">`
	page := strings.Replace(string(data), "</head>", meta+"</head>", 1)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte(page))
}

func (a *oauthAuthorization) authorizeSubmit(w http.ResponseWriter, r *http.Request) {
	if a.db == nil {
		oauthJSONError(w, http.StatusServiceUnavailable, "server_error")
		return
	}
	if err := r.ParseForm(); err != nil {
		oauthJSONError(w, http.StatusBadRequest, "invalid_request")
		return
	}
	csrf := strings.TrimSpace(r.PostForm.Get("_oauth_csrf"))
	a.mu.Lock()
	record, ok := a.csrf[hashOAuthToken(csrf)]
	if ok {
		delete(a.csrf, hashOAuthToken(csrf))
	}
	a.mu.Unlock()
	if !ok || record.expires < time.Now().Unix() || record.requestHash != oauthAuthorizeRequestHash(r.PostForm) {
		oauthJSONError(w, http.StatusForbidden, "invalid_request")
		return
	}
	clientID, redirect := r.PostForm.Get("client_id"), r.PostForm.Get("redirect_uri")
	var redirects string
	if err := a.db.QueryRowContext(r.Context(), "SELECT redirect_uris FROM oauth_clients WHERE client_id=?", clientID).Scan(&redirects); err != nil {
		oauthJSONError(w, http.StatusBadRequest, "invalid_request")
		return
	}
	var allowed []string
	if json.Unmarshal([]byte(redirects), &allowed) != nil || !containsString(allowed, redirect) {
		oauthJSONError(w, http.StatusBadRequest, "invalid_request")
		return
	}
	_, authenticated := a.session(r)
	setCookie := ""
	if !authenticated {
		configuredUser, configuredPassword := os.Getenv("TOOLSMITH_OAUTH_USERNAME"), os.Getenv("TOOLSMITH_OAUTH_PASSWORD")
		providedUser, providedPassword := r.PostForm.Get("username"), r.PostForm.Get("password")
		if configuredUser == "" || configuredPassword == "" || !constantEqual(providedUser, configuredUser) || !constantEqual(providedPassword, configuredPassword) {
			target := *r.URL
			query := target.Query()
			query.Set("error", "invalid_credentials")
			target.RawQuery = query.Encode()
			http.Redirect(w, r, target.String(), http.StatusSeeOther)
			return
		}
		sessionToken, err := newOAuthToken()
		if err != nil {
			oauthJSONError(w, http.StatusInternalServerError, "server_error")
			return
		}
		expires := time.Now().Unix() + 604800
		if _, err := a.db.ExecContext(r.Context(), `INSERT INTO toolsmith_admin_sessions(token_hash,expires_at) VALUES(?,?)`, hashOAuthToken(sessionToken), expires); err != nil {
			oauthJSONError(w, http.StatusInternalServerError, "server_error")
			return
		}
		setCookie = "toolsmith_session=" + sessionToken + "; Path=/; HttpOnly; SameSite=Strict; Max-Age=604800"
		if oauthRequestIsSecure(r) {
			setCookie += "; Secure"
		}
	}
	if r.PostForm.Get("decision") == "deny" {
		target, _ := url.Parse(redirect)
		targetQuery := target.Query()
		targetQuery.Set("error", "access_denied")
		if state := r.PostForm.Get("state"); state != "" {
			targetQuery.Set("state", state)
		}
		target.RawQuery = targetQuery.Encode()
		if setCookie != "" {
			w.Header().Set("Set-Cookie", setCookie)
		}
		http.Redirect(w, r, target.String(), http.StatusFound)
		return
	}
	resource := oauthresource.Resolve(r, envPublicURL(), envMCPPath())
	if resource == "" || (r.PostForm.Get("resource") != "" && r.PostForm.Get("resource") != resource) {
		oauthJSONError(w, http.StatusBadRequest, "invalid_target")
		return
	}
	scopeValues := strings.Fields(r.PostForm.Get("scope"))
	if len(scopeValues) == 0 {
		scopeValues = []string{"mcp:tools"}
	}
	for _, scope := range scopeValues {
		if scope != "mcp:tools" {
			oauthJSONError(w, http.StatusBadRequest, "invalid_scope")
			return
		}
	}
	scopesJSON, _ := json.Marshal(scopeValues)
	code, err := newOAuthToken()
	if err != nil {
		oauthJSONError(w, http.StatusInternalServerError, "server_error")
		return
	}
	_, err = a.db.ExecContext(r.Context(), `INSERT INTO oauth_codes(code_hash,client_id,redirect_uri,code_challenge,state,scopes,resource,expires_at) VALUES(?,?,?,?,?,?,?,?)`, hashOAuthToken(code), clientID, redirect, r.PostForm.Get("code_challenge"), r.PostForm.Get("state"), string(scopesJSON), resource, time.Now().Unix()+300)
	if err != nil {
		oauthJSONError(w, http.StatusInternalServerError, "server_error")
		return
	}
	target, err := url.Parse(redirect)
	if err != nil {
		oauthJSONError(w, http.StatusBadRequest, "invalid_request")
		return
	}
	query := target.Query()
	query.Set("code", code)
	if state := r.PostForm.Get("state"); state != "" {
		query.Set("state", state)
	}
	target.RawQuery = query.Encode()
	if setCookie != "" {
		w.Header().Set("Set-Cookie", setCookie)
	}
	http.Redirect(w, r, target.String(), http.StatusFound)
}

func (a *oauthAuthorization) session(r *http.Request) (string, bool) {
	cookie, err := r.Cookie("toolsmith_session")
	if err != nil || cookie.Value == "" {
		return "", false
	}
	now := time.Now().Unix()
	_, _ = a.db.ExecContext(r.Context(), "DELETE FROM toolsmith_admin_sessions WHERE expires_at<=?", now)
	var found int
	err = a.db.QueryRowContext(r.Context(), "SELECT 1 FROM toolsmith_admin_sessions WHERE token_hash=? AND expires_at>?", hashOAuthToken(cookie.Value), now).Scan(&found)
	if err != nil {
		return "", false
	}
	return strings.TrimSpace(os.Getenv("TOOLSMITH_OAUTH_USERNAME")), true
}

func oauthAuthorizeRequestHash(values url.Values) string {
	keys := []string{"client_id", "redirect_uri", "response_type", "code_challenge", "code_challenge_method", "resource", "state", "scope"}
	parts := make([]any, len(keys))
	for i, key := range keys {
		if value, ok := values[key]; ok && len(value) > 0 {
			parts[i] = value[0]
		}
	}
	data, _ := json.Marshal(parts)
	return hashOAuthToken(string(data))
}

func constantEqual(left, right string) bool {
	if len(left) != len(right) {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(left), []byte(right)) == 1
}

func oauthRequestIsSecure(r *http.Request) bool {
	return r.TLS != nil || (strings.EqualFold(strings.TrimSpace(strings.Split(r.Header.Get("X-Forwarded-Proto"), ",")[0]), "https"))
}
