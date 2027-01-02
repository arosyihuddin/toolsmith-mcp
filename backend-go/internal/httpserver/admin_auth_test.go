package httpserver

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/arosyihuddin/toolsmith-mcp/backend-go/internal/apitoken"
	"github.com/arosyihuddin/toolsmith-mcp/backend-go/internal/database"
	"github.com/arosyihuddin/toolsmith-mcp/backend-go/internal/events"
)

func TestFirstAdminSetupLifecycle(t *testing.T) {
	defer apitoken.Clear()
	configPath := filepath.Join(t.TempDir(), "config.yml")
	if err := os.WriteFile(configPath, []byte("security:\n  api_token: setup-secret\noauth:\n  public_url: \"\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TOOLSMITH_CONFIG", configPath)
	t.Setenv("TOOLSMITH_API_TOKEN", "setup-secret")
	t.Setenv("TOOLSMITH_OAUTH_USERNAME", "")
	t.Setenv("TOOLSMITH_OAUTH_PASSWORD", "")
	store, err := database.OpenDataDir(t.Context(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	app := NewHandlerWithStore(t.TempDir(), store, events.New())
	defer app.Close()

	csrfReq := httptest.NewRequest(http.MethodGet, "/admin/session", nil)
	csrfRec := httptest.NewRecorder()
	app.ServeHTTP(csrfRec, csrfReq)
	if csrfRec.Code != http.StatusOK || !strings.Contains(csrfRec.Body.String(), `"configured":false`) {
		t.Fatalf("session status=%d body=%s", csrfRec.Code, csrfRec.Body.String())
	}
	var csrf string
	for _, c := range csrfRec.Result().Cookies() {
		if c.Name == "toolsmith_csrf" {
			csrf = c.Value
		}
	}
	if csrf == "" {
		t.Fatal("CSRF cookie missing")
	}

	post := func(token string) *httptest.ResponseRecorder {
		values := url.Values{"setup_token": {token}, "username": {"first-admin"}, "password": {"very-secure-password"}, "confirm": {"very-secure-password"}, "public_url": {"https://mcp.example.test"}, "_csrf": {csrf}}
		req := httptest.NewRequest(http.MethodPost, "/setup", strings.NewReader(values.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.AddCookie(&http.Cookie{Name: "toolsmith_csrf", Value: csrf})
		rec := httptest.NewRecorder()
		app.ServeHTTP(rec, req)
		return rec
	}
	if got := post("wrong-secret"); got.Code != http.StatusUnauthorized {
		t.Fatalf("wrong token status=%d body=%s", got.Code, got.Body.String())
	}
	if got := post("setup-secret"); got.Code != http.StatusOK {
		t.Fatalf("setup status=%d body=%s", got.Code, got.Body.String())
	} else {
		var sessionCookie *http.Cookie
		for _, c := range got.Result().Cookies() {
			if c.Name == "toolsmith_session" && c.Value != "" {
				sessionCookie = c
			}
		}
		if sessionCookie == nil {
			t.Fatal("setup did not create login session cookie")
		}
		tokenReq := httptest.NewRequest(http.MethodGet, "/admin/token", nil)
		tokenReq.AddCookie(sessionCookie)
		tokenRec := httptest.NewRecorder()
		app.ServeHTTP(tokenRec, tokenReq)
		if tokenRec.Code != http.StatusOK || !strings.Contains(tokenRec.Body.String(), `"token":"setup-secret"`) {
			t.Fatalf("admin token status=%d body=%s", tokenRec.Code, tokenRec.Body.String())
		}
		rotateValues := url.Values{"_csrf": {csrf}}
		rotateReq := httptest.NewRequest(http.MethodPost, "/admin/token", strings.NewReader(rotateValues.Encode()))
		rotateReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		rotateReq.AddCookie(&http.Cookie{Name: "toolsmith_csrf", Value: csrf})
		rotateReq.AddCookie(sessionCookie)
		rotateRec := httptest.NewRecorder()
		app.ServeHTTP(rotateRec, rotateReq)
		if rotateRec.Code != http.StatusOK {
			t.Fatalf("token rotation status=%d body=%s", rotateRec.Code, rotateRec.Body.String())
		}
		var rotated struct {
			Token string `json:"token"`
		}
		if err := json.Unmarshal(rotateRec.Body.Bytes(), &rotated); err != nil || rotated.Token == "" || rotated.Token == "setup-secret" {
			t.Fatalf("invalid rotated token response: %s err=%v", rotateRec.Body.String(), err)
		}
		callSkill := func(token string) int {
			req := httptest.NewRequest(http.MethodGet, "/api/skills", nil)
			req.Header.Set("Authorization", "Bearer "+token)
			rec := httptest.NewRecorder()
			app.ServeHTTP(rec, req)
			return rec.Code
		}
		if got := callSkill("setup-secret"); got != http.StatusUnauthorized {
			t.Fatalf("old API token still accepted after rotation: %d", got)
		}
		if got := callSkill(rotated.Token); got != http.StatusOK {
			t.Fatalf("new API token not active after rotation: %d", got)
		}
	}
	if got := post(os.Getenv("TOOLSMITH_API_TOKEN")); got.Code != http.StatusConflict {
		t.Fatalf("second setup status=%d body=%s", got.Code, got.Body.String())
	}
	data, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatal(err)
	}
	configText := string(data)
	if strings.Contains(configText, "very-secure-password") {
		t.Fatal("password was stored in plaintext")
	}
	if !strings.Contains(configText, "$2a$") && !strings.Contains(configText, "$2b$") {
		t.Fatalf("bcrypt hash missing from config: %s", configText)
	}
	if !strings.Contains(configText, "https://mcp.example.test") {
		t.Fatalf("public URL not persisted: %s", configText)
	}
	if !verifyAdminPassword("first-admin", "very-secure-password") {
		t.Fatal("bcrypt-backed administrator password verification failed")
	}
	if verifyAdminPassword("first-admin", "wrong-password") {
		t.Fatal("wrong administrator password was accepted")
	}
	if info, err := os.Stat(configPath); err != nil || info.Mode().Perm()&0o077 != 0 {
		t.Fatalf("config permissions are not private: info=%v err=%v", info, err)
	}
}

func TestAdminLoginAndLogoutCSRF(t *testing.T) {
	t.Setenv("TOOLSMITH_OAUTH_USERNAME", "login-admin")
	t.Setenv("TOOLSMITH_OAUTH_PASSWORD", "$2b$12$invalid-but-hash-shaped")
	if verifyAdminPassword("login-admin", "not-the-password") {
		t.Fatal("invalid bcrypt hash must not authenticate")
	}
	if validAdminCSRF(httptest.NewRequest(http.MethodPost, "/", nil)) {
		t.Fatal("missing CSRF must fail")
	}
}
