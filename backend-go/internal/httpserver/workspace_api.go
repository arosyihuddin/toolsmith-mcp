package httpserver

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/arosyihuddin/toolsmith-mcp/backend-go/internal/securefs"
)

type workspaceAPI struct {
	db   *sql.DB
	home string
}

func newWorkspaceAPI(db *sql.DB) *workspaceAPI {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		home, _ = os.Getwd()
	}
	return &workspaceAPI{db: db, home: home}
}
func (h *workspaceAPI) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if !validBearerToken(r, configuredAPIToken()) {
		writeDashboardError(w, 401, "unauthorized")
		return
	}
	p := strings.TrimSuffix(r.URL.Path, "/")
	if p == "" {
		p = "/"
	}
	if p == "/api/profile" {
		h.profile(w, r)
		return
	}
	if p == "/api/workspace" || strings.HasPrefix(p, "/api/workspace/") {
		h.workspace(w, r, p)
		return
	}
	protocolNotFound(w, r)
}
func (h *workspaceAPI) path(raw string) (string, string, error) {
	if strings.TrimSpace(raw) == "" {
		raw = "."
	}
	base := h.home
	target := raw
	absoluteInput := filepath.IsAbs(raw)
	if absoluteInput {
		base = string(filepath.Separator)
	} else {
		target = filepath.Join(base, raw)
	}
	abs, err := filepath.Abs(target)
	if err != nil {
		return "", "", err
	}
	rel, err := filepath.Rel(base, abs)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", "", fmt.Errorf("Workspace path is outside the user home directory")
	}
	checkRel := rel
	if checkRel != "." {
		current := base
		for _, part := range strings.Split(checkRel, string(filepath.Separator)) {
			if part == "" || part == "." {
				continue
			}
			current = filepath.Join(current, part)
			info, statErr := os.Lstat(current)
			if errors.Is(statErr, os.ErrNotExist) {
				break
			}
			if statErr != nil {
				return "", "", statErr
			}
			if info.Mode()&os.ModeSymlink != 0 {
				return "", "", fmt.Errorf("symbolic links are not allowed in workspace paths")
			}
		}
	}
	if absoluteInput {
		rel = abs
	}
	return abs, rel, nil
}
func (h *workspaceAPI) profile(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		var id, name, color, updated string
		err := h.db.QueryRow(`SELECT id,display_name,avatar_color,updated_at FROM profile WHERE id='default'`).Scan(&id, &name, &color, &updated)
		if errors.Is(err, sql.ErrNoRows) {
			name = "User"
			color = "accent"
			updated = time.Now().UTC().Format(time.RFC3339Nano)
			_, err = h.db.Exec(`INSERT INTO profile(id,display_name,avatar_color,updated_at) VALUES('default',?,?,?)`, name, color, updated)
		}
		if err != nil {
			writeDashboardError(w, 500, "profile unavailable")
			return
		}
		writeJSON(w, 200, map[string]any{"id": idOrDefault(id), "displayName": name, "avatarColor": nullableAny(color), "updatedAt": updated})
	case http.MethodPut:
		var in struct {
			DisplayName *string `json:"displayName"`
			AvatarColor *string `json:"avatarColor"`
		}
		if decodeJSON(r, &in) != nil {
			writeDashboardError(w, 400, "Invalid JSON body")
			return
		}
		if in.DisplayName == nil && in.AvatarColor == nil {
			writeDashboardError(w, 400, "No profile fields provided")
			return
		}
		name := "User"
		color := "accent"
		_ = h.db.QueryRow(`SELECT display_name,coalesce(avatar_color,'') FROM profile WHERE id='default'`).Scan(&name, &color)
		if in.DisplayName != nil {
			name = strings.TrimSpace(*in.DisplayName)
			if name == "" || len(name) > 100 {
				writeDashboardError(w, 400, "displayName must be 1–100 characters")
				return
			}
		}
		if in.AvatarColor != nil {
			color = *in.AvatarColor
			if color != "" && color != "accent" && color != "info" && color != "success" && color != "warning" && color != "danger" {
				writeDashboardError(w, 400, "Unknown avatarColor")
				return
			}
		}
		stamp := time.Now().UTC().Format(time.RFC3339Nano)
		_, err := h.db.Exec(`INSERT INTO profile(id,display_name,avatar_color,updated_at) VALUES('default',?,?,?) ON CONFLICT(id) DO UPDATE SET display_name=excluded.display_name,avatar_color=excluded.avatar_color,updated_at=excluded.updated_at`, name, nullIfBlank(color), stamp)
		if err != nil {
			writeDashboardError(w, 500, "profile update failed")
			return
		}
		writeJSON(w, 200, map[string]any{"id": "default", "displayName": name, "avatarColor": nullableAny(color), "updatedAt": stamp})
	default:
		methodNotAllowed(w, "GET, PUT")
	}
}
func idOrDefault(v string) string {
	if v == "" {
		return "default"
	}
	return v
}
func nullableAny(v string) any {
	if v == "" {
		return nil
	}
	return v
}
func nullIfBlank(v string) any {
	if v == "" {
		return nil
	}
	return v
}
func decodeJSON(r *http.Request, v any) error {
	defer r.Body.Close()
	d := json.NewDecoder(io.LimitReader(r.Body, 2<<20))
	d.DisallowUnknownFields()
	return d.Decode(v)
}
func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
func (h *workspaceAPI) workspace(w http.ResponseWriter, r *http.Request, p string) {
	q := r.URL.Query()
	raw := q.Get("path")
	target, rel, err := h.path(raw)
	if err != nil {
		writeDashboardError(w, 400, err.Error())
		return
	}
	switch p {
	case "/api/workspace":
		if r.Method == http.MethodGet {
			h.list(w, target, rel)
			return
		}
		if r.Method == http.MethodDelete {
			h.remove(w, target, rel)
			return
		}
		methodNotAllowed(w, "GET, DELETE")
	case "/api/workspace/file":
		if r.Method == http.MethodGet {
			if raw == "" {
				writeDashboardError(w, 400, "File path is required")
				return
			}
			info, statErr := os.Lstat(target)
			if statErr != nil || !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 {
				writeDashboardError(w, 400, "Workspace entry is not a file")
				return
			}
			if info.Size() > 512<<10 {
				writeDashboardError(w, 400, "File is too large to preview (limit 512 KiB)")
				return
			}
			data, e := securefs.ReadFile(target)
			if e != nil {
				writeDashboardError(w, 404, "File not found")
				return
			}
			info, _ = os.Stat(target)
			writeJSON(w, 200, map[string]any{"path": raw, "content": string(data), "size": info.Size(), "modified": info.ModTime().UTC().Format(time.RFC3339Nano)})
			return
		}
		if r.Method == http.MethodPut {
			info, e := os.Lstat(target)
			if e != nil || !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 {
				writeDashboardError(w, 400, "Workspace entry is not a regular file")
				return
			}
			if info.Size() > 512<<10 {
				writeDashboardError(w, 400, "File is too large to edit (limit 512 KiB)")
				return
			}
			if !strings.HasPrefix(r.Header.Get("Content-Type"), "text/") {
				writeDashboardError(w, 400, "Only text files can be edited")
				return
			}
			data, e := io.ReadAll(io.LimitReader(r.Body, (512<<10)+1))
			if e != nil || len(data) > 512<<10 {
				writeDashboardError(w, 400, "File content is too large (limit 512 KiB)")
				return
			}
			if e = securefs.WriteFileAtomic(target, data); e != nil {
				writeDashboardError(w, 400, e.Error())
				return
			}
			info, _ = os.Stat(target)
			writeJSON(w, 200, map[string]any{"path": raw, "size": info.Size(), "modified": info.ModTime().UTC().Format(time.RFC3339Nano), "saved": true})
			return
		}
		methodNotAllowed(w, "GET, PUT")
	case "/api/workspace/preview":
		if raw == "" {
			writeDashboardError(w, 400, "File path is required")
			return
		}
		if r.Method != http.MethodGet {
			methodNotAllowed(w, "GET")
			return
		}
		info, e := os.Lstat(target)
		if e != nil || !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 {
			writeDashboardError(w, 400, "Workspace entry is not a file")
			return
		}
		file, e := os.Open(target)
		if e != nil {
			writeDashboardError(w, 400, e.Error())
			return
		}
		defer file.Close()
		contentType := mime.TypeByExtension(filepath.Ext(target))
		if contentType == "" {
			contentType = "application/octet-stream"
		}
		w.Header().Set("Cache-Control", "private, max-age=60")
		w.Header().Set("Content-Type", contentType)
		w.Header().Set("Content-Length", fmt.Sprint(info.Size()))
		w.Header().Set("Content-Disposition", "inline")
		w.WriteHeader(200)
		_, _ = io.Copy(w, io.LimitReader(file, 100<<20))
		return
	case "/api/workspace/stat":
		if raw == "" {
			writeDashboardError(w, 400, "A path is required")
			return
		}
		if r.Method != http.MethodGet {
			methodNotAllowed(w, "GET")
			return
		}
		info, e := os.Lstat(target)
		if e != nil || info.Mode()&os.ModeSymlink != 0 {
			writeDashboardError(w, 404, "Item not found")
			return
		}
		typ := "file"
		var size any = info.Size()
		if info.IsDir() {
			typ = "directory"
			size = nil
		}
		created := info.ModTime().UTC()
		name := filepath.Base(target)
		if rel == "." {
			name = "Home"
		}
		result := map[string]any{"path": rel, "name": name, "type": typ, "size": size, "created": created.Format(time.RFC3339Nano), "modified": info.ModTime().UTC().Format(time.RFC3339Nano), "mode": fmt.Sprintf("%03o", info.Mode().Perm())}
		if info.IsDir() {
			children, _ := os.ReadDir(target)
			result["children"] = len(children)
		}
		writeJSON(w, 200, result)
		return
	case "/api/workspace/download":
		if raw == "" {
			writeDashboardError(w, 400, "A path is required")
			return
		}
		if r.Method != http.MethodGet {
			methodNotAllowed(w, "GET")
			return
		}
		info, e := os.Lstat(target)
		if e != nil || !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 {
			writeDashboardError(w, 404, "File not found")
			return
		}
		data, e := securefs.ReadFile(target)
		if e != nil {
			writeDashboardError(w, 400, e.Error())
			return
		}
		name := strings.NewReplacer("\"", "_", "\r", "_", "\n", "_").Replace(filepath.Base(target))
		w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=%q", name))
		w.Header().Set("Content-Length", fmt.Sprint(len(data)))
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(200)
		_, _ = w.Write(data)
		return
	case "/api/workspace/create":
		if r.Method != http.MethodPost {
			methodNotAllowed(w, "POST")
			return
		}
		var in struct {
			Path string `json:"path"`
			Type string `json:"type"`
		}
		if decodeJSON(r, &in) != nil {
			writeDashboardError(w, 400, "Invalid JSON body")
			return
		}
		t, rr, e := h.path(in.Path)
		if e != nil || rr == "." || t == string(filepath.Separator) {
			writeDashboardError(w, 400, "A child path is required")
			return
		}
		if in.Type != "file" && in.Type != "directory" {
			writeDashboardError(w, 400, "type must be 'file' or 'directory'")
			return
		}
		if err := validateWorkspaceName(filepath.Base(t)); err != nil {
			writeDashboardError(w, 400, err.Error())
			return
		}
		parentInfo, parentErr := os.Stat(filepath.Dir(t))
		if parentErr != nil || !parentInfo.IsDir() {
			writeDashboardError(w, 400, "Parent directory does not exist")
			return
		}
		if in.Type == "directory" {
			e = os.Mkdir(t, 0755)
		} else {
			f, x := os.OpenFile(t, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0644)
			e = x
			if f != nil {
				_ = f.Close()
			}
		}
		if e != nil {
			writeDashboardError(w, 409, e.Error())
			return
		}
		writeJSON(w, 201, map[string]any{"path": rr, "type": in.Type})
		return
	case "/api/workspace/rename", "/api/workspace/duplicate", "/api/workspace/move":
		if r.Method != http.MethodPost {
			methodNotAllowed(w, "POST")
			return
		}
		var in struct {
			Path    string `json:"path"`
			NewName string `json:"newName"`
			DestDir string `json:"destDir"`
		}
		if decodeJSON(r, &in) != nil {
			writeDashboardError(w, 400, "Invalid JSON body")
			return
		}
		src, srel, e := h.path(in.Path)
		if e != nil || srel == "." || srel == "/" {
			writeDashboardError(w, 400, "Invalid workspace item")
			return
		}
		info, e := os.Lstat(src)
		if e != nil || info.Mode()&os.ModeSymlink != 0 {
			writeDashboardError(w, 404, "Item not found")
			return
		}
		dest := src
		name := filepath.Base(src)
		if p == "/api/workspace/rename" {
			name = in.NewName
			if name == "" || len(name) > 255 || name == "." || name == ".." || strings.ContainsAny(name, "/\\\x00") {
				writeDashboardError(w, 400, "Invalid name")
				return
			}
			dest = filepath.Join(filepath.Dir(src), name)
		} else if p == "/api/workspace/duplicate" {
			ext := filepath.Ext(name)
			stem := strings.TrimSuffix(name, ext)
			for i := 1; i < 1000; i++ {
				candidate := fmt.Sprintf("%s copy%s%s", stem, func() string {
					if i == 1 {
						return ""
					}
					return fmt.Sprintf(" %d", i)
				}(), ext)
				dest = filepath.Join(filepath.Dir(src), candidate)
				if _, x := os.Lstat(dest); errors.Is(x, os.ErrNotExist) {
					name = candidate
					break
				}
			}
		} else {
			dir, _, x := h.path(in.DestDir)
			if x != nil {
				writeDashboardError(w, 400, x.Error())
				return
			}
			dest = filepath.Join(dir, name)
		}
		if dest == src && p == "/api/workspace/rename" {
			writeJSON(w, 200, map[string]any{"path": srel, "name": name})
			return
		}
		if p == "/api/workspace/move" && (dest == src || strings.HasPrefix(dest, src+string(filepath.Separator))) {
			writeDashboardError(w, 400, "Cannot move a directory into itself")
			return
		}
		if _, x := os.Lstat(dest); x == nil {
			writeDashboardError(w, 409, "Destination already exists")
			return
		}
		if p == "/api/workspace/duplicate" {
			if info.IsDir() {
				e = copyTreeNoLinks(src, dest)
			} else {
				var data []byte
				data, e = securefs.ReadFile(src)
				if e == nil {
					e = os.WriteFile(dest, data, info.Mode().Perm())
				}
			}
		} else {
			e = os.Rename(src, dest)
		}
		if e != nil {
			writeDashboardError(w, 400, e.Error())
			return
		}
		next := dest
		if !filepath.IsAbs(in.Path) {
			next, _ = filepath.Rel(h.home, dest)
		}
		out := map[string]any{"path": next}
		if p != "/api/workspace/move" {
			out["name"] = name
		}
		if p == "/api/workspace/rename" || p == "/api/workspace/move" {
			h.rewritePaths(srel, next)
		}
		status := 200
		if p == "/api/workspace/duplicate" {
			status = 201
		}
		writeJSON(w, status, out)
		return
	case "/api/workspace/state":
		if r.Method != http.MethodGet {
			methodNotAllowed(w, "GET")
			return
		}
		h.state(w)
		return
	case "/api/workspace/pins", "/api/workspace/favorites", "/api/workspace/recents":
		h.stateMutation(w, r, p)
		return
	case "/api/workspace/pins/order", "/api/workspace/prefs", "/api/workspace/editor-session":
		h.stateMutation(w, r, p)
		return
	case "/api/workspace/git-status", "/api/workspace/git-diff":
		if r.Method != http.MethodGet {
			methodNotAllowed(w, "GET")
			return
		}
		h.git(w, r, p, target, rel)
		return
	default:
		writeDashboardError(w, 404, "Not found")
		return
	}
}
func copyTreeNoLinks(src, dst string) error {
	return filepath.WalkDir(src, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, e := filepath.Rel(src, path)
		if e != nil {
			return e
		}
		if d.Type()&os.ModeSymlink != 0 {
			return fmt.Errorf("symbolic links cannot be duplicated")
		}
		out := dst
		if rel != "." {
			out = filepath.Join(dst, rel)
		}
		if d.IsDir() {
			return os.Mkdir(out, 0755)
		}
		data, e := securefs.ReadFile(path)
		if e != nil {
			return e
		}
		return os.WriteFile(out, data, 0600)
	})
}
func (h *workspaceAPI) list(w http.ResponseWriter, target, rel string) {
	entries, err := os.ReadDir(target)
	if err != nil {
		writeDashboardError(w, 400, err.Error())
		return
	}
	ignored := map[string]bool{}
	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	if len(names) > 0 {
		cmd := exec.Command("git", "-C", target, "check-ignore", "--no-index", "--stdin")
		cmd.Stdin = strings.NewReader(strings.Join(names, "\n") + "\n")
		if output, e := cmd.Output(); e == nil {
			for _, name := range strings.Split(strings.TrimSpace(string(output)), "\n") {
				if name != "" {
					ignored[name] = true
				}
			}
		}
	}
	items := []map[string]any{}
	for _, e := range entries {
		info, x := os.Lstat(filepath.Join(target, e.Name()))
		if x != nil || info.Mode()&os.ModeSymlink != 0 {
			continue
		}
		typ := "file"
		var size any = info.Size()
		if info.IsDir() {
			typ = "directory"
			size = nil
		}
		items = append(items, map[string]any{"name": e.Name(), "type": typ, "size": size, "modified": info.ModTime().UTC().Format(time.RFC3339Nano), "ignored": ignored[e.Name()]})
	}
	sort.Slice(items, func(i, j int) bool {
		a, b := items[i], items[j]
		if a["type"] != b["type"] {
			return a["type"] == "directory"
		}
		return a["name"].(string) < b["name"].(string)
	})
	writeJSON(w, 200, map[string]any{"path": rel, "items": items})
}
func (h *workspaceAPI) remove(w http.ResponseWriter, target, rel string) {
	if rErr := func() error {
		if rel == "." || target == "/" {
			return fmt.Errorf("A workspace root cannot be deleted")
		}
		info, e := os.Lstat(target)
		if e != nil {
			return e
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("symbolic links cannot be deleted through workspace API")
		}
		return os.RemoveAll(target)
	}(); rErr != nil {
		writeDashboardError(w, 400, rErr.Error())
		return
	}
	h.purgePaths(rel)
	writeJSON(w, 200, map[string]any{"deleted": true})
}
func (h *workspaceAPI) git(w http.ResponseWriter, r *http.Request, p, target, rel string) {
	cwd := target
	info, e := os.Stat(target)
	if e != nil {
		writeDashboardError(w, 404, "Workspace path not found")
		return
	}
	if !info.IsDir() {
		cwd = filepath.Dir(target)
	}
	cmd := exec.CommandContext(r.Context(), "git", "-C", cwd, "rev-parse", "--show-toplevel")
	repo, e := cmd.Output()
	if e != nil {
		writeDashboardError(w, 400, "Workspace path is not in a Git repository")
		return
	}
	root := strings.TrimSpace(string(repo))
	if p == "/api/workspace/git-status" {
		out, e := exec.CommandContext(r.Context(), "git", "-C", root, "status", "--porcelain=v1", "--untracked-files=all").Output()
		if e != nil {
			writeDashboardError(w, 400, "Git status failed")
			return
		}
		files := []map[string]any{}
		for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
			if len(line) < 4 {
				continue
			}
			code, path := line[:2], line[3:]
			kind := "modified"
			if strings.Contains(code, "?") {
				kind = "untracked"
			} else if strings.Contains(code, "A") {
				kind = "added"
			} else if strings.Contains(code, "D") {
				kind = "deleted"
			}
			full := filepath.Join(root, path)
			display := full
			if !filepath.IsAbs(rel) {
				display, _ = filepath.Rel(h.home, full)
			}
			files = append(files, map[string]any{"path": display, "name": filepath.Base(path), "status": code, "kind": kind})
		}
		repoDisplay := root
		if !filepath.IsAbs(rel) {
			repoDisplay, _ = filepath.Rel(h.home, root)
		}
		writeJSON(w, 200, map[string]any{"repo": repoDisplay, "files": files})
		return
	}
	relFile, e := filepath.Rel(root, target)
	if e != nil || relFile == "." || strings.HasPrefix(relFile, "..") {
		writeDashboardError(w, 400, "File is outside the Git repository")
		return
	}
	before, _ := exec.CommandContext(r.Context(), "git", "-C", root, "show", "HEAD:"+relFile).Output()
	after, _ := securefs.ReadFile(target)
	writeJSON(w, 200, map[string]any{"path": rel, "before": string(before), "after": string(after)})
}
func (h *workspaceAPI) state(w http.ResponseWriter) {
	pins := []map[string]any{}
	rows, e := h.db.Query(`SELECT path,name,sort_order FROM workspace_pins ORDER BY sort_order,created_at`)
	if e != nil {
		writeDashboardError(w, 500, "workspace state unavailable")
		return
	}
	for rows.Next() {
		var p, n string
		var o int
		_ = rows.Scan(&p, &n, &o)
		pins = append(pins, map[string]any{"path": p, "name": n, "sortOrder": o})
	}
	rows.Close()
	favorites := []map[string]any{}
	rows, e = h.db.Query(`SELECT path,name,type FROM workspace_favorites ORDER BY created_at`)
	if e != nil {
		writeDashboardError(w, 500, "workspace state unavailable")
		return
	}
	for rows.Next() {
		var p, n, t string
		_ = rows.Scan(&p, &n, &t)
		favorites = append(favorites, map[string]any{"path": p, "name": n, "type": t})
	}
	rows.Close()
	recents := []map[string]any{}
	rows, e = h.db.Query(`SELECT path,name,opened_at FROM workspace_recents ORDER BY opened_at DESC LIMIT 20`)
	if e != nil {
		writeDashboardError(w, 500, "workspace state unavailable")
		return
	}
	for rows.Next() {
		var p, n, a string
		_ = rows.Scan(&p, &n, &a)
		recents = append(recents, map[string]any{"path": p, "name": n, "openedAt": a})
	}
	rows.Close()
	prefs := map[string]string{}
	rows, e = h.db.Query(`SELECT key,value FROM workspace_prefs WHERE key IN ('view','showHidden','sortBy','sortDir')`)
	if e == nil {
		for rows.Next() {
			var k, v string
			_ = rows.Scan(&k, &v)
			prefs[k] = v
		}
		rows.Close()
	}
	writeJSON(w, 200, map[string]any{"pins": pins, "favorites": favorites, "recents": recents, "prefs": prefs})
}
func (h *workspaceAPI) stateMutation(w http.ResponseWriter, r *http.Request, p string) {
	in := map[string]any{}
	if r.Method == http.MethodPost || r.Method == http.MethodPut {
		if decodeJSON(r, &in) != nil {
			writeDashboardError(w, 400, "Invalid JSON body")
			return
		}
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	switch p {
	case "/api/workspace/pins":
		path, _ := in["path"].(string)
		name, _ := in["name"].(string)
		if r.Method == http.MethodPost {
			_, _ = h.db.Exec(`INSERT INTO workspace_pins(path,name,sort_order,created_at) VALUES(?,?,coalesce((SELECT max(sort_order)+1 FROM workspace_pins),0),?) ON CONFLICT(path) DO NOTHING`, path, name, now)
		} else if r.Method == http.MethodDelete {
			path = r.URL.Query().Get("path")
			_, _ = h.db.Exec(`DELETE FROM workspace_pins WHERE path=?`, path)
		} else {
			methodNotAllowed(w, "POST, DELETE")
			return
		}
	case "/api/workspace/pins/order":
		if r.Method != http.MethodPut {
			methodNotAllowed(w, "PUT")
			return
		}
		paths, _ := in["paths"].([]any)
		for i, v := range paths {
			if s, ok := v.(string); ok {
				_, _ = h.db.Exec(`UPDATE workspace_pins SET sort_order=? WHERE path=?`, i, s)
			}
		}
	case "/api/workspace/favorites":
		path, _ := in["path"].(string)
		name, _ := in["name"].(string)
		typ, _ := in["type"].(string)
		if r.Method == http.MethodPost {
			_, _ = h.db.Exec(`INSERT INTO workspace_favorites(path,name,type,created_at) VALUES(?,?,?,?) ON CONFLICT(path) DO NOTHING`, path, name, typ, now)
		} else if r.Method == http.MethodDelete {
			_, _ = h.db.Exec(`DELETE FROM workspace_favorites WHERE path=?`, r.URL.Query().Get("path"))
		} else {
			methodNotAllowed(w, "POST, DELETE")
			return
		}
	case "/api/workspace/recents":
		if r.Method == http.MethodDelete {
			_, _ = h.db.Exec(`DELETE FROM workspace_recents`)
		} else if r.Method == http.MethodPost {
			path, _ := in["path"].(string)
			name, _ := in["name"].(string)
			_, _ = h.db.Exec(`INSERT INTO workspace_recents(path,name,opened_at) VALUES(?,?,?) ON CONFLICT(path) DO UPDATE SET name=excluded.name,opened_at=excluded.opened_at`, path, name, now)
		} else {
			methodNotAllowed(w, "POST, DELETE")
			return
		}
	case "/api/workspace/prefs":
		if r.Method != http.MethodPut {
			methodNotAllowed(w, "PUT")
			return
		}
		key, _ := in["key"].(string)
		value, _ := in["value"].(string)
		if key != "view" && key != "showHidden" && key != "sortBy" && key != "sortDir" || len(value) > 64 {
			writeDashboardError(w, 400, "Invalid workspace preference")
			return
		}
		_, _ = h.db.Exec(`INSERT INTO workspace_prefs(key,value,updated_at) VALUES(?,?,?) ON CONFLICT(key) DO UPDATE SET value=excluded.value,updated_at=excluded.updated_at`, key, value, now)
	case "/api/workspace/editor-session":
		root, _ := in["root"].(string)
		if r.Method == http.MethodGet {
			root = r.URL.Query().Get("root")
		}
		if root == "" {
			writeDashboardError(w, 400, "root is required")
			return
		}
		if r.Method == http.MethodGet {
			var tabs, active sql.NullString
			err := h.db.QueryRow(`SELECT tabs,active_path FROM editor_sessions WHERE root=?`, r.URL.Query().Get("root")).Scan(&tabs, &active)
			if errors.Is(err, sql.ErrNoRows) {
				writeJSON(w, 200, map[string]any{"session": nil})
				return
			}
			var parsed []string
			_ = json.Unmarshal([]byte(tabs.String), &parsed)
			writeJSON(w, 200, map[string]any{"session": map[string]any{"root": r.URL.Query().Get("root"), "tabs": parsed, "activePath": nullableAny(active.String)}})
			return
		}
		if r.Method != http.MethodPut {
			methodNotAllowed(w, "GET, PUT")
			return
		}
		tabs, _ := json.Marshal(in["tabs"])
		active, _ := in["activePath"].(string)
		_, _ = h.db.Exec(`INSERT INTO editor_sessions(root,tabs,active_path,updated_at) VALUES(?,?,?,?) ON CONFLICT(root) DO UPDATE SET tabs=excluded.tabs,active_path=excluded.active_path,updated_at=excluded.updated_at`, root, string(tabs), nullIfBlank(active), now)
	}
	switch p {
	case "/api/workspace/pins", "/api/workspace/pins/order":
		items := []map[string]any{}
		rows, err := h.db.Query(`SELECT path,name,sort_order FROM workspace_pins ORDER BY sort_order,created_at`)
		if err != nil {
			writeDashboardError(w, 500, "workspace pins unavailable")
			return
		}
		defer rows.Close()
		for rows.Next() {
			var path, name string
			var order int
			_ = rows.Scan(&path, &name, &order)
			items = append(items, map[string]any{"path": path, "name": name, "sortOrder": order})
		}
		writeJSON(w, 200, map[string]any{"pins": items})
	case "/api/workspace/favorites":
		items := []map[string]any{}
		rows, err := h.db.Query(`SELECT path,name,type FROM workspace_favorites ORDER BY created_at`)
		if err != nil {
			writeDashboardError(w, 500, "workspace favorites unavailable")
			return
		}
		defer rows.Close()
		for rows.Next() {
			var path, name, typ string
			_ = rows.Scan(&path, &name, &typ)
			items = append(items, map[string]any{"path": path, "name": name, "type": typ})
		}
		writeJSON(w, 200, map[string]any{"favorites": items})
	case "/api/workspace/recents":
		items := []map[string]any{}
		rows, err := h.db.Query(`SELECT path,name,opened_at FROM workspace_recents ORDER BY opened_at DESC LIMIT 20`)
		if err != nil {
			writeDashboardError(w, 500, "workspace recents unavailable")
			return
		}
		defer rows.Close()
		for rows.Next() {
			var path, name, opened string
			_ = rows.Scan(&path, &name, &opened)
			items = append(items, map[string]any{"path": path, "name": name, "openedAt": opened})
		}
		writeJSON(w, 200, map[string]any{"recents": items})
	case "/api/workspace/prefs":
		prefs := map[string]string{}
		rows, err := h.db.Query(`SELECT key,value FROM workspace_prefs WHERE key IN ('view','showHidden','sortBy','sortDir')`)
		if err == nil {
			defer rows.Close()
			for rows.Next() {
				var k, v string
				_ = rows.Scan(&k, &v)
				prefs[k] = v
			}
		}
		writeJSON(w, 200, map[string]any{"prefs": prefs})
	case "/api/workspace/editor-session":
		root, _ := in["root"].(string)
		var tabs, active sql.NullString
		err := h.db.QueryRow(`SELECT tabs,active_path FROM editor_sessions WHERE root=?`, root).Scan(&tabs, &active)
		if errors.Is(err, sql.ErrNoRows) {
			writeJSON(w, 200, map[string]any{"session": nil})
			return
		}
		var parsed []string
		_ = json.Unmarshal([]byte(tabs.String), &parsed)
		writeJSON(w, 200, map[string]any{"session": map[string]any{"root": root, "tabs": parsed, "activePath": nullableAny(active.String)}})
	default:
		h.state(w)
	}
}
func validateWorkspaceName(name string) error {
	if name == "" {
		return fmt.Errorf("A name is required")
	}
	if name == "." || name == ".." {
		return fmt.Errorf("Invalid name")
	}
	if strings.ContainsAny(name, "/\\\x00") {
		return fmt.Errorf("Names cannot contain slashes")
	}
	if len(name) > 255 {
		return fmt.Errorf("Name is too long")
	}
	return nil
}
func (h *workspaceAPI) rewritePaths(from, to string) {
	tx, err := h.db.Begin()
	if err != nil {
		return
	}
	defer tx.Rollback()
	for _, table := range []string{"workspace_pins", "workspace_favorites", "workspace_recents"} {
		rows, e := tx.Query(`SELECT path FROM ` + table)
		if e != nil {
			continue
		}
		paths := []string{}
		for rows.Next() {
			var path string
			if rows.Scan(&path) == nil && (path == from || strings.HasPrefix(path, from+"/")) {
				paths = append(paths, path)
			}
		}
		rows.Close()
		for _, old := range paths {
			next := to + strings.TrimPrefix(old, from)
			var exists int
			_ = tx.QueryRow(`SELECT count(*) FROM `+table+` WHERE path=?`, next).Scan(&exists)
			if exists > 0 {
				_, _ = tx.Exec(`DELETE FROM `+table+` WHERE path=?`, old)
				continue
			}
			if old == from {
				_, _ = tx.Exec(`UPDATE `+table+` SET path=?,name=? WHERE path=?`, next, filepath.Base(next), old)
			} else {
				_, _ = tx.Exec(`UPDATE `+table+` SET path=? WHERE path=?`, next, old)
			}
		}
	}
	rows, e := tx.Query(`SELECT root,tabs,active_path FROM editor_sessions`)
	if e == nil {
		type session struct {
			root, tabs string
			active     sql.NullString
		}
		all := []session{}
		for rows.Next() {
			var item session
			if rows.Scan(&item.root, &item.tabs, &item.active) == nil && (item.root == from || strings.HasPrefix(item.root, from+"/")) {
				all = append(all, item)
			}
		}
		rows.Close()
		for _, item := range all {
			nextRoot := to + strings.TrimPrefix(item.root, from)
			var tabs []string
			_ = json.Unmarshal([]byte(item.tabs), &tabs)
			for i, tab := range tabs {
				if tab == from || strings.HasPrefix(tab, from+"/") {
					tabs[i] = to + strings.TrimPrefix(tab, from)
				}
			}
			var active any
			if item.active.Valid {
				active = item.active.String
				if item.active.String == from || strings.HasPrefix(item.active.String, from+"/") {
					active = to + strings.TrimPrefix(item.active.String, from)
				}
			}
			_, _ = tx.Exec(`DELETE FROM editor_sessions WHERE root=?`, item.root)
			raw, _ := json.Marshal(tabs)
			_, _ = tx.Exec(`INSERT INTO editor_sessions(root,tabs,active_path,updated_at) VALUES(?,?,?,?) ON CONFLICT(root) DO NOTHING`, nextRoot, string(raw), active, time.Now().UTC().Format(time.RFC3339Nano))
		}
	}
	_ = tx.Commit()
}

func (h *workspaceAPI) purgePaths(path string) {
	for _, table := range []string{"workspace_pins", "workspace_favorites", "workspace_recents"} {
		_, _ = h.db.Exec(`DELETE FROM `+table+` WHERE path=? OR path LIKE ?`, path, strings.ReplaceAll(path, "%", "\\%")+"/%")
	}
	_, _ = h.db.Exec(`DELETE FROM editor_sessions WHERE root=? OR root LIKE ?`, path, path+"/%")
}
