package httpserver

import (
	"bytes"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/arosyihuddin/toolsmith-mcp/backend-go/internal/apitoken"
	"golang.org/x/crypto/bcrypt"
	"gopkg.in/yaml.v3"
)

var adminUsernamePattern = regexp.MustCompile(`^[A-Za-z0-9._-]{3,32}$`)

type adminAuth struct {
	db *sql.DB
	mu sync.Mutex
}

func (a *adminAuth) serveSetup(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		methodNotAllowed(w, http.MethodPost)
		return
	}
	if err := r.ParseForm(); err != nil || !validAdminCSRF(r) {
		writeOAuthJSON(w, http.StatusForbidden, map[string]string{"error": "Permintaan tidak valid. Muat ulang halaman lalu coba lagi."})
		return
	}
	username := strings.TrimSpace(r.PostForm.Get("username"))
	password, confirm := r.PostForm.Get("password"), r.PostForm.Get("confirm")
	setupToken := strings.TrimSpace(r.PostForm.Get("setup_token"))
	publicURL := strings.TrimSpace(r.PostForm.Get("public_url"))
	if !constantEqual(setupToken, configuredAPIToken()) || setupToken == "" {
		writeOAuthJSON(w, http.StatusUnauthorized, map[string]string{"error": "Setup token tidak valid."})
		return
	}
	if !adminUsernamePattern.MatchString(username) || len(password) < 8 || len(password) > 1024 || password != confirm {
		writeOAuthJSON(w, http.StatusBadRequest, map[string]string{"error": "Username atau password tidak memenuhi ketentuan."})
		return
	}
	if publicURL != "" {
		u, err := url.ParseRequestURI(publicURL)
		if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" || u.User != nil || u.Fragment != "" {
			writeOAuthJSON(w, http.StatusBadRequest, map[string]string{"error": "Public URL harus berupa URL HTTP(S) yang valid."})
			return
		}
	}
	if a.db == nil {
		writeOAuthJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "Penyimpanan autentikasi tidak tersedia."})
		return
	}

	a.mu.Lock()
	defer a.mu.Unlock()
	if adminConfigured() {
		writeOAuthJSON(w, http.StatusConflict, map[string]string{"error": "Setup administrator sudah pernah dilakukan."})
		return
	}
	configPath := strings.TrimSpace(os.Getenv("TOOLSMITH_CONFIG"))
	if configPath == "" {
		writeOAuthJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "Lokasi konfigurasi Toolsmith tidak tersedia."})
		return
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
	if err != nil {
		writeOAuthJSON(w, http.StatusInternalServerError, map[string]string{"error": "Gagal mengamankan password."})
		return
	}
	if err := updateAdminConfig(configPath, username, string(hash), publicURL); err != nil {
		writeOAuthJSON(w, http.StatusInternalServerError, map[string]string{"error": "Gagal menyimpan konfigurasi administrator."})
		return
	}
	_ = os.Setenv("TOOLSMITH_OAUTH_USERNAME", username)
	_ = os.Setenv("TOOLSMITH_OAUTH_PASSWORD", string(hash))
	if publicURL != "" {
		_ = os.Setenv("MCP_PUBLIC_URL", publicURL)
	}
	if !a.createSession(w, r) {
		writeOAuthJSON(w, http.StatusInternalServerError, map[string]string{"error": "Akun dibuat, tetapi sesi login gagal dibuat."})
		return
	}
	writeOAuthJSON(w, http.StatusOK, map[string]any{"ok": true, "username": username})
}

func (a *adminAuth) serveLogin(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		methodNotAllowed(w, http.MethodPost)
		return
	}
	if err := r.ParseForm(); err != nil || !validAdminCSRF(r) {
		writeOAuthJSON(w, http.StatusForbidden, map[string]string{"error": "Permintaan tidak valid. Muat ulang halaman lalu coba lagi."})
		return
	}
	user, password := strings.TrimSpace(r.PostForm.Get("username")), r.PostForm.Get("password")
	if !verifyAdminPassword(user, password) {
		writeOAuthJSON(w, http.StatusUnauthorized, map[string]string{"error": "Username atau password salah."})
		return
	}
	if !a.createSession(w, r) {
		writeOAuthJSON(w, http.StatusInternalServerError, map[string]string{"error": "Gagal membuat sesi login."})
		return
	}
	writeOAuthJSON(w, http.StatusOK, map[string]any{"ok": true, "username": user})
}

func (a *adminAuth) serveLogout(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		methodNotAllowed(w, http.MethodPost)
		return
	}
	if err := r.ParseForm(); err != nil || !validAdminCSRF(r) {
		writeOAuthJSON(w, http.StatusForbidden, map[string]string{"error": "Permintaan tidak valid."})
		return
	}
	if cookie, err := r.Cookie("toolsmith_session"); err == nil && cookie.Value != "" && a.db != nil {
		_, _ = a.db.ExecContext(r.Context(), "DELETE FROM toolsmith_admin_sessions WHERE token_hash=?", hashOAuthToken(cookie.Value))
	}
	setAdminCookie(w, "toolsmith_session", "", r, -1)
	writeOAuthJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (a *adminAuth) createSession(w http.ResponseWriter, r *http.Request) bool {
	token, err := newOAuthToken()
	if err != nil || a.db == nil {
		return false
	}
	if _, err := a.db.ExecContext(r.Context(), `INSERT INTO toolsmith_admin_sessions(token_hash,expires_at) VALUES(?,?)`, hashOAuthToken(token), time.Now().Unix()+604800); err != nil {
		return false
	}
	setAdminCookie(w, "toolsmith_session", token, r, 604800)
	return true
}

func setAdminCookie(w http.ResponseWriter, name, value string, r *http.Request, maxAge int) {
	cookie := fmt.Sprintf("%s=%s; Path=/; HttpOnly; SameSite=Strict; Max-Age=%d", name, value, maxAge)
	if oauthRequestIsSecure(r) {
		cookie += "; Secure"
	}
	w.Header().Add("Set-Cookie", cookie)
}

func validAdminCSRF(r *http.Request) bool {
	provided := strings.TrimSpace(r.PostForm.Get("_csrf"))
	cookie, err := r.Cookie("toolsmith_csrf")
	return err == nil && provided != "" && constantEqual(provided, cookie.Value)
}

func adminConfigured() bool {
	return strings.TrimSpace(os.Getenv("TOOLSMITH_OAUTH_USERNAME")) != "" && strings.TrimSpace(os.Getenv("TOOLSMITH_OAUTH_PASSWORD")) != ""
}

func verifyAdminPassword(username, password string) bool {
	configuredUser, configuredPassword := strings.TrimSpace(os.Getenv("TOOLSMITH_OAUTH_USERNAME")), os.Getenv("TOOLSMITH_OAUTH_PASSWORD")
	if username == "" || configuredUser == "" || !constantEqual(username, configuredUser) || password == "" {
		return false
	}
	if strings.HasPrefix(configuredPassword, "$2a$") || strings.HasPrefix(configuredPassword, "$2b$") || strings.HasPrefix(configuredPassword, "$2y$") {
		return bcrypt.CompareHashAndPassword([]byte(configuredPassword), []byte(password)) == nil
	}
	return constantEqual(password, configuredPassword)
}

func updateAdminConfig(path, username, passwordHash, publicURL string) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	var doc yaml.Node
	if err := yaml.Unmarshal(data, &doc); err != nil {
		return err
	}
	if len(doc.Content) == 0 || doc.Content[0].Kind != yaml.MappingNode {
		return errors.New("invalid config mapping")
	}
	root := doc.Content[0]
	mapping := func(node *yaml.Node, key string) *yaml.Node {
		for i := 0; i+1 < len(node.Content); i += 2 {
			if node.Content[i].Value == key {
				return node.Content[i+1]
			}
		}
		return nil
	}
	set := func(node *yaml.Node, key, value string) {
		if target := mapping(node, key); target != nil {
			target.Kind, target.Tag, target.Value, target.Content = yaml.ScalarNode, "!!str", value, nil
			return
		}
		node.Content = append(node.Content, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: key}, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: value})
	}
	oauth := mapping(root, "oauth")
	if oauth == nil {
		oauth = &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
		root.Content = append(root.Content, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: "oauth"}, oauth)
	}
	if oauth.Kind != yaml.MappingNode {
		return errors.New("oauth config must be a mapping")
	}
	set(oauth, "username", username)
	set(oauth, "password", passwordHash)
	if publicURL != "" {
		set(oauth, "public_url", publicURL)
	}
	var output bytes.Buffer
	encoder := yaml.NewEncoder(&output)
	encoder.SetIndent(2)
	if err := encoder.Encode(&doc); err != nil {
		return err
	}
	if err := encoder.Close(); err != nil {
		return err
	}
	tmpFile, err := os.CreateTemp(filepath.Dir(path), ".toolsmith-config-setup-*")
	if err != nil {
		return err
	}
	tmp := tmpFile.Name()
	defer os.Remove(tmp)
	if err := tmpFile.Chmod(0o600); err != nil {
		_ = tmpFile.Close()
		return err
	}
	if _, err := tmpFile.Write(output.Bytes()); err != nil {
		_ = tmpFile.Close()
		return err
	}
	if err := tmpFile.Sync(); err != nil {
		_ = tmpFile.Close()
		return err
	}
	if err := tmpFile.Close(); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

func (a *adminAuth) serveToken(w http.ResponseWriter, r *http.Request) {
	if a.db == nil {
		writeOAuthJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "Penyimpanan autentikasi tidak tersedia."})
		return
	}
	if _, ok := (&oauthAuthorization{db: a.db}).session(r); !ok {
		writeOAuthJSON(w, http.StatusUnauthorized, map[string]string{"error": "Sesi administrator tidak valid."})
		return
	}
	switch r.Method {
	case http.MethodGet:
		token := configuredAPIToken()
		if token == "" {
			writeOAuthJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "API token tidak dikonfigurasi."})
			return
		}
		writeOAuthJSON(w, http.StatusOK, map[string]string{"token": token})
	case http.MethodPost:
		if err := r.ParseForm(); err != nil || !validAdminCSRF(r) {
			writeOAuthJSON(w, http.StatusForbidden, map[string]string{"error": "Permintaan tidak valid. Muat ulang halaman lalu coba lagi."})
			return
		}
		a.mu.Lock()
		defer a.mu.Unlock()
		configPath := strings.TrimSpace(os.Getenv("TOOLSMITH_CONFIG"))
		if configPath == "" {
			writeOAuthJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "Lokasi konfigurasi Toolsmith tidak tersedia; token tidak dirotasi."})
			return
		}
		var raw [32]byte
		if _, err := rand.Read(raw[:]); err != nil {
			writeOAuthJSON(w, http.StatusInternalServerError, map[string]string{"error": "Gagal membuat API token baru."})
			return
		}
		token := hex.EncodeToString(raw[:])
		if err := updateAPITokenConfig(configPath, token); err != nil {
			writeOAuthJSON(w, http.StatusInternalServerError, map[string]string{"error": "Gagal menyimpan API token baru."})
			return
		}
		// All runtime API authentication gates read this environment value on
		// each request, so the new token takes effect without a partial restart.
		if err := os.Setenv("TOOLSMITH_API_TOKEN", token); err != nil {
			writeOAuthJSON(w, http.StatusInternalServerError, map[string]string{"error": "Token tersimpan tetapi gagal diaktifkan pada proses ini."})
			return
		}
		apitoken.Set(token)
		writeOAuthJSON(w, http.StatusOK, map[string]any{"ok": true, "token": token})
	default:
		methodNotAllowed(w, "GET, POST")
	}
}

func updateAPITokenConfig(path, token string) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	var doc yaml.Node
	if err := yaml.Unmarshal(data, &doc); err != nil {
		return err
	}
	if len(doc.Content) == 0 || doc.Content[0].Kind != yaml.MappingNode {
		return errors.New("invalid config mapping")
	}
	root := doc.Content[0]
	mapping := func(node *yaml.Node, key string) *yaml.Node {
		for i := 0; i+1 < len(node.Content); i += 2 {
			if node.Content[i].Value == key {
				return node.Content[i+1]
			}
		}
		return nil
	}
	security := mapping(root, "security")
	if security == nil {
		security = &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
		root.Content = append(root.Content, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: "security"}, security)
	}
	if security.Kind != yaml.MappingNode {
		return errors.New("security config must be a mapping")
	}
	apiToken := mapping(security, "api_token")
	if apiToken == nil {
		security.Content = append(security.Content, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: "api_token"}, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: token})
	} else {
		apiToken.Kind, apiToken.Tag, apiToken.Value, apiToken.Content = yaml.ScalarNode, "!!str", token, nil
	}
	var output bytes.Buffer
	encoder := yaml.NewEncoder(&output)
	encoder.SetIndent(2)
	if err := encoder.Encode(&doc); err != nil {
		return err
	}
	if err := encoder.Close(); err != nil {
		return err
	}
	tmpFile, err := os.CreateTemp(filepath.Dir(path), ".toolsmith-token-rotate-*")
	if err != nil {
		return err
	}
	tmp := tmpFile.Name()
	defer os.Remove(tmp)
	if err := tmpFile.Chmod(0o600); err != nil {
		_ = tmpFile.Close()
		return err
	}
	if _, err := tmpFile.Write(output.Bytes()); err != nil {
		_ = tmpFile.Close()
		return err
	}
	if err := tmpFile.Sync(); err != nil {
		_ = tmpFile.Close()
		return err
	}
	if err := tmpFile.Close(); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}
