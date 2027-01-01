package httpserver

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strings"
	"time"

	"github.com/arosyihuddin/toolsmith-mcp/backend-go/internal/oauthresource"
)

const (
	oauthAccessLifetime  = 3600
	oauthRefreshLifetime = 90 * 24 * 60 * 60
)

var oauthCodeVerifierPattern = regexp.MustCompile(`^[A-Za-z0-9._~-]{43,128}$`)

type oauthTokenResponse struct {
	AccessToken  string `json:"access_token"`
	TokenType    string `json:"token_type"`
	ExpiresIn    int64  `json:"expires_in"`
	RefreshToken string `json:"refresh_token"`
	Scope        string `json:"scope"`
}

type oauthTokenRecord struct {
	ClientID string
	Scopes   string
	Resource string
	Expires  int64
}

// oauthMetadataEndpoint implements the discovery document consumed by the
// Toolsmith browser extension before it registers its public OAuth client.
func oauthMetadataEndpoint() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.Header().Set("Allow", "GET, HEAD")
			oauthJSONError(w, http.StatusMethodNotAllowed, "invalid_request")
			return
		}
		resource := oauthresource.Resolve(r, envPublicURL(), envMCPPath())
		if resource == "" {
			oauthJSONError(w, http.StatusServiceUnavailable, "server_error")
			return
		}
		parsed, err := url.Parse(resource)
		if err != nil || parsed.Scheme == "" || parsed.Host == "" {
			oauthJSONError(w, http.StatusServiceUnavailable, "server_error")
			return
		}
		issuer := parsed.Scheme + "://" + parsed.Host
		writeOAuthJSON(w, http.StatusOK, map[string]any{
			"issuer":                                issuer,
			"authorization_endpoint":                issuer + "/oauth/authorize",
			"token_endpoint":                        issuer + "/oauth/token",
			"registration_endpoint":                 issuer + "/oauth/register",
			"revocation_endpoint":                   issuer + "/oauth/revoke",
			"response_types_supported":              []string{"code"},
			"grant_types_supported":                 []string{"authorization_code", "refresh_token"},
			"token_endpoint_auth_methods_supported": []string{"none"},
			"code_challenge_methods_supported":      []string{"S256"},
			"scopes_supported":                      []string{"mcp:tools"},
		})
	})
}

type oauthRegistrationRequest struct {
	ClientName              string   `json:"client_name"`
	RedirectURIs            []string `json:"redirect_uris"`
	GrantTypes              []string `json:"grant_types"`
	ResponseTypes           []string `json:"response_types"`
	TokenEndpointAuthMethod string   `json:"token_endpoint_auth_method"`
}

func oauthProtectedResourceEndpoint() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.Header().Set("Allow", "GET, HEAD")
			oauthJSONError(w, http.StatusMethodNotAllowed, "invalid_request")
			return
		}
		resource := oauthresource.Resolve(r, envPublicURL(), envMCPPath())
		if resource == "" {
			oauthJSONError(w, http.StatusServiceUnavailable, "server_error")
			return
		}
		parsed, err := url.Parse(resource)
		if err != nil || parsed.Scheme == "" || parsed.Host == "" {
			oauthJSONError(w, http.StatusServiceUnavailable, "server_error")
			return
		}
		writeOAuthJSON(w, http.StatusOK, map[string]any{"resource": resource, "authorization_servers": []string{parsed.Scheme + "://" + parsed.Host}, "bearer_methods_supported": []string{"header"}, "scopes_supported": []string{"mcp:tools"}})
	})
}

func oauthRevocationEndpoint(db *sql.DB) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			w.Header().Set("Allow", http.MethodPost)
			oauthJSONError(w, http.StatusMethodNotAllowed, "invalid_request")
			return
		}
		if db == nil {
			oauthJSONError(w, http.StatusServiceUnavailable, "server_error")
			return
		}
		if mediaType := strings.ToLower(strings.TrimSpace(strings.Split(r.Header.Get("Content-Type"), ";")[0])); mediaType != "application/x-www-form-urlencoded" {
			oauthJSONError(w, http.StatusBadRequest, "invalid_request")
			return
		}
		if err := r.ParseForm(); err != nil {
			oauthJSONError(w, http.StatusBadRequest, "invalid_request")
			return
		}
		token, clientID := strings.TrimSpace(r.PostForm.Get("token")), strings.TrimSpace(r.PostForm.Get("client_id"))
		if token != "" && clientID != "" {
			_, _ = db.ExecContext(r.Context(), "DELETE FROM oauth_tokens WHERE token_hash=? AND client_id=?", hashOAuthToken(token), clientID)
		}
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(http.StatusOK)
	})
}

func oauthRegistrationEndpoint(db *sql.DB) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			w.Header().Set("Allow", http.MethodPost)
			oauthJSONError(w, http.StatusMethodNotAllowed, "invalid_request")
			return
		}
		if db == nil {
			oauthJSONError(w, http.StatusServiceUnavailable, "server_error")
			return
		}
		if mediaType := strings.ToLower(strings.TrimSpace(strings.Split(r.Header.Get("Content-Type"), ";")[0])); mediaType != "application/json" {
			oauthJSONError(w, http.StatusBadRequest, "invalid_client_metadata")
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, 32*1024)
		var body oauthRegistrationRequest
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			oauthJSONError(w, http.StatusBadRequest, "invalid_client_metadata")
			return
		}
		if len(body.RedirectURIs) == 0 || len(body.RedirectURIs) > 20 {
			oauthJSONError(w, http.StatusBadRequest, "invalid_redirect_uri")
			return
		}
		for _, redirect := range body.RedirectURIs {
			if !validOAuthRedirectURI(redirect) {
				oauthJSONError(w, http.StatusBadRequest, "invalid_redirect_uri")
				return
			}
		}
		if body.TokenEndpointAuthMethod != "" && body.TokenEndpointAuthMethod != "none" {
			oauthJSONError(w, http.StatusBadRequest, "invalid_client_metadata")
			return
		}
		grants := []string{"authorization_code", "refresh_token"}
		if body.GrantTypes != nil {
			grants = filterOAuthValues(body.GrantTypes, grants)
		}
		if !containsString(grants, "authorization_code") {
			oauthJSONError(w, http.StatusBadRequest, "invalid_client_metadata")
			return
		}
		responses := []string{"code"}
		if body.ResponseTypes != nil {
			responses = filterOAuthValues(body.ResponseTypes, []string{"code"})
		}
		if !containsString(responses, "code") {
			oauthJSONError(w, http.StatusBadRequest, "invalid_client_metadata")
			return
		}
		clientID, err := newOAuthToken()
		if err != nil {
			oauthJSONError(w, http.StatusInternalServerError, "server_error")
			return
		}
		name := strings.TrimSpace(body.ClientName)
		if name == "" {
			name = "MCP client"
		}
		if len(name) > 120 {
			name = name[:120]
		}
		redirectJSON, _ := json.Marshal(body.RedirectURIs)
		grantJSON, _ := json.Marshal(grants)
		responseJSON, _ := json.Marshal(responses)
		if _, err := db.ExecContext(r.Context(), `INSERT INTO oauth_clients(client_id,client_name,redirect_uris,grant_types,response_types,token_endpoint_auth_method,created_at) VALUES(?,?,?,?,?,'none',?)`, clientID, name, string(redirectJSON), string(grantJSON), string(responseJSON), time.Now().Unix()); err != nil {
			oauthJSONError(w, http.StatusInternalServerError, "server_error")
			return
		}
		writeOAuthJSON(w, http.StatusCreated, map[string]any{
			"client_id":                  clientID,
			"client_name":                name,
			"redirect_uris":              body.RedirectURIs,
			"grant_types":                grants,
			"response_types":             responses,
			"token_endpoint_auth_method": "none",
			"client_id_issued_at":        time.Now().Unix(),
		})
	})
}

func validOAuthRedirectURI(raw string) bool {
	parsed, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || parsed == nil || parsed.Host == "" || parsed.User != nil || parsed.Fragment != "" {
		return false
	}
	if parsed.Scheme == "https" {
		return true
	}
	if parsed.Scheme != "http" {
		return false
	}
	host := strings.ToLower(parsed.Hostname())
	return host == "localhost" || host == "127.0.0.1" || host == "::1"
}

func filterOAuthValues(values, allowed []string) []string {
	out := make([]string, 0, len(values))
	for _, value := range values {
		if containsString(allowed, value) && !containsString(out, value) {
			out = append(out, value)
		}
	}
	return out
}

func writeOAuthJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Pragma", "no-cache")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

func protocolNotFound(w http.ResponseWriter, r *http.Request) {
	oauthJSONError(w, http.StatusNotFound, "not_found")
}

func oauthTokenEndpoint(db *sql.DB) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Pragma", "no-cache")
		if r.Method != http.MethodPost {
			w.Header().Set("Allow", http.MethodPost)
			oauthJSONError(w, http.StatusMethodNotAllowed, "invalid_request")
			return
		}
		if db == nil {
			oauthJSONError(w, http.StatusServiceUnavailable, "server_error")
			return
		}
		if mediaType := strings.ToLower(strings.TrimSpace(strings.Split(r.Header.Get("Content-Type"), ";")[0])); mediaType != "application/x-www-form-urlencoded" {
			oauthJSONError(w, http.StatusBadRequest, "invalid_request")
			return
		}
		if err := r.ParseForm(); err != nil {
			oauthJSONError(w, http.StatusBadRequest, "invalid_request")
			return
		}
		clientID := strings.TrimSpace(r.PostForm.Get("client_id"))
		if clientID == "" {
			oauthJSONError(w, http.StatusUnauthorized, "invalid_client")
			return
		}
		var grantTypesJSON, authMethod string
		if err := db.QueryRowContext(r.Context(), `SELECT grant_types,token_endpoint_auth_method FROM oauth_clients WHERE client_id=?`, clientID).Scan(&grantTypesJSON, &authMethod); err != nil {
			oauthJSONError(w, http.StatusUnauthorized, "invalid_client")
			return
		}
		if authMethod != "none" {
			oauthJSONError(w, http.StatusUnauthorized, "invalid_client")
			return
		}
		var grantTypes []string
		if json.Unmarshal([]byte(grantTypesJSON), &grantTypes) != nil {
			oauthJSONError(w, http.StatusUnauthorized, "invalid_client")
			return
		}
		resource := oauthresource.Resolve(r, envPublicURL(), envMCPPath())
		if resource == "" {
			oauthJSONError(w, http.StatusServiceUnavailable, "server_error")
			return
		}
		if suppliedResource := strings.TrimSpace(r.PostForm.Get("resource")); suppliedResource != "" && suppliedResource != resource {
			oauthJSONError(w, http.StatusBadRequest, "invalid_target")
			return
		}
		now := time.Now().Unix()
		switch r.PostForm.Get("grant_type") {
		case "authorization_code":
			if !containsString(grantTypes, "authorization_code") {
				oauthJSONError(w, http.StatusBadRequest, "unauthorized_client")
				return
			}
			issueAuthorizationCodeTokens(w, r, db, clientID, resource, now)
		case "refresh_token":
			if !containsString(grantTypes, "refresh_token") {
				oauthJSONError(w, http.StatusBadRequest, "unauthorized_client")
				return
			}
			rotateRefreshToken(w, r, db, clientID, resource, now)
		default:
			oauthJSONError(w, http.StatusBadRequest, "unsupported_grant_type")
		}
	})
}

func envPublicURL() string { return strings.TrimSpace(os.Getenv("MCP_PUBLIC_URL")) }
func envMCPPath() string {
	path := strings.TrimSpace(os.Getenv("MCP_HTTP_PATH"))
	if path == "" {
		return "/mcp"
	}
	return path
}

func issueAuthorizationCodeTokens(w http.ResponseWriter, r *http.Request, db *sql.DB, clientID, resource string, now int64) {
	code := strings.TrimSpace(r.PostForm.Get("code"))
	if code == "" {
		oauthJSONError(w, http.StatusBadRequest, "invalid_grant")
		return
	}
	verifier := r.PostForm.Get("code_verifier")
	tx, err := db.BeginTx(r.Context(), &sql.TxOptions{Isolation: sql.LevelSerializable})
	if err != nil {
		oauthJSONError(w, http.StatusInternalServerError, "server_error")
		return
	}
	defer tx.Rollback()
	var saved oauthCodeRecord
	err = tx.QueryRowContext(r.Context(), `DELETE FROM oauth_codes WHERE code_hash=? AND client_id=? AND redirect_uri=? AND resource=? AND expires_at>=? RETURNING client_id,redirect_uri,code_challenge,scopes,resource,expires_at`, hashOAuthToken(code), clientID, r.PostForm.Get("redirect_uri"), resource, now).Scan(&saved.ClientID, &saved.RedirectURI, &saved.CodeChallenge, &saved.Scopes, &saved.Resource, &saved.Expires)
	if err != nil || !validOAuthCodeVerifier(verifier, saved.CodeChallenge) || !validOAuthScopes(saved.Scopes) {
		oauthJSONError(w, http.StatusBadRequest, "invalid_grant")
		return
	}
	response, err := insertOAuthTokenPair(r.Context(), tx, clientID, saved.Scopes, resource, now)
	if err != nil {
		oauthJSONError(w, http.StatusInternalServerError, "server_error")
		return
	}
	if err = tx.Commit(); err != nil {
		oauthJSONError(w, http.StatusInternalServerError, "server_error")
		return
	}
	writeOAuthTokenResponse(w, response)
}

type oauthCodeRecord struct {
	ClientID, RedirectURI, CodeChallenge, Scopes, Resource string
	Expires                                                int64
}

func rotateRefreshToken(w http.ResponseWriter, r *http.Request, db *sql.DB, clientID, resource string, now int64) {
	refresh := strings.TrimSpace(r.PostForm.Get("refresh_token"))
	if refresh == "" {
		oauthJSONError(w, http.StatusBadRequest, "invalid_grant")
		return
	}
	tx, err := db.BeginTx(r.Context(), &sql.TxOptions{Isolation: sql.LevelSerializable})
	if err != nil {
		oauthJSONError(w, http.StatusInternalServerError, "server_error")
		return
	}
	defer tx.Rollback()
	var saved oauthTokenRecord
	err = tx.QueryRowContext(r.Context(), `DELETE FROM oauth_tokens WHERE token_hash=? AND token_type='refresh' AND client_id=? AND resource=? AND expires_at>=? RETURNING client_id,scopes,resource,expires_at`, hashOAuthToken(refresh), clientID, resource, now).Scan(&saved.ClientID, &saved.Scopes, &saved.Resource, &saved.Expires)
	if err != nil || !validOAuthScopes(saved.Scopes) {
		oauthJSONError(w, http.StatusBadRequest, "invalid_grant")
		return
	}
	response, err := insertOAuthTokenPair(r.Context(), tx, clientID, saved.Scopes, resource, now)
	if err != nil {
		oauthJSONError(w, http.StatusInternalServerError, "server_error")
		return
	}
	if err = tx.Commit(); err != nil {
		oauthJSONError(w, http.StatusInternalServerError, "server_error")
		return
	}
	writeOAuthTokenResponse(w, response)
}

func insertOAuthTokenPair(ctx context.Context, tx *sql.Tx, clientID, scopes, resource string, now int64) (oauthTokenResponse, error) {
	access, err := newOAuthToken()
	if err != nil {
		return oauthTokenResponse{}, err
	}
	refresh, err := newOAuthToken()
	if err != nil {
		return oauthTokenResponse{}, err
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO oauth_tokens(token_hash,client_id,token_type,scopes,resource,expires_at,created_at) VALUES(?,?,'access',?,?,?,?)`, hashOAuthToken(access), clientID, scopes, resource, now+oauthAccessLifetime, now); err != nil {
		return oauthTokenResponse{}, err
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO oauth_tokens(token_hash,client_id,token_type,scopes,resource,expires_at,created_at) VALUES(?,?,'refresh',?,?,?,?)`, hashOAuthToken(refresh), clientID, scopes, resource, now+oauthRefreshLifetime, now); err != nil {
		return oauthTokenResponse{}, err
	}
	var tokenScopes []string
	if err := json.Unmarshal([]byte(scopes), &tokenScopes); err != nil {
		return oauthTokenResponse{}, err
	}
	return oauthTokenResponse{AccessToken: access, TokenType: "Bearer", ExpiresIn: oauthAccessLifetime, RefreshToken: refresh, Scope: strings.Join(tokenScopes, " ")}, nil
}

func writeOAuthTokenResponse(w http.ResponseWriter, response oauthTokenResponse) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_ = json.NewEncoder(w).Encode(response)
}

func validOAuthCodeVerifier(verifier, challenge string) bool {
	if !oauthCodeVerifierPattern.MatchString(verifier) || challenge == "" {
		return false
	}
	digest := sha256.Sum256([]byte(verifier))
	computed := base64.RawURLEncoding.EncodeToString(digest[:])
	return len(computed) == len(challenge) && subtle.ConstantTimeCompare([]byte(computed), []byte(challenge)) == 1
}

func validOAuthScopes(raw string) bool {
	var scopes []string
	if json.Unmarshal([]byte(raw), &scopes) != nil || len(scopes) == 0 {
		return false
	}
	for _, scope := range scopes {
		if scope != "mcp:tools" {
			return false
		}
	}
	return true
}

func newOAuthToken() (string, error) {
	buffer := make([]byte, 32)
	if _, err := rand.Read(buffer); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(buffer), nil
}

func hashOAuthToken(token string) string {
	digest := sha256.Sum256([]byte(token))
	return hex.EncodeToString(digest[:])
}

func containsString(values []string, wanted string) bool {
	for _, value := range values {
		if value == wanted {
			return true
		}
	}
	return false
}

func oauthJSONError(w http.ResponseWriter, status int, code string) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": code})
}
