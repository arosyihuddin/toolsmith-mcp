package httpserver

import (
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/arosyihuddin/toolsmith-mcp/backend-go/internal/database"
)

const testOAuthPublicURL = "https://toolsmith-dev.arosyihuddin.com"

func newOAuthTestHandler(t *testing.T) (*database.Store, http.Handler) {
	t.Helper()
	store, err := database.OpenPath(t.Context(), t.TempDir()+"/oauth-token.db")
	if err != nil {
		t.Fatal(err)
	}
	handler := NewHandlerWithStore(t.TempDir(), store, nil)
	t.Cleanup(func() { handler.Close(); _ = store.Close() })
	t.Setenv("MCP_PUBLIC_URL", testOAuthPublicURL)
	t.Setenv("MCP_HTTP_PATH", "/mcp")
	_, err = store.DB().Exec(`INSERT INTO oauth_clients(client_id,client_name,redirect_uris,grant_types,response_types,token_endpoint_auth_method,created_at) VALUES(?,?,?,?,?,?,?)`, "client-1", "Test MCP Client", `["http://127.0.0.1:4321/callback"]`, `["authorization_code","refresh_token"]`, `["code"]`, "none", time.Now().Unix())
	if err != nil {
		t.Fatal(err)
	}
	return store, handler
}

func callOAuthToken(handler http.Handler, values url.Values) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, "/oauth/token", strings.NewReader(values.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.RemoteAddr = "127.0.0.1:43122"
	req.Header.Set("X-Forwarded-Host", "toolsmith-dev.arosyihuddin.com")
	req.Header.Set("X-Forwarded-Proto", "https")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec
}

type decodedOAuthToken struct {
	AccessToken  string `json:"access_token"`
	TokenType    string `json:"token_type"`
	ExpiresIn    int64  `json:"expires_in"`
	RefreshToken string `json:"refresh_token"`
	Scope        string `json:"scope"`
}

func decodeOAuthToken(t *testing.T, rec *httptest.ResponseRecorder) decodedOAuthToken {
	t.Helper()
	var result decodedOAuthToken
	if err := json.Unmarshal(rec.Body.Bytes(), &result); err != nil {
		t.Fatalf("decode token response: %v; body=%s", err, rec.Body.String())
	}
	return result
}

func TestOAuthTokenAuthorizationCodeThenRefreshRotatesToken(t *testing.T) {
	store, handler := newOAuthTestHandler(t)
	verifier := strings.Repeat("v", 43)
	digest := sha256.Sum256([]byte(verifier))
	challenge := base64.RawURLEncoding.EncodeToString(digest[:])
	code := "authorization-code-one-time"
	codeHash := sha256.Sum256([]byte(code))
	now := time.Now().Unix()
	_, err := store.DB().Exec(`INSERT INTO oauth_codes(code_hash,client_id,redirect_uri,code_challenge,state,scopes,resource,expires_at) VALUES(?,?,?,?,?,?,?,?)`, hex.EncodeToString(codeHash[:]), "client-1", "http://127.0.0.1:4321/callback", challenge, "state-1", `["mcp:tools"]`, testOAuthPublicURL+"/mcp", now+300)
	if err != nil {
		t.Fatal(err)
	}

	initial := callOAuthToken(handler, url.Values{
		"grant_type": {"authorization_code"}, "client_id": {"client-1"}, "code": {code},
		"redirect_uri": {"http://127.0.0.1:4321/callback"}, "code_verifier": {verifier}, "resource": {testOAuthPublicURL + "/mcp"},
	})
	if initial.Code != http.StatusOK {
		t.Fatalf("authorization code exchange status=%d body=%s", initial.Code, initial.Body.String())
	}
	first := decodeOAuthToken(t, initial)
	if first.AccessToken == "" || first.RefreshToken == "" || first.TokenType != "Bearer" || first.ExpiresIn != oauthAccessLifetime || first.Scope != "mcp:tools" {
		t.Fatalf("unexpected initial token response: %+v", first)
	}
	assertOAuthTokenRecord(t, store.DB(), first.AccessToken, "access", now+oauthAccessLifetime)
	assertOAuthTokenRecord(t, store.DB(), first.RefreshToken, "refresh", now+oauthRefreshLifetime)

	refreshed := callOAuthToken(handler, url.Values{"grant_type": {"refresh_token"}, "client_id": {"client-1"}, "refresh_token": {first.RefreshToken}, "resource": {testOAuthPublicURL + "/mcp"}})
	if refreshed.Code != http.StatusOK {
		t.Fatalf("refresh status=%d body=%s", refreshed.Code, refreshed.Body.String())
	}
	second := decodeOAuthToken(t, refreshed)
	if second.AccessToken == "" || second.RefreshToken == "" || second.AccessToken == first.AccessToken || second.RefreshToken == first.RefreshToken || second.Scope != first.Scope || second.ExpiresIn != first.ExpiresIn {
		t.Fatalf("refresh did not issue a new token pair with preserved scope: first=%+v second=%+v", first, second)
	}
	assertOAuthTokenRecord(t, store.DB(), second.AccessToken, "access", time.Now().Unix()+oauthAccessLifetime)
	assertOAuthTokenRecord(t, store.DB(), second.RefreshToken, "refresh", time.Now().Unix()+oauthRefreshLifetime)

	reused := callOAuthToken(handler, url.Values{"grant_type": {"refresh_token"}, "client_id": {"client-1"}, "refresh_token": {first.RefreshToken}})
	assertOAuthError(t, reused, http.StatusBadRequest, "invalid_grant")
	wrongClient := callOAuthToken(handler, url.Values{"grant_type": {"refresh_token"}, "client_id": {"other-client"}, "refresh_token": {second.RefreshToken}})
	assertOAuthError(t, wrongClient, http.StatusUnauthorized, "invalid_client")
}

func TestOAuthRefreshTokenCanOnlyBeRotatedOnceConcurrently(t *testing.T) {
	store, handler := newOAuthTestHandler(t)
	refresh := "concurrent-refresh-token"
	digest := sha256.Sum256([]byte(refresh))
	_, err := store.DB().Exec(`INSERT INTO oauth_tokens(token_hash,client_id,token_type,scopes,resource,expires_at,created_at) VALUES(?,?,'refresh',?,?,?,?)`, hex.EncodeToString(digest[:]), "client-1", `["mcp:tools"]`, testOAuthPublicURL+"/mcp", time.Now().Unix()+300, time.Now().Unix())
	if err != nil {
		t.Fatal(err)
	}
	start := make(chan struct{})
	statuses := make(chan int, 2)
	var wait sync.WaitGroup
	for i := 0; i < 2; i++ {
		wait.Add(1)
		go func() {
			defer wait.Done()
			<-start
			response := callOAuthToken(handler, url.Values{"grant_type": {"refresh_token"}, "client_id": {"client-1"}, "refresh_token": {refresh}})
			statuses <- response.Code
		}()
	}
	close(start)
	wait.Wait()
	close(statuses)
	success, rejected := 0, 0
	for status := range statuses {
		if status == http.StatusOK {
			success++
		} else if status == http.StatusBadRequest {
			rejected++
		} else {
			t.Errorf("unexpected concurrent refresh status %d", status)
		}
	}
	if success != 1 || rejected != 1 {
		t.Fatalf("concurrent refresh outcomes: success=%d rejected=%d, want exactly one of each", success, rejected)
	}
}

func TestOAuthTokenRejectsInvalidExpiredAndMismatchedRefreshTokens(t *testing.T) {
	store, handler := newOAuthTestHandler(t)
	insert := func(token, clientID, scopes, resource string, expiry int64) {
		t.Helper()
		digest := sha256.Sum256([]byte(token))
		_, err := store.DB().Exec(`INSERT INTO oauth_tokens(token_hash,client_id,token_type,scopes,resource,expires_at,created_at) VALUES(?,?,'refresh',?,?,?,?)`, hex.EncodeToString(digest[:]), clientID, scopes, resource, expiry, time.Now().Unix())
		if err != nil {
			t.Fatal(err)
		}
	}
	now := time.Now().Unix()
	insert("expired-refresh", "client-1", `["mcp:tools"]`, testOAuthPublicURL+"/mcp", now-1)
	insert("wrong-resource-refresh", "client-1", `["mcp:tools"]`, "https://other.example/mcp", now+300)
	insert("wrong-scope-refresh", "client-1", `["profile"]`, testOAuthPublicURL+"/mcp", now+300)
	insert("wrong-client-refresh", "other-client", `["mcp:tools"]`, testOAuthPublicURL+"/mcp", now+300)
	for _, test := range []struct {
		name, token string
		status      int
		errorCode   string
	}{
		{"expired", "expired-refresh", http.StatusBadRequest, "invalid_grant"},
		{"wrong resource", "wrong-resource-refresh", http.StatusBadRequest, "invalid_grant"},
		{"wrong scope", "wrong-scope-refresh", http.StatusBadRequest, "invalid_grant"},
		{"wrong client binding", "wrong-client-refresh", http.StatusBadRequest, "invalid_grant"},
		{"unknown token", "not-a-token", http.StatusBadRequest, "invalid_grant"},
		{"access token used as refresh", "", http.StatusBadRequest, "invalid_grant"},
	} {
		t.Run(test.name, func(t *testing.T) {
			values := url.Values{"grant_type": {"refresh_token"}, "client_id": {"client-1"}, "refresh_token": {test.token}}
			if test.name == "access token used as refresh" {
				accessHash := sha256.Sum256([]byte("access-token-only"))
				_, err := store.DB().Exec(`INSERT INTO oauth_tokens(token_hash,client_id,token_type,scopes,resource,expires_at,created_at) VALUES(?,?,'access',?,?,?,?)`, hex.EncodeToString(accessHash[:]), "client-1", `["mcp:tools"]`, testOAuthPublicURL+"/mcp", now+300, now)
				if err != nil {
					t.Fatal(err)
				}
				values.Set("refresh_token", "access-token-only")
			}
			assertOAuthError(t, callOAuthToken(handler, values), test.status, test.errorCode)
		})
	}
	mismatch := callOAuthToken(handler, url.Values{"grant_type": {"refresh_token"}, "client_id": {"client-1"}, "refresh_token": {"expired-refresh"}, "resource": {"https://attacker.example/mcp"}})
	assertOAuthError(t, mismatch, http.StatusBadRequest, "invalid_target")
}

func TestOAuthTokenAuthorizationCodeRejectsBadPKCEAndExpiredCode(t *testing.T) {
	store, handler := newOAuthTestHandler(t)
	insert := func(code, verifier string, expiry int64) {
		t.Helper()
		digest := sha256.Sum256([]byte(code))
		challengeDigest := sha256.Sum256([]byte(verifier))
		challenge := base64.RawURLEncoding.EncodeToString(challengeDigest[:])
		_, err := store.DB().Exec(`INSERT INTO oauth_codes(code_hash,client_id,redirect_uri,code_challenge,state,scopes,resource,expires_at) VALUES(?,?,?,?,?,?,?,?)`, hex.EncodeToString(digest[:]), "client-1", "http://127.0.0.1:4321/callback", challenge, "state", `["mcp:tools"]`, testOAuthPublicURL+"/mcp", expiry)
		if err != nil {
			t.Fatal(err)
		}
	}
	now := time.Now().Unix()
	insert("expired-code", strings.Repeat("v", 43), now-1)
	insert("pkce-code", strings.Repeat("v", 43), now+300)
	for _, values := range []url.Values{
		{"grant_type": {"authorization_code"}, "client_id": {"client-1"}, "code": {"expired-code"}, "redirect_uri": {"http://127.0.0.1:4321/callback"}, "code_verifier": {strings.Repeat("v", 43)}},
		{"grant_type": {"authorization_code"}, "client_id": {"client-1"}, "code": {"pkce-code"}, "redirect_uri": {"http://127.0.0.1:4321/callback"}, "code_verifier": {strings.Repeat("x", 43)}},
	} {
		assertOAuthError(t, callOAuthToken(handler, values), http.StatusBadRequest, "invalid_grant")
	}
}

func TestOAuthTokenRejectsUnsupportedGrantAndWrongMethod(t *testing.T) {
	_, handler := newOAuthTestHandler(t)
	unsupported := callOAuthToken(handler, url.Values{"grant_type": {"client_credentials"}, "client_id": {"client-1"}})
	assertOAuthError(t, unsupported, http.StatusBadRequest, "unsupported_grant_type")
	request := httptest.NewRequest(http.MethodGet, "/oauth/token", nil)
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusMethodNotAllowed {
		t.Fatalf("GET status=%d, want 405", response.Code)
	}
}

func assertOAuthTokenRecord(t *testing.T, db *sql.DB, token, tokenType string, minExpiry int64) {
	t.Helper()
	digest := sha256.Sum256([]byte(token))
	var gotType, scopes, resource string
	var expiry int64
	if err := db.QueryRow(`SELECT token_type,scopes,resource,expires_at FROM oauth_tokens WHERE token_hash=?`, hex.EncodeToString(digest[:])).Scan(&gotType, &scopes, &resource, &expiry); err != nil {
		t.Fatal(err)
	}
	if gotType != tokenType || scopes != `["mcp:tools"]` || resource != testOAuthPublicURL+"/mcp" || expiry < minExpiry {
		t.Fatalf("stored token type=%q scopes=%q resource=%q expiry=%d", gotType, scopes, resource, expiry)
	}
}

func assertOAuthError(t *testing.T, rec *httptest.ResponseRecorder, status int, code string) {
	t.Helper()
	var body map[string]string
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode error body: %v; body=%s", err, rec.Body.String())
	}
	if rec.Code != status || body["error"] != code {
		t.Fatalf("status=%d error=%q, want status=%d error=%q", rec.Code, body["error"], status, code)
	}
}

func TestAdminSessionSurvivesAuthorizationHandlerRecreation(t *testing.T) {
	store, _ := newOAuthTestHandler(t)
	t.Setenv("TOOLSMITH_OAUTH_USERNAME", "admin")
	token := "persistent-admin-session-token"
	if _, err := store.DB().Exec(`INSERT INTO toolsmith_admin_sessions(token_hash,expires_at) VALUES(?,?)`, hashOAuthToken(token), time.Now().Unix()+300); err != nil {
		t.Fatal(err)
	}
	// A new handler models a process restart while reusing the same SQLite file.
	second := newOAuthAuthorization(store.DB(), newStaticHandler(t.TempDir()))
	req := httptest.NewRequest(http.MethodGet, "/admin/session", nil)
	req.AddCookie(&http.Cookie{Name: "toolsmith_session", Value: token})
	rec := httptest.NewRecorder()
	second.serveSession(rec, req)
	var body map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body["authenticated"] != true || body["username"] != "admin" {
		t.Fatalf("session after restart=%v", body)
	}
}

func TestAdminSessionExpiryIsEnforcedAndPruned(t *testing.T) {
	store, _ := newOAuthTestHandler(t)
	token := "expired-admin-session-token"
	if _, err := store.DB().Exec(`INSERT INTO toolsmith_admin_sessions(token_hash,expires_at) VALUES(?,?)`, hashOAuthToken(token), time.Now().Unix()-1); err != nil {
		t.Fatal(err)
	}
	a := newOAuthAuthorization(store.DB(), newStaticHandler(t.TempDir()))
	req := httptest.NewRequest(http.MethodGet, "/admin/session", nil)
	req.AddCookie(&http.Cookie{Name: "toolsmith_session", Value: token})
	if _, ok := a.session(req); ok {
		t.Fatal("expired session accepted")
	}
	var count int
	if err := store.DB().QueryRow("SELECT count(*) FROM toolsmith_admin_sessions WHERE token_hash=?", hashOAuthToken(token)).Scan(&count); err != nil || count != 0 {
		t.Fatalf("expired rows=%d err=%v", count, err)
	}
}
