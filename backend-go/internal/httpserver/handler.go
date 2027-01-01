package httpserver

import (
	"crypto/subtle"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	"github.com/arosyihuddin/toolsmith-mcp/backend-go/internal/brain"
	"github.com/arosyihuddin/toolsmith-mcp/backend-go/internal/brainwatch"
	browserclient "github.com/arosyihuddin/toolsmith-mcp/backend-go/internal/browser"
	"github.com/arosyihuddin/toolsmith-mcp/backend-go/internal/controlplane"
	"github.com/arosyihuddin/toolsmith-mcp/backend-go/internal/dashboardevents"
	"github.com/arosyihuddin/toolsmith-mcp/backend-go/internal/database"
	"github.com/arosyihuddin/toolsmith-mcp/backend-go/internal/events"
	coremcp "github.com/arosyihuddin/toolsmith-mcp/backend-go/internal/mcp"
	"github.com/arosyihuddin/toolsmith-mcp/backend-go/internal/servermode"
	terminalclient "github.com/arosyihuddin/toolsmith-mcp/backend-go/internal/terminal"
)

type healthResponse struct {
	Status string `json:"status"`
}

// NewHandler creates the HTTP handler for health, MCP and the internal SPA.
// MCP authentication is fail-closed: TOOLSMITH_API_TOKEN must be configured.
func NewHandler(uiDir string) http.Handler {
	return newHandler(uiDir, nil, nil)
}

// NewHandlerWithStore adds the SQLite-backed Brain and dashboard event streams.
type ApplicationHandler struct {
	handler  http.Handler
	browser  *browserclient.Manager
	upstream *coremcp.UpstreamLifecycle
	terminal *terminalclient.Manager
}

func (h *ApplicationHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	h.handler.ServeHTTP(w, r)
}
func (h *ApplicationHandler) Close() {
	if h.browser != nil {
		h.browser.DisposeAll()
	}
	if h.upstream != nil {
		h.upstream.Close()
	}
	if h.terminal != nil {
		h.terminal.DisposeAll()
	}
	coremcp.CloseTunnels()
}

func NewHandlerWithStore(uiDir string, store *database.Store, bus *events.Bus) *ApplicationHandler {
	if bus == nil {
		bus = events.New()
	}
	return newHandler(uiDir, store, bus)
}

func newHandler(uiDir string, store *database.Store, bus *events.Bus) *ApplicationHandler {
	files := newStaticHandler(uiDir)
	workspace := os.Getenv("TOOLSMITH_DEFAULT_CWD")
	if workspace == "" {
		workspace, _ = os.Getwd()
	}
	token := configuredAPIToken()
	var policies *controlplane.Manager
	var db *sql.DB
	if store != nil {
		db = store.DB()
	}
	browserManager := browserclient.NewManager(token, db)
	terminalManager := terminalclient.NewManagerWithDB(token, db)
	upstreamManager := coremcp.NewUpstreamManager(db)
	var brainManager *brain.Manager
	if store != nil {
		policies = controlplane.New(store.DB(), bus)
		brainManager = brain.New(store.DB(), bus)
	}
	registry, registryErr := coremcp.RegisterCoreTools(coremcp.ToolConfig{Workspace: workspace, Brain: brainManager, DB: func() *sql.DB {
		if store != nil {
			return store.DB()
		}
		return nil
	}(), Policy: policies, Browser: browserManager, Upstream: upstreamManager, Bus: bus})
	var mcpHandler http.Handler = http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "MCP core tools unavailable", http.StatusServiceUnavailable)
	})
	if registryErr == nil {
		if policies != nil {
			mcpHandler = coremcp.NewServerWithOAuthDB(registry, token, db, policies).Handler()
		} else {
			mcpHandler = coremcp.NewServerWithOAuthDB(registry, token, db).Handler()
		}
	}
	mcpPath := os.Getenv("MCP_HTTP_PATH")
	if mcpPath == "" || !strings.HasPrefix(mcpPath, "/") {
		mcpPath = "/mcp"
	}

	mux := http.NewServeMux()
	apiHandler := http.Handler(http.HandlerFunc(protocolNotFound))
	oauthAuthorizeHandler := http.Handler(files)
	mux.HandleFunc("/health", health)
	if store != nil {
		oauthAuthorization := newOAuthAuthorization(store.DB(), files)
		mux.Handle("/oauth/token", oauthTokenEndpoint(store.DB()))
		mux.Handle("/oauth/register", oauthRegistrationEndpoint(store.DB()))
		mux.Handle("/oauth/revoke", oauthRevocationEndpoint(store.DB()))
		oauthAuthorizeHandler = http.HandlerFunc(oauthAuthorization.serveAuthorize)
		mux.Handle("/admin/session", http.HandlerFunc(oauthAuthorization.serveSession))
		mux.Handle("/api/projects/", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if !validBearerToken(r, token) {
				writeDashboardError(w, http.StatusUnauthorized, "unauthorized")
				return
			}
			parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
			if len(parts) == 3 && parts[0] == "api" && parts[1] == "projects" {
				project, err := url.PathUnescape(parts[2])
				if err != nil || project == "" {
					writeDashboardError(w, http.StatusNotFound, "project not found")
					return
				}
				serveProjectDetail(w, r, store.DB(), project)
				return
			}
			if len(parts) != 5 || parts[0] != "api" || parts[1] != "projects" || parts[3] != "brain" {
				protocolNotFound(w, r)
				return
			}
			project, err := url.PathUnescape(parts[2])
			if err != nil || project == "" {
				protocolNotFound(w, r)
				return
			}
			brainManager.ServeProject(w, r, project, parts[4])
		}))
		mux.Handle("/brain/v1/", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			action := strings.TrimPrefix(strings.TrimSuffix(r.URL.Path, "/"), "/brain/v1/")
			brainManager.ServeHub(w, r, action)
		}))
		if registryErr == nil {
			dashboardAPI := newDashboardEndpoint(store, policies, registry, token)
			mux.Handle("/api/dashboard", dashboardAPI)
			mux.Handle("/api/projects", dashboardAPI)
			mux.Handle("/api/logs", dashboardAPI)
			mux.Handle("/api/folders", dashboardAPI)
		}
	}
	mux.Handle("/browser/ws", browserManager)
	mux.Handle("/.well-known/", http.HandlerFunc(protocolNotFound))
	mux.Handle("/oauth/", http.HandlerFunc(protocolNotFound))
	mux.Handle("/browser/", http.HandlerFunc(protocolNotFound))
	mux.Handle("/oauth/authorize", oauthAuthorizeHandler)
	mux.Handle("/.well-known/oauth-authorization-server", oauthMetadataEndpoint())
	mux.Handle("/.well-known/oauth-protected-resource", oauthProtectedResourceEndpoint())
	mux.Handle("/.well-known/oauth-protected-resource/", oauthProtectedResourceEndpoint())
	mux.HandleFunc("/api/terminal/socket", terminalManager.ServeSocket)
	mux.HandleFunc("/api/terminals", terminalManager.ServeAPI)
	mux.HandleFunc("/api/terminals/", terminalManager.ServeAPI)
	mux.Handle(mcpPath, mcpHandler)
	if store != nil {
		mux.Handle("/api/server/", servermode.New(store.DB(), token))
	}
	if store != nil && bus != nil {
		mux.Handle("/brain/v1/watch", brainwatch.New(store, bus))
		mux.Handle("/api/events", dashboardevents.New(store, bus, token, policies))
		known := map[string]string{}
		fields := map[string]map[string]bool{}
		for _, tool := range registry.List() {
			known[tool.Name] = registry.Risk(tool.Name)
			fields[tool.Name] = map[string]bool{}
			for name := range tool.Fields {
				fields[tool.Name][name] = true
			}
		}
		apiHandler = controlplane.NewAPI(policies, token, known, fields)
	}
	mux.Handle("/api/", apiHandler)
	mux.Handle("/", files)
	return &ApplicationHandler{handler: mux, browser: browserManager, upstream: upstreamManager, terminal: terminalManager}
}

func validBearerToken(r *http.Request, token string) bool {
	if strings.TrimSpace(token) == "" {
		return false
	}
	parts := strings.Fields(r.Header.Get("Authorization"))
	return len(parts) == 2 && strings.EqualFold(parts[0], "Bearer") && len(parts[1]) == len(token) && subtle.ConstantTimeCompare([]byte(parts[1]), []byte(token)) == 1
}

func health(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	if r.Method == http.MethodHead {
		return
	}

	_ = json.NewEncoder(w).Encode(healthResponse{Status: "ok"})
}

type staticHandler struct {
	root       string
	fileServer http.Handler
	fallback   string
}

func newStaticHandler(uiDir string) *staticHandler {
	root, err := filepath.Abs(uiDir)
	if err != nil {
		root = filepath.Clean(uiDir)
	}

	fallback := ""
	for _, name := range []string{"index.html", "200.html"} {
		candidate := filepath.Join(root, name)
		if info, statErr := os.Stat(candidate); statErr == nil && info.Mode().IsRegular() {
			fallback = candidate
			break
		}
	}

	return &staticHandler{
		root:       root,
		fileServer: http.FileServer(http.Dir(root)),
		fallback:   fallback,
	}
}

func (h *staticHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	requestPath := filepath.Clean(filepath.FromSlash(strings.TrimPrefix(r.URL.Path, "/")))
	isRoot := requestPath == "." || requestPath == string(filepath.Separator)
	if isRoot {
		requestPath = "index.html"
	}

	// Only serve files contained by the configured UI root. The file server
	// handles URL decoding and normal static-file response semantics.
	if requestPath != ".." && !strings.HasPrefix(requestPath, ".."+string(filepath.Separator)) {
		candidate := filepath.Join(h.root, requestPath)
		if info, err := os.Stat(candidate); err == nil && info.Mode().IsRegular() {
			h.fileServer.ServeHTTP(w, r)
			return
		}
	}

	// Missing paths that look like assets should remain 404s, not HTML.
	// The root path is the exception: it should use the SPA entry point.
	if (filepath.Ext(requestPath) != "" && !isRoot) || h.fallback == "" {
		http.NotFound(w, r)
		return
	}

	http.ServeFile(w, r, h.fallback)
}
