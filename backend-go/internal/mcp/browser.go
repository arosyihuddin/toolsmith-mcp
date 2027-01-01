package mcp

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"mime"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode"

	browserclient "github.com/arosyihuddin/toolsmith-mcp/backend-go/internal/browser"
	"github.com/arosyihuddin/toolsmith-mcp/backend-go/internal/securefs"
)

const browserHint = "Requires the Toolsmith browser extension connected with browser control enabled."
const browserTypeCommandTimeout = 5 * time.Minute

var browserRefRE = regexp.MustCompile(`^(?:\[ref=)?((?:f\d+:)?e\d+)\]?$`)

func normalizeBrowserRef(ref string) string {
	ref = strings.TrimSpace(ref)
	if match := browserRefRE.FindStringSubmatch(ref); len(match) == 2 {
		return match[1]
	}
	return ref
}
func browserString(args map[string]any, key string, required bool) (string, error) {
	v, ok := args[key]
	if !ok {
		if required {
			return "", fmt.Errorf("%s is required", key)
		}
		return "", nil
	}
	s, ok := v.(string)
	if !ok || required && strings.TrimSpace(s) == "" {
		return "", fmt.Errorf("%s must be a non-empty string", key)
	}
	return s, nil
}
func browserInt(args map[string]any, key string, fallback, min, max int) (int, error) {
	return intArg(args, key, fallback, min, max)
}
func browserBool(args map[string]any, key string, fallback bool) (bool, error) {
	return boolArg(args, key, fallback)
}
func browserArray(args map[string]any, key string) ([]any, error) {
	v, ok := args[key]
	if !ok {
		return nil, nil
	}
	items, ok := v.([]any)
	if !ok {
		if strings, yes := v.([]string); yes {
			items = make([]any, len(strings))
			for i, x := range strings {
				items[i] = x
			}
			ok = true
		}
	}
	if !ok {
		return nil, fmt.Errorf("%s must be an array", key)
	}
	return items, nil
}
func browserClient(args map[string]any) string {
	s, _ := browserString(args, "client", false)
	return s
}
func browserTabParams(args map[string]any) map[string]any {
	out := map[string]any{}
	if v, ok := args["tabId"]; ok {
		out["tabId"] = v
	}
	return out
}

type browserCallerContextKey struct{}

func browserCallerFromClientInfo(info map[string]any) *browserclient.Caller {
	if info == nil {
		return nil
	}
	clean := func(value any) string {
		text, ok := value.(string)
		if !ok {
			return ""
		}
		text = strings.TrimSpace(strings.Map(func(r rune) rune {
			if unicode.IsControl(r) {
				return -1
			}
			return r
		}, text))
		if len(text) > 80 {
			text = text[:80]
		}
		return text
	}
	name := clean(info["name"])
	if name == "" {
		return nil
	}
	caller := &browserclient.Caller{Name: name}
	if title := clean(info["title"]); title != "" {
		caller.Title = title
	}
	if version := clean(info["version"]); version != "" {
		caller.Version = version
	}
	icons, _ := info["icons"].([]any)
	ordered := append([]any(nil), icons...)
	sort.SliceStable(ordered, func(i, j int) bool {
		mimeType := func(v any) string {
			if item, ok := v.(map[string]any); ok {
				if text, ok := item["mimeType"].(string); ok {
					return text
				}
			}
			return ""
		}
		return strings.Contains(strings.ToLower(mimeType(ordered[i])), "svg") && !strings.Contains(strings.ToLower(mimeType(ordered[j])), "svg")
	})
	for _, item := range ordered {
		icon, ok := item.(map[string]any)
		if !ok {
			continue
		}
		src, ok := icon["src"].(string)
		if !ok {
			continue
		}
		src = strings.TrimSpace(strings.Map(func(r rune) rune {
			if unicode.IsControl(r) {
				return -1
			}
			return r
		}, src))
		if strings.HasPrefix(strings.ToLower(src), "data:image/") {
			if len(src) <= 96*1024 && regexp.MustCompile(`(?i)^data:image/(png|jpeg|webp|gif|svg\+xml);base64,[A-Za-z0-9+/=]+$`).MatchString(src) {
				caller.Icon = src
				break
			}
			continue
		}
		parsed, err := url.Parse(src)
		if err == nil && parsed.Scheme == "https" && parsed.Host != "" && parsed.User == nil && len(src) <= 2048 {
			caller.Icon = parsed.String()
			break
		}
	}
	return caller
}
func browserDispatch(ctx context.Context, m *browserclient.Manager, method string, params map[string]any, args map[string]any, timeout time.Duration) (any, error) {
	caller, _ := ctx.Value(browserCallerContextKey{}).(*browserclient.Caller)
	return m.Dispatch(ctx, method, params, browserclient.DispatchOptions{Client: browserClient(args), Timeout: timeout, Caller: caller})
}
func browserToolDefinitions() []Tool {
	client := ToolField{Type: "string", MinLength: intPtr(1), Description: "Browser extension clientId or label; defaults to the most recently connected extension."}
	tab := ToolField{Type: "integer", Minimum: intPtr(1), Description: "Tab id from browser_tab_list. Defaults to the active tab."}
	ref := ToolField{Type: "string", Required: true, MinLength: intPtr(1), Description: "Element ref from the latest browser_snapshot."}
	return []Tool{
		newTool("browser_tab_list", "List open tabs and connected browser clients. "+browserHint, map[string]ToolField{"client": client}),
		newTool("browser_tab_new", "Open a new browser tab, optionally at an http, https or about URL. "+browserHint, map[string]ToolField{"url": {Type: "string", MinLength: intPtr(1)}, "client": client}),
		newTool("browser_tab_close", "Close a browser tab by id. "+browserHint, map[string]ToolField{"tabId": {Type: "integer", Required: true, Minimum: intPtr(1)}, "client": client}),
		newTool("browser_done", "Finish one Toolsmith tab group. "+browserHint, map[string]ToolField{"groupId": {Type: "integer", Required: true, Minimum: intPtr(1)}, "closeTabs": {Type: "boolean"}, "client": client}),
		newTool("browser_tab_select", "Make a browser tab active. "+browserHint, map[string]ToolField{"tabId": {Type: "integer", Required: true, Minimum: intPtr(1)}, "client": client}),
		newTool("browser_navigate", "Navigate a tab to an http, https or about URL. "+browserHint, map[string]ToolField{"url": {Type: "string", Required: true, MinLength: intPtr(1)}, "tabId": tab, "client": client}),
		newTool("browser_snapshot", "Capture an accessibility-style page snapshot. "+browserHint, map[string]ToolField{"tabId": tab, "client": client}),
		newTool("browser_inspect_dom", "Read-only inspection of matching DOM elements and ancestors. "+browserHint, map[string]ToolField{"selector": {Type: "string", Required: true, MinLength: intPtr(1), MaxLength: intPtr(500)}, "index": {Type: "integer", Minimum: intPtr(0), Maximum: intPtr(10000)}, "maxResults": {Type: "integer", Minimum: intPtr(1), Maximum: intPtr(5)}, "ancestorDepth": {Type: "integer", Minimum: intPtr(0), Maximum: intPtr(10)}, "tabId": tab, "client": client}),
		newTool("browser_click", "Click an element by snapshot ref. "+browserHint, map[string]ToolField{"ref": ref, "button": {Type: "string", Enum: []string{"left", "right", "middle"}}, "clickCount": {Type: "integer", Minimum: intPtr(1), Maximum: intPtr(2)}, "modifiers": {Type: "array", ItemsType: "string", ItemsEnum: []string{"Alt", "Control", "Meta", "Shift"}, MaxItems: intPtr(4)}, "tabId": tab, "client": client}),
		newTool("browser_handle_dialog", "Accept or dismiss the next alert, confirm or prompt. "+browserHint, map[string]ToolField{"action": {Type: "string", Required: true, Enum: []string{"accept", "dismiss"}}, "promptText": {Type: "string", MaxLength: intPtr(2000)}, "tabId": tab, "client": client}),
		newTool("browser_upload_file", "Upload regular workspace files to a page file input or drop zone. Always requires approval. "+browserHint, map[string]ToolField{"ref": ref, "paths": {Type: "array", Required: true, ItemsType: "string", ItemsMinLength: intPtr(1), ItemsMaxLength: intPtr(1000), MinItems: intPtr(1), MaxItems: intPtr(10)}, "expectedHost": {Type: "string", Required: true, MinLength: intPtr(1), MaxLength: intPtr(253), Pattern: `(?i)^[a-z0-9.-]+$`}, "tabId": tab, "client": client}),
		newTool("browser_downloads", "List or wait for downloads started by Toolsmith tabs. "+browserHint, map[string]ToolField{"action": {Type: "string", Enum: []string{"list", "wait"}}, "timeoutMs": {Type: "integer", Minimum: intPtr(100), Maximum: intPtr(30000)}, "client": client}),
		newTool("browser_hover", "Hover over an element by snapshot ref. "+browserHint, map[string]ToolField{"ref": ref, "tabId": tab, "client": client}),
		newTool("browser_drag", "Drag one element onto another by snapshot refs. "+browserHint, map[string]ToolField{"from": {Type: "string", Required: true, MinLength: intPtr(1)}, "to": {Type: "string", Required: true, MinLength: intPtr(1)}, "offsetX": {Type: "number", Minimum: intPtr(0), Maximum: intPtr(10000)}, "offsetY": {Type: "number", Minimum: intPtr(0), Maximum: intPtr(10000)}, "tabId": tab, "client": client}),
		newTool("browser_type", "Type text into an element by snapshot ref. "+browserHint, map[string]ToolField{"ref": ref, "text": {Type: "string", Required: true}, "submit": {Type: "boolean"}, "tabId": tab, "client": client}),
		newTool("browser_press_key", "Press a keyboard key in the page. "+browserHint, map[string]ToolField{"key": {Type: "string", Required: true, MinLength: intPtr(1)}, "tabId": tab, "client": client}),
		newTool("browser_screenshot", "Capture a PNG screenshot of the visible browser tab. "+browserHint, map[string]ToolField{"tabId": tab, "client": client}),
		newTool("browser_back", "Go back one page in tab history. "+browserHint, map[string]ToolField{"tabId": tab, "client": client}),
		newTool("browser_forward", "Go forward one page in tab history. "+browserHint, map[string]ToolField{"tabId": tab, "client": client}),
		newTool("browser_reload", "Reload the page. "+browserHint, map[string]ToolField{"tabId": tab, "client": client}),
		newTool("browser_scroll", "Scroll page or scrollable element. "+browserHint, map[string]ToolField{"ref": {Type: "string"}, "direction": {Type: "string", Enum: []string{"up", "down", "left", "right"}}, "amount": {Type: "integer", Minimum: intPtr(1), Maximum: intPtr(20000)}, "to": {Type: "string", Enum: []string{"top", "bottom", "left", "right"}}, "tabId": tab, "client": client}),
		newTool("browser_select_option", "Select native dropdown option values or labels. "+browserHint, map[string]ToolField{"ref": ref, "values": {Type: "array", Required: true, ItemsType: "string", ItemsMinLength: intPtr(1), MinItems: intPtr(1), MaxItems: intPtr(50)}, "tabId": tab, "client": client}),
		newTool("browser_wait_for", "Wait for text, text disappearance, selector, or new tab. "+browserHint, map[string]ToolField{"text": {Type: "string", MinLength: intPtr(1)}, "textGone": {Type: "string", MinLength: intPtr(1)}, "selector": {Type: "string", MinLength: intPtr(1), MaxLength: intPtr(500)}, "newTab": {Type: "boolean"}, "timeoutMs": {Type: "integer", Minimum: intPtr(100), Maximum: intPtr(30000)}, "tabId": tab, "client": client}),
		newTool("browser_get_text", "Read readable page content as compact Markdown. "+browserHint, map[string]ToolField{"ref": {Type: "string"}, "maxChars": {Type: "integer", Minimum: intPtr(500), Maximum: intPtr(100000)}, "tabId": tab, "client": client}),
		newTool("browser_list_credentials", "List saved browser accounts without exposing passwords. "+browserHint, map[string]ToolField{}),
		newTool("browser_fill_credential", "Fill a saved credential into an allowed-domain login form. Secrets are sent only to the extension. "+browserHint, map[string]ToolField{"credential": {Type: "string", Required: true, MinLength: intPtr(1), MaxLength: intPtr(64)}, "ref": ref, "usernameRef": {Type: "string", MinLength: intPtr(1)}, "submit": {Type: "boolean"}, "tabId": tab, "client": client}),
		newTool("browser_wait", "Wait in the browser for a bounded duration. "+browserHint, map[string]ToolField{"ms": {Type: "integer", Required: true, Minimum: intPtr(0), Maximum: intPtr(60000)}, "client": client}),
	}
}
func browserURL(raw string) (string, error) {
	parsed, err := url.Parse(raw)
	if err != nil || parsed.Scheme == "" {
		return "", fmt.Errorf("invalid URL: %s", raw)
	}
	if parsed.Scheme != "http" && parsed.Scheme != "https" && parsed.Scheme != "about" {
		return "", fmt.Errorf("Refusing to open non-web URL scheme '%s'. Only http, https, and about URLs are allowed.", parsed.Scheme)
	}
	if (parsed.Scheme == "http" || parsed.Scheme == "https") && parsed.Host == "" {
		return "", fmt.Errorf("URL host is required")
	}
	return parsed.String(), nil
}
func browserDispatchParams(args map[string]any, keys ...string) map[string]any {
	out := map[string]any{}
	for _, key := range keys {
		if value, ok := args[key]; ok {
			out[key] = value
		}
	}
	for _, key := range []string{"ref", "from", "to", "usernameRef"} {
		if ref, ok := out[key].(string); ok {
			out[key] = normalizeBrowserRef(ref)
		}
	}
	return out
}
func browserUploadFiles(config ToolConfig, paths []any) ([]map[string]any, error) {
	if len(paths) == 0 {
		return nil, fmt.Errorf("Give at least one file path.")
	}
	if len(paths) > 10 {
		return nil, fmt.Errorf("At most 10 files per upload.")
	}
	workspace := config.Workspace
	files := make([]map[string]any, 0, len(paths))
	total := 0
	blockedSegments := map[string]bool{".git": true, ".ssh": true, ".gnupg": true, ".aws": true, ".azure": true, ".kube": true, ".docker": true, ".toolsmith": true, ".config": true}
	blockedNames := regexp.MustCompile(`(?i)^(\.env(\..*)?|id_(rsa|dsa|ecdsa|ed25519)(\.pub)?|.*\.(pem|key|p12|pfx|jks|keystore|kdbx|gpg|asc)|\.(npmrc|pypirc|netrc|pgpass|git-credentials)|credentials(\.json)?|config\.ya?ml|.*\.(db|sqlite|sqlite3)(-wal|-shm)?)$`)
	for _, raw := range paths {
		input, ok := raw.(string)
		if !ok || strings.TrimSpace(input) == "" {
			return nil, fmt.Errorf("upload paths must be non-empty strings")
		}
		target := input
		if !filepath.IsAbs(target) {
			target = filepath.Join(workspace, target)
		}
		target, err := filepath.Abs(target)
		if err != nil {
			return nil, err
		}
		rel, err := filepath.Rel(workspace, target)
		if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(os.PathSeparator)) {
			return nil, fmt.Errorf("'%s' is outside the workspace; only workspace files can be uploaded.", input)
		}
		parts := strings.Split(rel, string(os.PathSeparator))
		for _, part := range parts {
			if blockedSegments[strings.ToLower(part)] {
				return nil, fmt.Errorf("Refusing to upload '%s': folder '%s' is never uploaded.", input, part)
			}
		}
		name := filepath.Base(target)
		if blockedNames.MatchString(name) {
			return nil, fmt.Errorf("Refusing to upload '%s': file may hold secrets and is never uploaded.", input)
		}
		if dataDir := strings.TrimSpace(os.Getenv("TOOLSMITH_DATA_DIR")); dataDir != "" {
			absoluteData, _ := filepath.Abs(dataDir)
			if relData, relErr := filepath.Rel(absoluteData, target); relErr == nil && (relData == "." || relData != ".." && !strings.HasPrefix(relData, ".."+string(os.PathSeparator))) {
				return nil, fmt.Errorf("'%s' is Toolsmith data and is never uploaded.", input)
			}
		}
		data, err := securefs.ReadFile(target)
		if err != nil {
			return nil, fmt.Errorf("read upload file %q: %w", input, err)
		}
		if len(data) > 10<<20 {
			return nil, fmt.Errorf("'%s' exceeds 10 MB per-file upload limit.", input)
		}
		total += len(data)
		if total > 25<<20 {
			return nil, fmt.Errorf("these files exceed the 25 MB total upload limit")
		}
		mimeType := mime.TypeByExtension(filepath.Ext(name))
		if mimeType == "" {
			mimeType = "application/octet-stream"
		}
		files = append(files, map[string]any{"name": name, "mimeType": strings.Split(mimeType, ";")[0], "size": len(data), "data": base64.StdEncoding.EncodeToString(data)})
	}
	return files, nil
}
func decryptBrowserSecret(value string) (string, error) {
	key := os.Getenv("TOOLSMITH_ENCRYPTION_KEY")
	if key == "" {
		key = os.Getenv("TOOLSMITH_SUDO_ENCRYPTION_KEY")
	}
	if len(key) < 32 {
		return "", fmt.Errorf("security.encryption_key (TOOLSMITH_ENCRYPTION_KEY) must be configured with at least 32 characters before using saved browser credentials.")
	}
	parts := strings.Split(value, ".")
	if len(parts) != 3 {
		return "", fmt.Errorf("invalid encrypted browser credential")
	}
	iv, err := base64.StdEncoding.DecodeString(parts[0])
	if err != nil {
		return "", err
	}
	tag, err := base64.StdEncoding.DecodeString(parts[1])
	if err != nil {
		return "", err
	}
	ciphertext, err := base64.StdEncoding.DecodeString(parts[2])
	if err != nil {
		return "", err
	}
	block, err := aes.NewCipher([]byte(key)[:32])
	if err != nil {
		return "", err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return "", err
	}
	combined := append(ciphertext, tag...)
	plain, err := gcm.Open(nil, iv, combined, nil)
	if err != nil {
		return "", fmt.Errorf("cannot decrypt saved browser credential: %w", err)
	}
	return string(plain), nil
}
func browserCredentialsList(db *sql.DB) (any, error) {
	if db == nil {
		return map[string]any{"credentials": []any{}}, nil
	}
	rows, err := db.Query("SELECT name,COALESCE(label,''),username_secret,domains,hide_username FROM browser_credentials ORDER BY name")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []map[string]any{}
	for rows.Next() {
		var name, label, usernameSecret, domains string
		var hide bool
		if err := rows.Scan(&name, &label, &usernameSecret, &domains, &hide); err != nil {
			return nil, err
		}
		var domainList []string
		_ = json.Unmarshal([]byte(domains), &domainList)
		username := ""
		if usernameSecret != "" {
			username, _ = decryptBrowserSecret(usernameSecret)
		}
		if hide {
			username = maskBrowserUsername(username)
		}
		out = append(out, map[string]any{"name": name, "label": label, "domains": domainList, "username": username, "usernameHidden": hide})
	}
	return map[string]any{"credentials": out}, rows.Err()
}
func maskBrowserUsername(username string) string {
	if username == "" {
		return ""
	}
	if at := strings.Index(username, "@"); at > 0 {
		return username[:1] + "***" + username[at:]
	}
	if len(username) <= 2 {
		return "***"
	}
	return username[:1] + "***" + username[len(username)-1:]
}
func browserFillCredential(ctx context.Context, config ToolConfig, args map[string]any, manager *browserclient.Manager) (any, error) {
	if config.DB == nil {
		return nil, fmt.Errorf("browser credential storage is unavailable")
	}
	name, _ := browserString(args, "credential", true)
	var passwordSecret, usernameSecret, domains string
	var hide bool
	err := config.DB.QueryRowContext(ctx, "SELECT password_secret,COALESCE(username_secret,''),domains,hide_username FROM browser_credentials WHERE name=?", name).Scan(&passwordSecret, &usernameSecret, &domains, &hide)
	if err == sql.ErrNoRows {
		return nil, fmt.Errorf("saved browser account %q was not found", name)
	}
	if err != nil {
		return nil, err
	}
	password, err := decryptBrowserSecret(passwordSecret)
	if err != nil {
		return nil, err
	}
	params := browserDispatchParams(args, "ref", "tabId")
	if args["submit"] == true {
		params["submit"] = true
	}
	if usernameRef, ok := args["usernameRef"].(string); ok && usernameRef != "" {
		if usernameSecret == "" {
			return nil, fmt.Errorf("saved account %q has no username", name)
		}
		username, err := decryptBrowserSecret(usernameSecret)
		if err != nil {
			return nil, err
		}
		params["usernameRef"] = normalizeBrowserRef(usernameRef)
		params["secret"] = map[string]any{"password": password, "username": username}
	} else {
		params["secret"] = map[string]any{"password": password}
	}
	var allowed []string
	if err = json.Unmarshal([]byte(domains), &allowed); err != nil {
		return nil, fmt.Errorf("saved account domains are invalid")
	}
	params["credential"] = name
	params["domains"] = allowed
	params["maskUsername"] = hide
	result, err := browserDispatch(ctx, manager, "fill_credential", params, args, 0)
	if err == nil {
		_, _ = config.DB.ExecContext(ctx, "UPDATE browser_credentials SET last_used_at=?,updated_at=? WHERE name=?", time.Now().UTC().Format(time.RFC3339Nano), time.Now().UTC().Format(time.RFC3339Nano), name)
	}
	return result, err
}
func registerBrowserTools(registry *Registry, config ToolConfig, manager *browserclient.Manager) error {
	if manager == nil {
		return nil
	}
	defs := browserToolDefinitions()
	for _, tool := range defs {
		toolCopy := tool
		handler := func(ctx context.Context, args map[string]any) (any, error) {
			return callBrowserTool(ctx, config, manager, toolCopy.Name, args)
		}
		if err := registry.Register(tool, handler); err != nil {
			return err
		}
	}
	return nil
}
func callBrowserTool(ctx context.Context, config ToolConfig, m *browserclient.Manager, name string, args map[string]any) (any, error) {
	if name == "browser_list_credentials" {
		return browserCredentialsList(config.DB)
	}
	if name == "browser_fill_credential" {
		return browserFillCredential(ctx, config, args, m)
	}
	if name == "browser_tab_list" {
		tabs, err := browserDispatch(ctx, m, "tabs.list", map[string]any{}, args, 0)
		if err != nil {
			return nil, err
		}
		return map[string]any{"clients": m.ListClients(), "tabs": tabs}, nil
	}
	if name == "browser_tab_new" || name == "browser_navigate" {
		if raw, ok := args["url"].(string); ok {
			url, err := browserURL(raw)
			if err != nil {
				return nil, err
			}
			args["url"] = url
		}
	}
	if name == "browser_upload_file" {
		paths, err := browserArray(args, "paths")
		if err != nil {
			return nil, err
		}
		files, err := browserUploadFiles(config, paths)
		if err != nil {
			return nil, err
		}
		host, _ := browserString(args, "expectedHost", true)
		host = strings.ToLower(strings.TrimPrefix(host, "www."))
		if len(host) > 253 || !regexp.MustCompile(`^[a-z0-9.-]+$`).MatchString(host) {
			return nil, fmt.Errorf("expectedHost must be a host name such as example.com")
		}
		params := browserDispatchParams(args, "ref", "tabId")
		params["expectedHost"] = host
		params["files"] = files
		return browserDispatch(ctx, m, "upload", params, args, 60*time.Second)
	}
	if name == "browser_screenshot" {
		result, err := browserDispatch(ctx, m, "screenshot", browserDispatchParams(args, "tabId"), args, 0)
		if err != nil {
			return nil, err
		}
		record, _ := result.(map[string]any)
		if record == nil {
			return toolTextResult(result), nil
		}
		data := ""
		for _, key := range []string{"data", "base64", "png", "image"} {
			if value, ok := record[key].(string); ok && value != "" {
				data = value
				delete(record, key)
				break
			}
		}
		if data == "" {
			return toolTextResult(result), nil
		}
		mimeType, _ := record["mimeType"].(string)
		if mimeType == "" {
			mimeType = "image/png"
		}
		delete(record, "mimeType")
		record["mime_type"] = mimeType
		meta, _ := json.MarshalIndent(record, "", "  ")
		return map[string]any{"content": []any{map[string]any{"type": "text", "text": string(meta)}, map[string]any{"type": "image", "data": data, "mimeType": mimeType}}}, nil
	}
	method := map[string]string{
		"browser_tab_new": "tabs.new", "browser_tab_close": "tabs.close", "browser_done": "done", "browser_tab_select": "tabs.select", "browser_navigate": "navigate", "browser_snapshot": "snapshot", "browser_inspect_dom": "inspect", "browser_click": "click", "browser_handle_dialog": "dialog", "browser_downloads": "downloads", "browser_hover": "hover", "browser_drag": "drag", "browser_type": "type", "browser_press_key": "press_key", "browser_back": "back", "browser_forward": "forward", "browser_reload": "reload", "browser_scroll": "scroll", "browser_select_option": "select_option", "browser_wait_for": "wait_for", "browser_get_text": "get_text", "browser_wait": "wait"}[name]
	params := map[string]any{}
	timeout := time.Duration(0)
	switch name {
	case "browser_tab_new":
		params = browserDispatchParams(args, "url")
	case "browser_tab_close", "browser_tab_select":
		params = browserDispatchParams(args, "tabId")
	case "browser_done":
		params = browserDispatchParams(args, "groupId", "closeTabs")
	case "browser_navigate":
		params = browserDispatchParams(args, "url", "tabId")
	case "browser_snapshot", "browser_screenshot", "browser_back", "browser_forward", "browser_reload":
		params = browserDispatchParams(args, "tabId")
	case "browser_inspect_dom":
		params = browserDispatchParams(args, "selector", "index", "maxResults", "ancestorDepth", "tabId")
	case "browser_click":
		params = browserDispatchParams(args, "ref", "button", "clickCount", "modifiers", "tabId")
	case "browser_handle_dialog":
		if args["promptText"] != nil && args["action"] != "accept" {
			return nil, fmt.Errorf("promptText only applies with action accept.")
		}
		params = browserDispatchParams(args, "action", "promptText", "tabId")
	case "browser_downloads":
		action := "list"
		if v, ok := args["action"].(string); ok && v != "" {
			action = v
		}
		wait := 15000
		if v, ok := args["timeoutMs"].(float64); ok {
			wait = int(v)
		}
		params = map[string]any{"action": action, "timeoutMs": wait}
		timeout = time.Duration(wait+10000) * time.Millisecond
	case "browser_hover":
		params = browserDispatchParams(args, "ref", "tabId")
	case "browser_drag":
		if (args["offsetX"] == nil) != (args["offsetY"] == nil) {
			return nil, fmt.Errorf("Give offsetX and offsetY together, or neither.")
		}
		params = browserDispatchParams(args, "from", "to", "offsetX", "offsetY", "tabId")
	case "browser_type":
		params = browserDispatchParams(args, "ref", "text", "submit", "tabId")
		timeout = browserTypeCommandTimeout
	case "browser_press_key":
		params = browserDispatchParams(args, "key", "tabId")
	case "browser_scroll":
		ref := args["ref"]
		direction := args["direction"]
		to := args["to"]
		if ref == nil && direction == nil && to == nil {
			return nil, fmt.Errorf("Provide ref, direction, or to.")
		}
		if direction != nil && to != nil {
			return nil, fmt.Errorf("Use either direction or to, not both.")
		}
		params = browserDispatchParams(args, "ref", "direction", "amount", "to", "tabId")
	case "browser_select_option":
		values, err := browserArray(args, "values")
		if err != nil {
			return nil, err
		}
		if len(values) == 0 {
			return nil, fmt.Errorf("select at least one option")
		}
		params = browserDispatchParams(args, "ref", "values", "tabId")
	case "browser_wait_for":
		if args["text"] == nil && args["textGone"] == nil && args["selector"] == nil && args["newTab"] != true {
			return nil, fmt.Errorf("Provide text, textGone, selector, or newTab.")
		}
		wait := 10000
		if v, ok := args["timeoutMs"].(float64); ok {
			wait = int(v)
		}
		params = browserDispatchParams(args, "text", "textGone", "selector", "tabId")
		if args["newTab"] == true {
			params["newTab"] = true
		}
		params["timeoutMs"] = wait
		timeout = time.Duration(wait+10000) * time.Millisecond
	case "browser_get_text":
		params = browserDispatchParams(args, "ref", "maxChars", "tabId")
	case "browser_wait":
		ms, _ := browserInt(args, "ms", 0, 0, 60000)
		params = map[string]any{"ms": ms}
		timeout = time.Duration(ms+10000) * time.Millisecond
	default:
		return nil, fmt.Errorf("unsupported browser tool %s", name)
	}
	return browserDispatch(ctx, m, method, params, args, timeout)
}
