package httpserver

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"github.com/google/uuid"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/arosyihuddin/toolsmith-mcp/backend-go/internal/controlplane"
	"github.com/arosyihuddin/toolsmith-mcp/backend-go/internal/events"
	"github.com/arosyihuddin/toolsmith-mcp/backend-go/internal/managedprocess"
	coremcp "github.com/arosyihuddin/toolsmith-mcp/backend-go/internal/mcp"
	terminalclient "github.com/arosyihuddin/toolsmith-mcp/backend-go/internal/terminal"
)

type consoleExtraAPI struct {
	db                *sql.DB
	registry          *coremcp.Registry
	bus               *events.Bus
	token             string
	policy            *controlplane.Manager
	terminal          *terminalclient.Manager
	upstreamProcesses *coremcp.UpstreamLifecycle
}

func newConsoleExtraAPI(db *sql.DB, registry *coremcp.Registry, bus *events.Bus, token string, policies ...*controlplane.Manager) *consoleExtraAPI {
	h := &consoleExtraAPI{db: db, registry: registry, bus: bus, token: token}
	if len(policies) > 0 {
		h.policy = policies[0]
	}
	return h
}
func (h *consoleExtraAPI) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	p := strings.TrimSuffix(r.URL.Path, "/")
	if p == remoteViewPrefix || strings.HasPrefix(p, remoteViewPrefix+"/") {
		if remoteViewerGate(w, r) {
			return
		}
		h.remoteDesktop(w, r, p)
		return
	}
	if !validBearerToken(r, h.token) {
		writeDashboardError(w, 401, "unauthorized")
		return
	}
	switch {
	case p == "/api/skills" || strings.HasPrefix(p, "/api/skills/") || strings.HasPrefix(p, "/api/projects/") && strings.Contains(p, "/skills"):
		h.skills(w, r, p)
	case p == "/api/credentials" || strings.HasPrefix(p, "/api/credentials/"):
		h.credentials(w, r, p)
	case p == "/api/root-commands" || p == "/api/root-commands/password":
		h.rootCommands(w, r, p)
	case p == "/api/upstream" || strings.HasPrefix(p, "/api/upstream/"):
		h.upstream(w, r, p)
	case p == "/api/tunnels" || strings.HasPrefix(p, "/api/tunnels/"):
		h.tunnels(w, r, p)
	case p == "/api/processes" || strings.HasPrefix(p, "/api/processes/"):
		h.processes(w, r, p)
	case strings.HasPrefix(p, "/api/remote-desktop"):
		h.remoteDesktop(w, r, p)
	default:
		protocolNotFound(w, r)
	}
}
func (h *consoleExtraAPI) skills(w http.ResponseWriter, r *http.Request, p string) {
	root := filepath.Join(os.Getenv("TOOLSMITH_DATA_DIR"), "skills")
	if os.Getenv("TOOLSMITH_DATA_DIR") == "" {
		root = filepath.Join("data", "skills")
	}
	_ = os.MkdirAll(root, 0700)
	nameRE := regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,63}$`)
	projectRE := regexp.MustCompile(`^/api/projects/([0-9a-f-]{36})/skills(?:/([a-z0-9][a-z0-9._-]{0,63}))?$`)
	if m := projectRE.FindStringSubmatch(p); m != nil {
		if m[2] == "" && r.Method == http.MethodGet {
			rows, e := h.db.Query(`SELECT s.name,s.description,s.has_scripts,s.enabled_by_default,ps.enabled FROM skills s LEFT JOIN project_skills ps ON ps.skill_name=s.name AND ps.project_id=? ORDER BY s.name`, m[1])
			if e != nil {
				writeDashboardError(w, 500, "skills unavailable")
				return
			}
			defer rows.Close()
			out := []map[string]any{}
			for rows.Next() {
				var n, d string
				var scripts, def bool
				var enabled sql.NullInt64
				_ = rows.Scan(&n, &d, &scripts, &def, &enabled)
				effective := def
				var override any
				if enabled.Valid {
					effective = enabled.Int64 != 0
					override = effective
				}
				out = append(out, map[string]any{"name": n, "description": d, "hasScripts": scripts, "enabledByDefault": def, "enabled": effective, "override": override})
			}
			writeJSON(w, 200, map[string]any{"skills": out})
			return
		}
		if m[2] != "" && r.Method == http.MethodPut {
			var in struct {
				Enabled json.RawMessage `json:"enabled"`
			}
			if decodeJSON(r, &in) != nil {
				writeDashboardError(w, 400, "Invalid JSON body")
				return
			}
			var result any
			if len(in.Enabled) == 0 || string(in.Enabled) == "null" {
				_, e := h.db.Exec(`DELETE FROM project_skills WHERE project_id=? AND skill_name=?`, m[1], m[2])
				if e != nil {
					writeDashboardError(w, 400, e.Error())
					return
				}
				result = nil
			} else {
				var enabled bool
				if json.Unmarshal(in.Enabled, &enabled) != nil {
					writeDashboardError(w, 400, "enabled must be boolean or null")
					return
				}
				_, e := h.db.Exec(`INSERT INTO project_skills(project_id,skill_name,enabled,updated_at) VALUES(?,?,?,?) ON CONFLICT(project_id,skill_name) DO UPDATE SET enabled=excluded.enabled,updated_at=excluded.updated_at`, m[1], m[2], boolInt(enabled), time.Now().UTC().Format(time.RFC3339Nano))
				if e != nil {
					writeDashboardError(w, 400, e.Error())
					return
				}
				result = enabled
			}
			var desc string
			var scripts, def bool
			var override sql.NullInt64
			_ = h.db.QueryRow(`SELECT s.description,s.has_scripts,s.enabled_by_default,ps.enabled FROM skills s LEFT JOIN project_skills ps ON ps.project_id=? AND ps.skill_name=s.name WHERE s.name=?`, m[1], m[2]).Scan(&desc, &scripts, &def, &override)
			effective := def
			if override.Valid {
				effective = override.Int64 != 0
			}
			var overrideValue any
			if override.Valid {
				overrideValue = override.Int64 != 0
			}
			_ = result
			writeJSON(w, 200, map[string]any{"skill": map[string]any{"name": m[2], "description": desc, "hasScripts": scripts, "enabled": effective, "override": overrideValue, "enabledByDefault": def}})
			return
		}
		methodNotAllowed(w, "GET, PUT")
		return
	}
	if p == "/api/skills" && r.Method == http.MethodGet {
		rows, e := h.db.Query(`SELECT name,description,source,has_scripts,enabled_by_default,created_at,updated_at FROM skills ORDER BY name`)
		if e != nil {
			writeDashboardError(w, 500, "skills unavailable")
			return
		}
		defer rows.Close()
		items := []map[string]any{}
		for rows.Next() {
			var n, d, s, c, u string
			var scripts, enabled bool
			_ = rows.Scan(&n, &d, &s, &scripts, &enabled, &c, &u)
			items = append(items, map[string]any{"name": n, "description": d, "source": s, "hasScripts": scripts, "enabledByDefault": enabled, "createdAt": c, "updatedAt": u})
		}
		writeJSON(w, 200, map[string]any{"skills": items, "root": root})
		return
	}
	if p == "/api/skills" && r.Method == http.MethodPost {
		var in struct{ Name, Description, Body string }
		if decodeJSON(r, &in) != nil {
			writeDashboardError(w, 400, "Invalid JSON body")
			return
		}
		in.Name = strings.ToLower(strings.TrimSpace(in.Name))
		if !nameRE.MatchString(in.Name) || len(in.Description) > 1024 {
			writeDashboardError(w, 400, "Invalid skill name or description")
			return
		}
		dir := filepath.Join(root, in.Name)
		if _, e := os.Stat(dir); e == nil {
			writeDashboardError(w, 409, "Skill already exists")
			return
		}
		if e := os.Mkdir(dir, 0700); e != nil {
			writeDashboardError(w, 400, e.Error())
			return
		}
		content := fmt.Sprintf("---\nname: %s\ndescription: %q\n---\n\n%s\n", in.Name, in.Description, in.Body)
		if e := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte(content), 0600); e != nil {
			_ = os.RemoveAll(dir)
			writeDashboardError(w, 500, e.Error())
			return
		}
		now := time.Now().UTC().Format(time.RFC3339Nano)
		_, e := h.db.Exec(`INSERT INTO skills(name,description,source,has_scripts,enabled_by_default,created_at,updated_at) VALUES(?,?,'manual',0,1,?,?)`, in.Name, in.Description, now, now)
		if e != nil {
			_ = os.RemoveAll(dir)
			writeDashboardError(w, 500, e.Error())
			return
		}
		writeJSON(w, 201, map[string]any{"skill": map[string]any{"name": in.Name, "description": in.Description, "source": "manual", "hasScripts": false, "enabledByDefault": true, "createdAt": now, "updatedAt": now}})
		return
	}
	if p == "/api/skills/discover" && r.Method == http.MethodGet {
		h.discoverSkills(w, r)
		return
	}
	if p == "/api/skills/import" && r.Method == http.MethodPost {
		h.importSkills(w, r)
		return
	}
	if p == "/api/skills/upload" && r.Method == http.MethodPost {
		h.uploadSkill(w, r)
		return
	}
	m := regexp.MustCompile(`^/api/skills/([a-z0-9][a-z0-9._-]{0,63})(?:/(file))?$`).FindStringSubmatch(p)
	if m == nil {
		writeDashboardError(w, 404, "Skill not found")
		return
	}
	name := m[1]
	if !nameRE.MatchString(name) {
		writeDashboardError(w, 400, "Invalid skill name")
		return
	}
	dir := filepath.Join(root, name)
	md := filepath.Join(dir, "SKILL.md")
	switch {
	case m[2] == "file" && r.Method == http.MethodGet:
		rel := r.URL.Query().Get("path")
		if rel == "" || filepath.IsAbs(rel) || strings.HasPrefix(filepath.Clean(rel), "..") || strings.Contains(rel, "\\") {
			writeDashboardError(w, 400, "Invalid skill file path")
			return
		}
		filePath := filepath.Join(dir, filepath.Clean(rel))
		info, e := os.Lstat(filePath)
		if e != nil || !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 {
			writeDashboardError(w, 404, "Skill file not found")
			return
		}
		data, e := os.ReadFile(filePath)
		if e != nil {
			writeDashboardError(w, 404, "Skill file not found")
			return
		}
		if len(data) > 256<<10 {
			data = data[:256<<10]
			writeJSON(w, 200, map[string]any{"file": map[string]any{"path": rel, "size": info.Size(), "text": string(data), "truncated": true}})
			return
		}
		if json.Valid(data) || !bytes.Contains(data, []byte{0}) {
			writeJSON(w, 200, map[string]any{"file": map[string]any{"path": rel, "size": info.Size(), "text": string(data)}})
		} else {
			writeJSON(w, 200, map[string]any{"file": map[string]any{"path": rel, "size": info.Size(), "binary": true}})
		}
	case r.Method == http.MethodGet:
		var desc, source, created, updated string
		var scripts, enabled bool
		e := h.db.QueryRow(`SELECT description,source,has_scripts,enabled_by_default,created_at,updated_at FROM skills WHERE name=?`, name).Scan(&desc, &source, &scripts, &enabled, &created, &updated)
		if e != nil {
			writeDashboardError(w, 404, "Skill not found")
			return
		}
		data, _ := os.ReadFile(md)
		files := []map[string]any{}
		_ = filepath.WalkDir(dir, func(path string, entry os.DirEntry, e error) error {
			if e != nil {
				return nil
			}
			if entry.Type()&os.ModeSymlink != 0 {
				return nil
			}
			if entry.IsDir() {
				return nil
			}
			info, x := entry.Info()
			if x == nil {
				rel, _ := filepath.Rel(dir, path)
				files = append(files, map[string]any{"path": filepath.ToSlash(rel), "size": info.Size()})
			}
			return nil
		})
		writeJSON(w, 200, map[string]any{"skill": map[string]any{"name": name, "description": desc, "source": source, "hasScripts": scripts, "enabledByDefault": enabled, "createdAt": created, "updatedAt": updated, "path": dir, "content": string(data), "files": files}})
	case r.Method == http.MethodPatch:
		var in struct {
			Content *string `json:"content"`
			Enabled *bool   `json:"enabledByDefault"`
		}
		if decodeJSON(r, &in) != nil {
			writeDashboardError(w, 400, "Invalid JSON body")
			return
		}
		if in.Content != nil {
			if len(*in.Content) > 256<<10 || !strings.HasPrefix(*in.Content, "---\n") {
				writeDashboardError(w, 400, "Invalid or oversized SKILL.md")
				return
			}
			metaName, metaDescription, parseErr := parseSkillFrontmatter([]byte(*in.Content))
			if parseErr != nil || metaName != name {
				writeDashboardError(w, 400, "SKILL.md frontmatter name must match the skill")
				return
			}
			if e := os.WriteFile(md, []byte(*in.Content), 0600); e != nil {
				writeDashboardError(w, 400, e.Error())
				return
			}
			_, _ = h.db.Exec(`UPDATE skills SET description=? WHERE name=?`, metaDescription, name)
		}
		if in.Enabled != nil {
			_, _ = h.db.Exec(`UPDATE skills SET enabled_by_default=? WHERE name=?`, boolInt(*in.Enabled), name)
		}
		_, _ = h.db.Exec(`UPDATE skills SET updated_at=? WHERE name=?`, time.Now().UTC().Format(time.RFC3339Nano), name)
		data, _ := os.ReadFile(md)
		writeJSON(w, 200, map[string]any{"skill": map[string]any{"name": name, "content": string(data), "enabledByDefault": in.Enabled}})
	case r.Method == http.MethodDelete:
		if _, e := h.db.Exec(`DELETE FROM project_skills WHERE skill_name=?`, name); e != nil {
			writeDashboardError(w, 500, e.Error())
			return
		}
		res, e := h.db.Exec(`DELETE FROM skills WHERE name=?`, name)
		if e != nil {
			writeDashboardError(w, 500, e.Error())
			return
		}
		n, _ := res.RowsAffected()
		if n == 0 {
			writeDashboardError(w, 404, "Skill not found")
			return
		}
		_ = os.RemoveAll(dir)
		w.WriteHeader(204)
	default:
		methodNotAllowed(w, "GET, PATCH, DELETE")
	}
}
func parseSkillFrontmatter(data []byte) (string, string, error) {
	text := strings.ReplaceAll(string(data), "\r\n", "\n")
	if !strings.HasPrefix(text, "---\n") {
		return "", "", fmt.Errorf("SKILL.md harus diawali frontmatter")
	}
	end := strings.Index(text[4:], "\n---")
	if end < 0 {
		return "", "", fmt.Errorf("SKILL.md frontmatter is not closed")
	}
	lines := strings.Split(text[4:4+end], "\n")
	name, description := "", ""
	for i := 0; i < len(lines); i++ {
		key, value, ok := strings.Cut(lines[i], ":")
		if !ok {
			continue
		}
		key = strings.TrimSpace(key)
		value = strings.TrimSpace(value)
		if value == ">" || value == "|" || value == ">-" || value == "|-" {
			block := []string{}
			for i+1 < len(lines) && strings.HasPrefix(lines[i+1], " ") {
				i++
				block = append(block, strings.TrimSpace(lines[i]))
			}
			if value[0] == '>' {
				value = strings.Join(block, " ")
			} else {
				value = strings.Join(block, "\n")
			}
		}
		value = strings.Trim(value, "\"'")
		switch strings.ToLower(key) {
		case "name":
			name = value
		case "description":
			description = value
		}
	}
	name = strings.ToLower(strings.TrimSpace(name))
	name = regexp.MustCompile(`[^a-z0-9._-]+`).ReplaceAllString(name, "-")
	name = strings.Trim(name, "-")
	if len(name) > 64 {
		name = name[:64]
	}
	if !regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,63}$`).MatchString(name) {
		return "", "", fmt.Errorf("Frontmatter SKILL.md belum punya name valid")
	}
	if len(description) > 1024 {
		description = description[:1024]
	}
	return name, description, nil
}
func (h *consoleExtraAPI) discoverSkills(w http.ResponseWriter, r *http.Request) {
	home, _ := os.UserHomeDir()
	roots := [][2]string{{filepath.Join(home, ".claude", "skills"), "Claude"}, {filepath.Join(home, ".codex", "skills"), "Codex"}, {filepath.Join(home, ".agents", "skills"), "Agents"}, {filepath.Join(home, ".config", "opencode", "skills"), "OpenCode"}, {filepath.Join(home, ".cursor", "skills"), "Cursor"}}
	rows, err := h.db.Query(`SELECT root,name FROM projects`)
	if err == nil {
		for rows.Next() {
			var root, name string
			_ = rows.Scan(&root, &name)
			roots = append(roots, [2]string{filepath.Join(root, ".claude", "skills"), "Proyek " + name}, [2]string{filepath.Join(root, ".agents", "skills"), "Proyek " + name})
		}
		rows.Close()
	}
	extraCount := 0
	for _, extra := range r.URL.Query()["root"] {
		if extraCount >= 5 || len(roots) >= 30 {
			break
		}
		if extra != "" {
			extraCount++
			abs, e := filepath.Abs(extra)
			if e == nil {
				roots = append(roots, [2]string{abs, "Folder"})
			}
		}
	}
	installed := map[string]bool{}
	rows, err = h.db.Query(`SELECT name FROM skills`)
	if err == nil {
		for rows.Next() {
			var name string
			_ = rows.Scan(&name)
			installed[name] = true
		}
		rows.Close()
	}
	seen := map[string]bool{}
	items := []map[string]any{}
	var walk func(string, string, int)
	walk = func(dir, origin string, depth int) {
		if depth > 4 || len(items) >= 500 || seen[dir] {
			return
		}
		entries, e := os.ReadDir(dir)
		if e != nil {
			return
		}
		hasMD := false
		for _, entry := range entries {
			if entry.Name() == "SKILL.md" && entry.Type().IsRegular() {
				hasMD = true
				break
			}
		}
		if hasMD {
			seen[dir] = true
			data, e := os.ReadFile(filepath.Join(dir, "SKILL.md"))
			if e != nil {
				return
			}
			name, desc, e := parseSkillFrontmatter(data)
			if e != nil {
				items = append(items, map[string]any{"path": dir, "name": filepath.Base(dir), "description": "", "origin": origin, "imported": false, "error": e.Error()})
				return
			}
			items = append(items, map[string]any{"path": dir, "name": name, "description": desc, "origin": origin, "imported": installed[name]})
			return
		}
		for _, entry := range entries {
			if entry.IsDir() && !strings.HasPrefix(entry.Name(), ".") && entry.Name() != "node_modules" {
				walk(filepath.Join(dir, entry.Name()), origin, depth+1)
			}
		}
	}
	for _, root := range roots {
		walk(root[0], root[1], 0)
	}
	writeJSON(w, 200, map[string]any{"skills": items})
}
func (h *consoleExtraAPI) installSkillFolder(folder, root string, overwrite bool) (map[string]any, error) {
	abs, err := filepath.Abs(folder)
	if err != nil {
		return nil, err
	}
	info, err := os.Lstat(abs)
	if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return nil, fmt.Errorf("skill folder not found or unsafe")
	}
	md, err := os.ReadFile(filepath.Join(abs, "SKILL.md"))
	if err != nil {
		return nil, fmt.Errorf("SKILL.md not found")
	}
	name, desc, err := parseSkillFrontmatter(md)
	if err != nil {
		return nil, err
	}
	target := filepath.Join(root, name)
	if _, err = os.Lstat(target); err == nil && !overwrite {
		return nil, fmt.Errorf("skill %q already exists", name)
	}
	staging, err := os.MkdirTemp(root, ".staging-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(staging)
	count, total := 0, int64(0)
	err = filepath.WalkDir(abs, func(path string, d os.DirEntry, e error) error {
		if e != nil {
			return e
		}
		if d.Type()&os.ModeSymlink != 0 {
			return nil
		}
		if d.IsDir() {
			if d.Name() == ".git" || d.Name() == "node_modules" || d.Name() == "__pycache__" {
				return filepath.SkipDir
			}
			return nil
		}
		if !d.Type().IsRegular() {
			return nil
		}
		count++
		if count > 500 {
			return fmt.Errorf("skill too many files (max 500)")
		}
		rel, _ := filepath.Rel(abs, path)
		data, e := os.ReadFile(path)
		if e != nil {
			return e
		}
		total += int64(len(data))
		if total > 20<<20 {
			return fmt.Errorf("skill too large (max 20 MB)")
		}
		out := filepath.Join(staging, rel)
		if e = os.MkdirAll(filepath.Dir(out), 0700); e != nil {
			return e
		}
		return os.WriteFile(out, data, 0600)
	})
	if err != nil {
		return nil, err
	}
	backup := ""
	if _, err = os.Lstat(target); err == nil {
		if !overwrite {
			return nil, fmt.Errorf("skill %q already exists", name)
		}
		backup = target + ".backup-" + uuid.NewString()
		if err = os.Rename(target, backup); err != nil {
			return nil, err
		}
	}
	if err = os.Rename(staging, target); err != nil {
		if backup != "" {
			_ = os.Rename(backup, target)
		}
		return nil, err
	}
	if backup != "" {
		_ = os.RemoveAll(backup)
	}
	hasScripts := false
	_ = filepath.WalkDir(target, func(path string, entry os.DirEntry, e error) error {
		if e == nil && !entry.IsDir() && regexp.MustCompile(`(?i)\.(sh|bash|zsh|py|js|mjs|cjs|ts|rb|pl|ps1|bat|cmd|php|lua)$`).MatchString(entry.Name()) {
			hasScripts = true
		}
		return nil
	})
	now := time.Now().UTC().Format(time.RFC3339Nano)
	_, err = h.db.Exec(`INSERT INTO skills(name,description,source,has_scripts,enabled_by_default,created_at,updated_at) VALUES(?,?,?,?,1,?,?) ON CONFLICT(name) DO UPDATE SET description=excluded.description,source=excluded.source,has_scripts=excluded.has_scripts,updated_at=excluded.updated_at`, name, desc, "import:"+folder, boolInt(hasScripts), now, now)
	if err != nil {
		return nil, err
	}
	return map[string]any{"name": name, "description": desc, "source": "import:" + folder}, nil
}
func (h *consoleExtraAPI) importSkills(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Paths     []string `json:"paths"`
		Overwrite bool     `json:"overwrite"`
	}
	if decodeJSON(r, &in) != nil || len(in.Paths) == 0 {
		writeDashboardError(w, 400, "Pilih minimal satu folder skill.")
		return
	}
	root := filepath.Join(os.Getenv("TOOLSMITH_DATA_DIR"), "skills")
	if os.Getenv("TOOLSMITH_DATA_DIR") == "" {
		root = filepath.Join("data", "skills")
	}
	_ = os.MkdirAll(root, 0700)
	results := []map[string]any{}
	for _, folder := range in.Paths[:min(len(in.Paths), 100)] {
		skill, err := h.installSkillFolder(folder, root, in.Overwrite)
		if err != nil {
			results = append(results, map[string]any{"path": folder, "ok": false, "error": err.Error()})
		} else {
			results = append(results, map[string]any{"path": folder, "ok": true, "skill": skill["name"]})
		}
	}
	writeJSON(w, 200, map[string]any{"results": results})
}
func (h *consoleExtraAPI) uploadSkill(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Filename  string `json:"filename"`
		Data      string `json:"data"`
		Overwrite bool   `json:"overwrite"`
	}
	if decodeJSON(r, &in) != nil || in.Data == "" || len(in.Data) > 28<<20 {
		writeDashboardError(w, 400, "File kosong atau terlalu besar (maks 20 MB)")
		return
	}
	raw, err := base64.StdEncoding.DecodeString(in.Data)
	if err != nil || len(raw) > 20<<20 {
		writeDashboardError(w, 400, "Invalid skill zip")
		return
	}
	reader, err := zip.NewReader(bytes.NewReader(raw), int64(len(raw)))
	if err != nil {
		writeDashboardError(w, 400, "File bukan zip yang valid")
		return
	}
	stageRoot := filepath.Join(os.Getenv("TOOLSMITH_DATA_DIR"), "skills")
	if os.Getenv("TOOLSMITH_DATA_DIR") == "" {
		stageRoot = filepath.Join("data", "skills")
	}
	_ = os.MkdirAll(stageRoot, 0700)
	stage, err := os.MkdirTemp(stageRoot, ".upload-")
	if err != nil {
		writeDashboardError(w, 500, err.Error())
		return
	}
	defer os.RemoveAll(stage)
	var mdPath string
	total := int64(0)
	fileCount := 0
	for _, file := range reader.File {
		clean := filepath.Clean(filepath.FromSlash(file.Name))
		if filepath.IsAbs(clean) || clean == ".." || strings.HasPrefix(clean, ".."+string(filepath.Separator)) {
			writeDashboardError(w, 400, "Zip contains unsafe path")
			return
		}
		if file.FileInfo().IsDir() {
			continue
		}
		fileCount++
		if fileCount > 500 {
			writeDashboardError(w, 400, "Zip terlalu banyak file (maks 500)")
			return
		}
		if strings.HasPrefix(clean, "__MACOSX") || filepath.Base(clean) == ".DS_Store" {
			continue
		}
		if file.UncompressedSize64 > 20<<20 {
			writeDashboardError(w, 400, "Zip too large")
			return
		}
		total += int64(file.UncompressedSize64)
		if total > 20<<20 {
			writeDashboardError(w, 400, "Zip too large")
			return
		}
		src, e := file.Open()
		if e != nil {
			writeDashboardError(w, 400, "Invalid zip entry")
			return
		}
		data, e := io.ReadAll(io.LimitReader(src, (20<<20)+1))
		_ = src.Close()
		if e != nil || len(data) > 20<<20 {
			writeDashboardError(w, 400, "Invalid zip entry")
			return
		}
		dest := filepath.Join(stage, clean)
		_ = os.MkdirAll(filepath.Dir(dest), 0700)
		if e = os.WriteFile(dest, data, 0600); e != nil {
			writeDashboardError(w, 500, e.Error())
			return
		}
		if filepath.Base(clean) == "SKILL.md" {
			if mdPath != "" {
				writeDashboardError(w, 400, "Zip must contain exactly one SKILL.md")
				return
			}
			mdPath = dest
		}
	}
	if mdPath == "" {
		writeDashboardError(w, 400, "Zip must contain exactly one SKILL.md")
		return
	}
	folder := filepath.Dir(mdPath)
	skill, err := h.installSkillFolder(folder, stageRoot, in.Overwrite)
	if err != nil {
		writeDashboardError(w, 400, err.Error())
		return
	}
	writeJSON(w, 201, map[string]any{"skill": skill})
}

func boolInt(v bool) int {
	if v {
		return 1
	}
	return 0
}
func (h *consoleExtraAPI) credentials(w http.ResponseWriter, r *http.Request, p string) {
	if p == "/api/credentials" && r.Method == http.MethodGet {
		rows, e := h.db.Query(`SELECT id,name,coalesce(label,''),coalesce(username_secret,''),domains,hide_username,last_used_at,created_at,updated_at FROM browser_credentials ORDER BY name`)
		if e != nil {
			writeDashboardError(w, 500, "credentials unavailable")
			return
		}
		defer rows.Close()
		items := []map[string]any{}
		for rows.Next() {
			var id, n, l, u, d, c, updated string
			var hidden bool
			var last sql.NullString
			_ = rows.Scan(&id, &n, &l, &u, &d, &hidden, &last, &c, &updated)
			var domains []string
			_ = json.Unmarshal([]byte(d), &domains)
			username := ""
			if u != "" {
				username, _ = decryptDashboardSecret(u)
			}
			items = append(items, map[string]any{"id": id, "name": n, "label": l, "username": username, "hasPassword": true, "domains": domains, "hideUsername": hidden, "lastUsedAt": nullableString(last), "createdAt": c, "updatedAt": updated})
		}
		writeJSON(w, 200, map[string]any{"credentials": items, "encryptionConfigured": dashboardEncryptionConfigured()})
		return
	}
	id := strings.TrimPrefix(p, "/api/credentials/")
	if p == "/api/credentials" && r.Method == http.MethodPost {
		id = ""
	}
	if r.Method != http.MethodPost && r.Method != http.MethodPatch && r.Method != http.MethodDelete {
		methodNotAllowed(w, "GET, POST, PATCH, DELETE")
		return
	}
	if id != "" && !regexp.MustCompile(`^[0-9a-fA-F-]{36}$`).MatchString(id) {
		writeDashboardError(w, 404, "Credential not found")
		return
	}
	if r.Method == http.MethodDelete {
		res, e := h.db.Exec(`DELETE FROM browser_credentials WHERE id=?`, id)
		if e != nil {
			writeDashboardError(w, 500, "credential delete failed")
			return
		}
		n, _ := res.RowsAffected()
		if n == 0 {
			writeDashboardError(w, 404, "Akun tidak ditemukan.")
			return
		}
		writeJSON(w, 200, map[string]any{"deleted": true})
		return
	}
	var patch map[string]json.RawMessage
	if decodeJSON(r, &patch) != nil {
		writeDashboardError(w, 400, "Invalid JSON body")
		return
	}
	if !dashboardEncryptionConfigured() {
		writeDashboardError(w, 503, "TOOLSMITH_ENCRYPTION_KEY must contain at least 32 characters to store browser credentials")
		return
	}
	name, label, username, password, created := "", "", "", "", ""
	var lastUsed sql.NullString
	domains := []string{}
	hide := false
	if r.Method == http.MethodPatch {
		var usernameSecret, passwordSecret, domainRaw string
		var hidden bool
		err := h.db.QueryRow(`SELECT name,coalesce(label,''),coalesce(username_secret,''),password_secret,domains,hide_username,last_used_at,created_at FROM browser_credentials WHERE id=?`, id).Scan(&name, &label, &usernameSecret, &passwordSecret, &domainRaw, &hidden, &lastUsed, &created)
		if err != nil {
			writeDashboardError(w, 404, "Akun tidak ditemukan.")
			return
		}
		if usernameSecret != "" {
			username, _ = decryptDashboardSecret(usernameSecret)
		}
		password = passwordSecret
		_ = json.Unmarshal([]byte(domainRaw), &domains)
		hide = hidden
	}
	decodeString := func(key string, current *string) {
		if raw, ok := patch[key]; ok {
			var value string
			if json.Unmarshal(raw, &value) == nil {
				*current = value
			}
		}
	}
	decodeString("name", &name)
	name = strings.ToLower(strings.TrimSpace(name))
	decodeString("label", &label)
	decodeString("username", &username)
	if raw, ok := patch["domains"]; ok {
		if json.Unmarshal(raw, &domains) != nil {
			writeDashboardError(w, 400, "domains must be an array")
			return
		}
	}
	if raw, ok := patch["hideUsername"]; ok {
		if json.Unmarshal(raw, &hide) != nil {
			writeDashboardError(w, 400, "hideUsername must be boolean")
			return
		}
	}
	if raw, ok := patch["password"]; ok {
		var value string
		if json.Unmarshal(raw, &value) != nil {
			writeDashboardError(w, 400, "password must be a string")
			return
		}
		if value != "" {
			if len(value) > 4096 {
				writeDashboardError(w, 400, "Password terlalu panjang")
				return
			}
			encrypted, e := encryptDashboardSecret(value)
			if e != nil {
				writeDashboardError(w, 503, e.Error())
				return
			}
			password = encrypted
		}
	}
	if !regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,63}$`).MatchString(name) || len(label) > 120 || len(username) > 320 || len(domains) == 0 {
		writeDashboardError(w, 400, "Invalid credential name or domains")
		return
	}
	if len(domains) > 20 {
		writeDashboardError(w, 400, "Maksimal 20 domain per akun.")
		return
	}
	normalized := []string{}
	seenDomains := map[string]bool{}
	for _, rawDomain := range domains {
		domain := strings.TrimSpace(rawDomain)
		if domain == "" || strings.Contains(domain, "*") {
			writeDashboardError(w, 400, "Domain tidak valid atau wildcard tidak didukung")
			return
		}
		candidate := domain
		if !strings.Contains(candidate, "://") {
			candidate = "https://" + candidate
		}
		parsed, e := url.Parse(candidate)
		if e != nil || parsed.Hostname() == "" {
			writeDashboardError(w, 400, "Invalid credential domain")
			return
		}
		domain = strings.TrimSuffix(strings.TrimPrefix(strings.ToLower(parsed.Hostname()), "www."), ".")
		if domain != "localhost" && net.ParseIP(domain) == nil && (!strings.Contains(domain, ".") || !regexp.MustCompile(`^[a-z0-9.-]+$`).MatchString(domain)) {
			writeDashboardError(w, 400, "Invalid credential domain")
			return
		}
		if !seenDomains[domain] {
			seenDomains[domain] = true
			normalized = append(normalized, domain)
		}
	}
	if len(normalized) == 0 {
		writeDashboardError(w, 400, "Isi minimal satu domain tempat akun ini boleh dipakai.")
		return
	}
	domains = normalized
	usernameSecret := ""
	if username != "" {
		var e error
		usernameSecret, e = encryptDashboardSecret(username)
		if e != nil {
			writeDashboardError(w, 503, e.Error())
			return
		}
	}
	dom, _ := json.Marshal(domains)
	now := time.Now().UTC().Format(time.RFC3339Nano)
	if r.Method == http.MethodPost {
		if _, ok := patch["password"]; !ok || password == "" {
			writeDashboardError(w, 400, "Password wajib diisi.")
			return
		}
		id = uuidForDashboard()
		created = now
		_, e := h.db.Exec(`INSERT INTO browser_credentials(id,name,label,username_secret,password_secret,domains,hide_username,created_at,updated_at) VALUES(?,?,?,?,?,?,?,?,?)`, id, name, nullIfBlank(label), nullIfBlank(usernameSecret), password, string(dom), boolInt(hide), created, now)
		if e != nil {
			writeDashboardError(w, 409, "Credential name already exists")
			return
		}
	} else {
		_, e := h.db.Exec(`UPDATE browser_credentials SET name=?,label=?,username_secret=?,password_secret=?,domains=?,hide_username=?,updated_at=? WHERE id=?`, name, nullIfBlank(label), nullIfBlank(usernameSecret), password, string(dom), boolInt(hide), now, id)
		if e != nil {
			writeDashboardError(w, 400, e.Error())
			return
		}
	}
	writeJSON(w, func() int {
		if r.Method == http.MethodPost {
			return 201
		}
		return 200
	}(), map[string]any{"credential": map[string]any{"id": id, "name": name, "label": label, "username": username, "hasPassword": password != "", "domains": domains, "hideUsername": hide, "lastUsedAt": nullableString(lastUsed), "createdAt": created, "updatedAt": now}})
}
func uuidForDashboard() string { return uuid.NewString() }
func dashboardEncryptionConfigured() bool {
	k := os.Getenv("TOOLSMITH_ENCRYPTION_KEY")
	if k == "" {
		k = os.Getenv("TOOLSMITH_SUDO_ENCRYPTION_KEY")
	}
	return len(k) >= 32
}
func encryptDashboardSecret(v string) (string, error) {
	k := os.Getenv("TOOLSMITH_ENCRYPTION_KEY")
	if k == "" {
		k = os.Getenv("TOOLSMITH_SUDO_ENCRYPTION_KEY")
	}
	if len(k) < 32 {
		return "", fmt.Errorf("encryption key unavailable")
	}
	b, e := aes.NewCipher([]byte(k)[:32])
	if e != nil {
		return "", e
	}
	g, e := cipher.NewGCM(b)
	if e != nil {
		return "", e
	}
	nonce := make([]byte, g.NonceSize())
	if _, e = rand.Read(nonce); e != nil {
		return "", e
	}
	sealed := g.Seal(nil, nonce, []byte(v), nil)
	return base64.StdEncoding.EncodeToString(nonce) + "." + base64.StdEncoding.EncodeToString(sealed[len(sealed)-g.Overhead():]) + "." + base64.StdEncoding.EncodeToString(sealed[:len(sealed)-g.Overhead()]), nil
}
func decryptDashboardSecret(v string) (string, error) {
	k := os.Getenv("TOOLSMITH_ENCRYPTION_KEY")
	if k == "" {
		k = os.Getenv("TOOLSMITH_SUDO_ENCRYPTION_KEY")
	}
	if len(k) < 32 {
		return "", fmt.Errorf("encryption key unavailable")
	}
	parts := strings.Split(v, ".")
	if len(parts) != 3 {
		return "", fmt.Errorf("invalid encrypted value")
	}
	nonce, e := base64.StdEncoding.DecodeString(parts[0])
	if e != nil {
		return "", e
	}
	tag, e := base64.StdEncoding.DecodeString(parts[1])
	if e != nil {
		return "", e
	}
	ct, e := base64.StdEncoding.DecodeString(parts[2])
	if e != nil {
		return "", e
	}
	b, e := aes.NewCipher([]byte(k)[:32])
	if e != nil {
		return "", e
	}
	g, e := cipher.NewGCM(b)
	if e != nil {
		return "", e
	}
	plain, e := g.Open(nil, nonce, append(ct, tag...), nil)
	return string(plain), e
}
func validateRootCommand(input string) error {
	name := filepath.Base(strings.TrimSpace(input))
	if name == "." || name == "" || strings.ContainsAny(input, "\\\x00") || strings.Contains(input, "..") || !regexp.MustCompile(`^[a-zA-Z0-9_.+-]+$`).MatchString(name) {
		return fmt.Errorf("Nama command tidak valid.")
	}
	blocked := map[string]bool{"sh": true, "bash": true, "dash": true, "zsh": true, "fish": true, "env": true, "python": true, "python2": true, "python3": true, "perl": true, "ruby": true, "node": true, "php": true, "busybox": true}
	if blocked[name] {
		return fmt.Errorf("Shell dan interpreter tidak diizinkan sebagai root command.")
	}
	path, err := exec.LookPath(name)
	if err != nil {
		return fmt.Errorf("Command '%s' tidak ditemukan di direktori sistem tepercaya atau tidak executable.", name)
	}
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		return err
	}
	parent := filepath.Dir(resolved)
	trusted := false
	for _, dir := range []string{"/usr/bin", "/usr/sbin", "/bin", "/sbin"} {
		real, e := filepath.EvalSymlinks(dir)
		if e == nil && parent == real {
			trusted = true
		}
	}
	alias := (name == "shutdown" || name == "reboot") && filepath.Base(resolved) == "systemctl"
	if !trusted || (filepath.Base(resolved) != name && !alias) {
		return fmt.Errorf("Command '%s' bukan executable sistem tepercaya.", name)
	}
	return nil
}

func (h *consoleExtraAPI) rootCommands(w http.ResponseWriter, r *http.Request, p string) {
	const key = "root-command-config"
	var stored struct {
		Rules             []map[string]any `json:"rules"`
		EncryptedPassword string           `json:"encryptedPassword"`
	}
	var raw string
	_ = h.db.QueryRow(`SELECT value FROM workspace_prefs WHERE key=?`, key).Scan(&raw)
	if raw != "" {
		_ = json.Unmarshal([]byte(raw), &stored)
	}
	if stored.Rules == nil {
		stored.Rules = []map[string]any{{"command": "shutdown", "args": []string{"now"}, "enabled": false}, {"command": "reboot", "args": []string{"now"}, "enabled": false}}
	}
	response := func() {
		writeJSON(w, 200, map[string]any{"rules": stored.Rules, "passwordConfigured": stored.EncryptedPassword != "", "encryptionConfigured": dashboardEncryptionConfigured()})
	}
	if r.Method == http.MethodGet {
		response()
		return
	}
	if r.Method != http.MethodPut {
		methodNotAllowed(w, "GET, PUT")
		return
	}
	var in struct {
		Rules         []map[string]any `json:"rules"`
		Password      string           `json:"password"`
		ClearPassword bool             `json:"clearPassword"`
	}
	if decodeJSON(r, &in) != nil {
		writeDashboardError(w, 400, "Invalid JSON body")
		return
	}
	if p == "/api/root-commands/password" {
		if in.Password == "" && !in.ClearPassword {
			writeDashboardError(w, 400, "Masukkan password sudo baru atau pilih hapus password.")
			return
		}
		if len(in.Password) > 4096 {
			writeDashboardError(w, 400, "Password sudo terlalu panjang.")
			return
		}
		if in.Password != "" {
			enc, e := encryptDashboardSecret(in.Password)
			if e != nil {
				writeDashboardError(w, 503, e.Error())
				return
			}
			stored.EncryptedPassword = enc
		}
		if in.ClearPassword {
			stored.EncryptedPassword = ""
		}
	} else {
		if len(in.Rules) > 100 {
			writeDashboardError(w, 400, "Aturan maksimal 100 item")
			return
		}
		for i, rule := range in.Rules {
			command, _ := rule["command"].(string)
			if err := validateRootCommand(command); err != nil {
				writeDashboardError(w, 400, err.Error())
				return
			}
			if _, ok := rule["enabled"].(bool); !ok {
				writeDashboardError(w, 400, "Invalid root command rule")
				return
			}
			args, ok := rule["args"].([]any)
			if !ok || len(args) > 32 {
				writeDashboardError(w, 400, "Root command args must be an array (max 32)")
				return
			}
			in.Rules[i]["command"] = filepath.Base(command)
			for _, arg := range args {
				value, ok := arg.(string)
				if !ok || strings.ContainsRune(value, 0) || len(value) > 256 {
					writeDashboardError(w, 400, "Invalid root command argument")
					return
				}
			}
		}
		stored.Rules = in.Rules
		if in.Password != "" {
			enc, e := encryptDashboardSecret(in.Password)
			if e != nil {
				writeDashboardError(w, 503, e.Error())
				return
			}
			stored.EncryptedPassword = enc
		}
		if in.ClearPassword {
			stored.EncryptedPassword = ""
		}
	}
	data, _ := json.Marshal(stored)
	_, e := h.db.Exec(`INSERT INTO workspace_prefs(key,value,updated_at) VALUES(?,?,?) ON CONFLICT(key) DO UPDATE SET value=excluded.value,updated_at=excluded.updated_at`, key, string(data), time.Now().UTC().Format(time.RFC3339Nano))
	if e != nil {
		writeDashboardError(w, 500, "root command config unavailable")
		return
	}
	response()
}
func (h *consoleExtraAPI) upstream(w http.ResponseWriter, r *http.Request, p string) {
	if p == "/api/upstream" && r.Method == http.MethodGet {
		h.listUpstreams(w, r)
		return
	}
	if p == "/api/upstream" && r.Method == http.MethodPost {
		h.createUpstream(w, r)
		return
	}
	if strings.HasSuffix(p, "/test") && r.Method == http.MethodPost {
		var in upstreamInput
		if decodeJSON(r, &in) != nil {
			writeDashboardError(w, 400, "Request body must be valid JSON")
			return
		}
		if err := in.validate(); err != nil {
			writeDashboardError(w, 400, err.Error())
			return
		}
		secret := in.AuthSecret
		if secret != "" {
			if _, err := coremcp.EncryptSecret(secret); err != nil {
				writeDashboardError(w, 503, err.Error())
				return
			}
		}
		tools, err := coremcp.TestUpstream(r.Context(), coremcp.UpstreamTestInput{Transport: in.Transport, Command: in.Command, CWD: in.CWD, URL: in.URL, AuthType: in.AuthType, AuthSecret: secret, Args: jsonText(in.Args), Env: jsonText(in.Env), Headers: jsonText(in.Headers), TimeoutMS: in.TimeoutMS})
		if err != nil {
			writeDashboardError(w, 502, err.Error())
			return
		}
		writeJSON(w, 200, map[string]any{"serverInfo": map[string]any{"name": "upstream"}, "tools": tools})
		return
	}
	toolMatch := regexp.MustCompile(`^/api/upstream/([^/]+)/tools/(.+)$`).FindStringSubmatch(p)
	if toolMatch != nil && r.Method == http.MethodPatch {
		var in struct {
			Exposed    *bool           `json:"exposed"`
			Permission json.RawMessage `json:"permission"`
			CustomRule json.RawMessage `json:"customRule"`
		}
		if decodeJSON(r, &in) != nil || (in.Exposed == nil && len(in.Permission) == 0 && len(in.CustomRule) == 0) {
			writeDashboardError(w, 400, "No tool setting provided")
			return
		}
		var exposedName string
		err := h.db.QueryRow(`SELECT exposed_name FROM upstream_tools WHERE server_id=? AND name=?`, toolMatch[1], toolMatch[2]).Scan(&exposedName)
		if err != nil {
			writeDashboardError(w, 404, "Unknown upstream tool")
			return
		}
		if in.Exposed != nil {
			_, err = h.db.Exec(`UPDATE upstream_tools SET exposed=?,updated_at=? WHERE server_id=? AND name=?`, boolInt(*in.Exposed), time.Now().UTC().Format(time.RFC3339Nano), toolMatch[1], toolMatch[2])
			if err != nil {
				writeDashboardError(w, 400, err.Error())
				return
			}
		}
		var permission *controlplane.Mode
		if len(in.Permission) > 0 && string(in.Permission) != "null" {
			var mode controlplane.Mode
			if json.Unmarshal(in.Permission, &mode) != nil || (mode != controlplane.Allow && mode != controlplane.RequireApproval && mode != controlplane.Block && mode != controlplane.Custom) {
				writeDashboardError(w, 400, "Invalid permission mode")
				return
			}
			permission = &mode
		}
		rule, ruleErr := parseDashboardCustomRule(in.CustomRule)
		if ruleErr != nil {
			writeDashboardError(w, 400, ruleErr.Error())
			return
		}
		if h.policy != nil {
			if len(in.Permission) > 0 && string(in.Permission) == "null" {
				if err = h.policy.ClearToolPermission(r.Context(), exposedName); err != nil {
					writeDashboardError(w, 400, err.Error())
					return
				}
			}
			if permission != nil || rule != nil || in.Exposed != nil || len(in.CustomRule) > 0 {
				if err = h.policy.SetTool(r.Context(), exposedName, in.Exposed, permission, rule); err != nil {
					writeDashboardError(w, 400, err.Error())
					return
				}
			}
		}
		permissionData := h.toolPermissionData(r.Context(), exposedName)
		exposed := in.Exposed
		if exposed == nil {
			var current bool
			_ = h.db.QueryRow(`SELECT exposed FROM upstream_tools WHERE server_id=? AND name=?`, toolMatch[1], toolMatch[2]).Scan(&current)
			exposed = &current
		}
		writeJSON(w, 200, map[string]any{"tool": map[string]any{"name": toolMatch[2], "exposedName": exposedName, "exposed": *exposed, "permission": permissionData["permission"], "permissionOverride": permissionData["permissionOverride"], "defaultPermission": permissionData["defaultPermission"], "alwaysAsk": permissionData["alwaysAsk"], "customRule": permissionData["customRule"]}})
		return
	}
	idMatch := regexp.MustCompile(`^/api/upstream/([^/]+)(?:/(reconnect))?$`).FindStringSubmatch(p)
	if idMatch != nil {
		id := idMatch[1]
		if idMatch[2] == "reconnect" && r.Method == http.MethodPost {
			if err := h.refreshUpstream(r.Context()); err != nil {
				writeDashboardError(w, 502, err.Error())
				return
			}
			h.getUpstream(w, r, id)
			return
		}
		switch r.Method {
		case http.MethodGet:
			h.getUpstream(w, r, id)
			return
		case http.MethodPatch:
			h.updateUpstream(w, r, id)
			return
		case http.MethodDelete:
			res, e := h.db.Exec(`DELETE FROM upstream_servers WHERE id=?`, id)
			if e != nil {
				writeDashboardError(w, 500, e.Error())
				return
			}
			n, _ := res.RowsAffected()
			if n == 0 {
				writeDashboardError(w, 404, "Unknown upstream server")
				return
			}
			_, _ = h.db.Exec(`DELETE FROM upstream_tools WHERE server_id=?`, id)
			_ = h.refreshUpstream(r.Context())
			writeJSON(w, 200, map[string]any{"deleted": true, "id": id})
			return
		}
	}
	methodNotAllowed(w, "GET, POST, PATCH, DELETE")
}

type upstreamInput struct {
	Name       string            `json:"name"`
	Transport  string            `json:"transport"`
	Command    string            `json:"command"`
	Args       []string          `json:"args"`
	Env        map[string]string `json:"env"`
	CWD        string            `json:"cwd"`
	URL        string            `json:"url"`
	AuthType   string            `json:"authType"`
	AuthSecret string            `json:"authSecret"`
	Headers    map[string]string `json:"headers"`
	ReadRoots  []string          `json:"readRoots"`
	WriteRoots []string          `json:"writeRoots"`
	TimeoutMS  int               `json:"timeoutMs"`
	Enabled    *bool             `json:"enabled"`
}

func (in *upstreamInput) validate() error {
	in.Name = strings.TrimSpace(in.Name)
	if in.Name == "" || len(in.Name) > 120 {
		return fmt.Errorf("name is required")
	}
	if in.Transport != "stdio" && in.Transport != "streamable-http" {
		return fmt.Errorf("transport must be stdio or streamable-http")
	}
	if in.Transport == "stdio" && strings.TrimSpace(in.Command) == "" {
		return fmt.Errorf("command is required")
	}
	if in.Transport == "streamable-http" && strings.TrimSpace(in.URL) == "" {
		return fmt.Errorf("url is required")
	}
	if in.TimeoutMS <= 0 {
		in.TimeoutMS = 30000
	}
	if in.TimeoutMS > 300000 {
		return fmt.Errorf("timeoutMs is too large")
	}
	return nil
}
func jsonText(v any) string {
	if v == nil {
		return ""
	}
	b, _ := json.Marshal(v)
	return string(b)
}
func (h *consoleExtraAPI) refreshUpstream(ctx context.Context) error {
	if h.registry == nil {
		return nil
	}
	return h.registry.RefreshUpstream(ctx)
}
func (h *consoleExtraAPI) listUpstreams(w http.ResponseWriter, r *http.Request) {
	rows, e := h.db.Query(`SELECT id,name,transport,coalesce(command,''),coalesce(args,''),coalesce(env,''),coalesce(cwd,''),coalesce(url,''),auth_type,coalesce(headers,''),coalesce(read_roots,''),coalesce(write_roots,''),timeout_ms,enabled,status,last_error,created_at,updated_at FROM upstream_servers ORDER BY updated_at DESC`)
	if e != nil {
		writeDashboardError(w, 500, "upstream unavailable")
		return
	}
	defer rows.Close()
	servers := []map[string]any{}
	for rows.Next() {
		var id, n, t, cmd, args, env, cwd, url, auth, headers, read, write, status, created, updated string
		var timeout int
		var enabled bool
		var last sql.NullString
		_ = rows.Scan(&id, &n, &t, &cmd, &args, &env, &cwd, &url, &auth, &headers, &read, &write, &timeout, &enabled, &status, &last, &created, &updated)
		servers = append(servers, map[string]any{"id": id, "name": n, "transport": t, "command": nullableAny(cmd), "args": jsonRawOrEmpty(args), "env": map[string]any{}, "cwd": nullableAny(cwd), "url": nullableAny(url), "authType": auth, "hasAuthSecret": auth != "" && auth != "none", "headers": jsonRawOrEmpty(headers), "readRoots": jsonRawOrEmpty(read), "writeRoots": jsonRawOrEmpty(write), "timeoutMs": timeout, "enabled": enabled, "status": status, "lastError": nullableString(last), "createdAt": created, "updatedAt": updated})
	}
	writeJSON(w, 200, map[string]any{"servers": servers})
}
func (h *consoleExtraAPI) toolPermissionData(ctx context.Context, name string) map[string]any {
	if h.policy == nil {
		return map[string]any{"permission": nil, "permissionOverride": nil, "defaultPermission": nil, "alwaysAsk": false, "customRule": nil}
	}
	risk := "medium"
	if h.registry != nil {
		risk = h.registry.Risk(name)
	}
	policy, err := h.policy.Policy(ctx, name, risk)
	if err != nil {
		return map[string]any{"permission": nil, "permissionOverride": nil, "defaultPermission": nil, "alwaysAsk": false, "customRule": nil}
	}
	return map[string]any{"permission": policy.Permission, "permissionOverride": policy.PermissionOverride, "defaultPermission": policy.DefaultPermission, "alwaysAsk": policy.AlwaysAsk, "customRule": policy.CustomRule}
}
func parseDashboardCustomRule(raw json.RawMessage) (*controlplane.Rule, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	if string(raw) == "null" {
		return nil, fmt.Errorf("Invalid custom permission rule")
	}
	var value string
	if json.Unmarshal(raw, &value) == nil {
		switch value {
		case "approval":
			return &controlplane.Rule{Version: 1, Match: "all", Conditions: []controlplane.Condition{}, Action: controlplane.ActionApproval, FallbackAction: controlplane.ActionApproval}, nil
		case "high_risk":
			return &controlplane.Rule{Version: 1, Match: "all", Conditions: []controlplane.Condition{{Field: "tool.risk", Operator: "equals", Value: "high"}}, Action: controlplane.ActionApproval, FallbackAction: controlplane.ActionAllow}, nil
		case "block_high_risk":
			return &controlplane.Rule{Version: 1, Match: "all", Conditions: []controlplane.Condition{{Field: "tool.risk", Operator: "equals", Value: "high"}}, Action: controlplane.ActionBlock, FallbackAction: controlplane.ActionAllow}, nil
		default:
			return nil, fmt.Errorf("Invalid custom permission rule")
		}
	}
	var rule controlplane.Rule
	if json.Unmarshal(raw, &rule) != nil || rule.Version != 1 || (rule.Match != "all" && rule.Match != "any") || len(rule.Conditions) > 20 {
		return nil, fmt.Errorf("Invalid custom permission rule")
	}
	validOperators := map[string]bool{"equals": true, "not_equals": true, "contains": true, "not_contains": true, "starts_with": true, "ends_with": true, "greater_than": true, "less_than": true, "exists": true, "not_exists": true, "in": true, "not_in": true}
	for _, condition := range rule.Conditions {
		if condition.Field == "" || len(condition.Field) > 256 || strings.TrimSpace(condition.Field) != condition.Field || !validOperators[condition.Operator] || len(condition.Value) > 2000 {
			return nil, fmt.Errorf("Invalid custom permission rule")
		}
		if condition.Field != "tool.name" && condition.Field != "tool.risk" {
			if !strings.HasPrefix(condition.Field, "args.") || len(condition.Field) <= 5 {
				return nil, fmt.Errorf("Invalid custom permission rule")
			}
			for _, segment := range strings.Split(strings.TrimPrefix(condition.Field, "args."), ".") {
				if !regexp.MustCompile(`^[A-Za-z0-9_$-]+$`).MatchString(segment) || segment == "__proto__" || segment == "prototype" || segment == "constructor" {
					return nil, fmt.Errorf("Invalid custom permission rule")
				}
			}
		}
		if condition.Operator != "exists" && condition.Operator != "not_exists" && strings.TrimSpace(condition.Value) == "" {
			return nil, fmt.Errorf("Invalid custom permission rule")
		}
	}
	if rule.Action != controlplane.ActionAllow && rule.Action != controlplane.ActionApproval && rule.Action != controlplane.ActionBlock {
		return nil, fmt.Errorf("Invalid custom permission rule")
	}
	if rule.FallbackAction != controlplane.ActionAllow && rule.FallbackAction != controlplane.ActionApproval && rule.FallbackAction != controlplane.ActionBlock {
		return nil, fmt.Errorf("Invalid custom permission rule")
	}
	return &rule, nil
}

func (h *consoleExtraAPI) getUpstream(w http.ResponseWriter, r *http.Request, id string) {
	h.getUpstreamStatus(w, r, id, http.StatusOK)
}
func (h *consoleExtraAPI) getUpstreamStatus(w http.ResponseWriter, r *http.Request, id string, httpStatus int) {
	var n, t, cmd, args, env, cwd, url, auth, headers, read, write, status, created, updated string
	var timeout int
	var enabled bool
	var last sql.NullString
	err := h.db.QueryRow(`SELECT name,transport,coalesce(command,''),coalesce(args,''),coalesce(env,''),coalesce(cwd,''),coalesce(url,''),auth_type,coalesce(headers,''),coalesce(read_roots,''),coalesce(write_roots,''),timeout_ms,enabled,status,last_error,created_at,updated_at FROM upstream_servers WHERE id=?`, id).Scan(&n, &t, &cmd, &args, &env, &cwd, &url, &auth, &headers, &read, &write, &timeout, &enabled, &status, &last, &created, &updated)
	if err != nil {
		writeDashboardError(w, 404, "Unknown upstream server")
		return
	}
	tools := []map[string]any{}
	rows, e := h.db.Query(`SELECT name,exposed_name,description,input_schema,annotations,exposed FROM upstream_tools WHERE server_id=? ORDER BY name`, id)
	if e == nil {
		defer rows.Close()
		for rows.Next() {
			var name, exposed, description, schema, annotations string
			var shown bool
			_ = rows.Scan(&name, &exposed, &description, &schema, &annotations, &shown)
			permission := h.toolPermissionData(r.Context(), exposed)
			tools = append(tools, map[string]any{"name": name, "exposedName": exposed, "description": description, "inputSchema": jsonRawOrEmpty(schema), "annotations": jsonRawOrEmpty(annotations), "exposed": shown, "permission": permission["permission"], "permissionOverride": permission["permissionOverride"], "defaultPermission": permission["defaultPermission"], "alwaysAsk": permission["alwaysAsk"], "customRule": permission["customRule"]})
		}
	}
	writeJSON(w, httpStatus, map[string]any{"server": map[string]any{"id": id, "name": n, "transport": t, "command": nullableAny(cmd), "args": jsonRawOrEmpty(args), "env": map[string]any{}, "cwd": nullableAny(cwd), "url": nullableAny(url), "authType": auth, "hasAuthSecret": auth != "" && auth != "none", "headers": jsonRawOrEmpty(headers), "readRoots": jsonRawOrEmpty(read), "writeRoots": jsonRawOrEmpty(write), "timeoutMs": timeout, "enabled": enabled, "status": status, "lastError": nullableString(last), "createdAt": created, "updatedAt": updated}, "tools": tools})
}
func (h *consoleExtraAPI) createUpstream(w http.ResponseWriter, r *http.Request) {
	var in upstreamInput
	if decodeJSON(r, &in) != nil {
		writeDashboardError(w, 400, "Request body must be valid JSON")
		return
	}
	if err := in.validate(); err != nil {
		writeDashboardError(w, 400, err.Error())
		return
	}
	id := uuidForDashboard()
	if in.Enabled == nil {
		v := true
		in.Enabled = &v
	}
	secret := ""
	if in.AuthSecret != "" {
		var e error
		secret, e = coremcp.EncryptSecret(in.AuthSecret)
		if e != nil {
			writeDashboardError(w, 503, e.Error())
			return
		}
	}
	env := jsonText(in.Env)
	if env != "" {
		enc, e := coremcp.EncryptSecret(env)
		if e != nil {
			writeDashboardError(w, 503, e.Error())
			return
		}
		env = enc
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	_, err := h.db.Exec(`INSERT INTO upstream_servers(id,name,transport,command,args,env,cwd,url,auth_type,auth_secret,headers,read_roots,write_roots,timeout_ms,enabled,status,created_at,updated_at) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,'down',?,?)`, id, in.Name, in.Transport, nullIfBlank(in.Command), jsonText(in.Args), nullIfBlank(env), nullIfBlank(in.CWD), nullIfBlank(in.URL), in.AuthType, nullIfBlank(secret), jsonText(in.Headers), jsonText(in.ReadRoots), jsonText(in.WriteRoots), in.TimeoutMS, boolInt(*in.Enabled), now, now)
	if err != nil {
		writeDashboardError(w, 409, err.Error())
		return
	}
	if *in.Enabled {
		if err = h.refreshUpstream(r.Context()); err != nil {
			writeDashboardError(w, 502, err.Error())
			return
		}
	}
	h.getUpstreamStatus(w, r, id, http.StatusCreated)
}
func (h *consoleExtraAPI) updateUpstream(w http.ResponseWriter, r *http.Request, id string) {
	var in map[string]json.RawMessage
	if decodeJSON(r, &in) != nil {
		writeDashboardError(w, 400, "Invalid JSON body")
		return
	}
	var current struct {
		Name, Transport, Command, Args, Env, CWD, URL, Auth, Secret, Headers, Read, Write string
		Timeout                                                                           int
		Enabled                                                                           bool
	}
	err := h.db.QueryRow(`SELECT name,transport,coalesce(command,''),coalesce(args,''),coalesce(env,''),coalesce(cwd,''),coalesce(url,''),auth_type,coalesce(auth_secret,''),coalesce(headers,''),coalesce(read_roots,''),coalesce(write_roots,''),timeout_ms,enabled FROM upstream_servers WHERE id=?`, id).Scan(&current.Name, &current.Transport, &current.Command, &current.Args, &current.Env, &current.CWD, &current.URL, &current.Auth, &current.Secret, &current.Headers, &current.Read, &current.Write, &current.Timeout, &current.Enabled)
	if err != nil {
		writeDashboardError(w, 404, "Unknown upstream server")
		return
	}
	var patch upstreamInput
	encodedPatch, _ := json.Marshal(in)
	_ = json.Unmarshal(encodedPatch, &patch)
	if patch.Name != "" {
		current.Name = patch.Name
	}
	if patch.Transport != "" {
		current.Transport = patch.Transport
	}
	if patch.Command != "" {
		current.Command = patch.Command
	}
	if patch.CWD != "" {
		current.CWD = patch.CWD
	}
	if patch.URL != "" {
		current.URL = patch.URL
	}
	if patch.AuthType != "" {
		current.Auth = patch.AuthType
	}
	if patch.AuthSecret != "" {
		v, e := coremcp.EncryptSecret(patch.AuthSecret)
		if e != nil {
			writeDashboardError(w, 503, e.Error())
			return
		}
		current.Secret = v
	}
	if patch.Args != nil {
		current.Args = jsonText(patch.Args)
	}
	if patch.Env != nil {
		v := jsonText(patch.Env)
		if v != "" {
			v2, e := coremcp.EncryptSecret(v)
			if e != nil {
				writeDashboardError(w, 503, e.Error())
				return
			}
			v = v2
		}
		current.Env = v
	}
	if patch.Headers != nil {
		current.Headers = jsonText(patch.Headers)
	}
	if patch.ReadRoots != nil {
		current.Read = jsonText(patch.ReadRoots)
	}
	if patch.WriteRoots != nil {
		current.Write = jsonText(patch.WriteRoots)
	}
	if patch.TimeoutMS > 0 {
		current.Timeout = patch.TimeoutMS
	}
	validation := upstreamInput{Name: current.Name, Transport: current.Transport, Command: current.Command, URL: current.URL, AuthType: current.Auth, TimeoutMS: current.Timeout}
	if err := validation.validate(); err != nil {
		writeDashboardError(w, 400, err.Error())
		return
	}
	if patch.Enabled != nil {
		current.Enabled = *patch.Enabled
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	_, err = h.db.Exec(`UPDATE upstream_servers SET name=?,transport=?,command=?,args=?,env=?,cwd=?,url=?,auth_type=?,auth_secret=?,headers=?,read_roots=?,write_roots=?,timeout_ms=?,enabled=?,updated_at=? WHERE id=?`, current.Name, current.Transport, nullIfBlank(current.Command), current.Args, nullIfBlank(current.Env), nullIfBlank(current.CWD), nullIfBlank(current.URL), current.Auth, nullIfBlank(current.Secret), current.Headers, current.Read, current.Write, current.Timeout, boolInt(current.Enabled), now, id)
	if err != nil {
		writeDashboardError(w, 400, err.Error())
		return
	}
	if err = h.refreshUpstream(r.Context()); err != nil {
		writeDashboardError(w, 502, err.Error())
		return
	}
	h.getUpstream(w, r, id)
}
func jsonRawOrEmpty(s string) any {
	if s == "" {
		return []any{}
	}
	var v any
	if json.Unmarshal([]byte(s), &v) == nil {
		return v
	}
	return s
}
func (h *consoleExtraAPI) tunnels(w http.ResponseWriter, r *http.Request, p string) {
	if p == "/api/tunnels/status" && r.Method == http.MethodGet {
		path, err := exec.LookPath("cloudflared")
		result := map[string]any{"installed": err == nil, "available": err == nil, "path": nil, "version": nil}
		if err == nil {
			result["path"] = path
			if out, e := exec.CommandContext(r.Context(), path, "--version").CombinedOutput(); e == nil {
				version := strings.TrimSpace(strings.SplitN(string(out), "\n", 2)[0])
				result["version"] = version
			}
		}
		writeJSON(w, 200, result)
		return
	}
	if p == "/api/tunnels/events" && r.Method == http.MethodGet {
		h.tunnelEvents(w, r)
		return
	}
	switch {
	case p == "/api/tunnels" && r.Method == http.MethodGet:
		out, e := h.registry.Call(r.Context(), "tunnel_list", map[string]any{})
		if e != nil {
			writeDashboardError(w, 500, e.Error())
			return
		}
		writeJSON(w, 200, out)
	case p == "/api/tunnels" && r.Method == http.MethodPost:
		var in struct {
			Target string `json:"target"`
		}
		if decodeJSON(r, &in) != nil {
			writeDashboardError(w, 400, "Invalid JSON body")
			return
		}
		out, e := h.registry.Call(r.Context(), "tunnel_start", map[string]any{"target": in.Target})
		if e != nil {
			writeDashboardError(w, 400, e.Error())
			return
		}
		writeJSON(w, 201, out)
	case strings.HasPrefix(p, "/api/tunnels/"):
		parts := strings.Split(strings.TrimPrefix(p, "/api/tunnels/"), "/")
		if len(parts) == 2 && parts[1] == "logs" && r.Method == http.MethodGet {
			out, e := h.registry.Call(r.Context(), "tunnel_status", map[string]any{"id": parts[0]})
			if e != nil {
				writeDashboardError(w, 404, e.Error())
				return
			}
			item, _ := out.(map[string]any)
			tunnel, _ := item["tunnel"].(map[string]any)
			writeJSON(w, 200, map[string]any{"id": parts[0], "logs": tunnel["logs"]})
			return
		}
		if len(parts) == 1 && (r.Method == http.MethodPost || r.Method == http.MethodDelete) {
			out, e := h.registry.Call(r.Context(), "tunnel_stop", map[string]any{"id": parts[0]})
			if e != nil {
				writeDashboardError(w, 404, e.Error())
				return
			}
			writeJSON(w, 200, out)
			return
		}
		if len(parts) == 1 && r.Method == http.MethodGet {
			out, e := h.registry.Call(r.Context(), "tunnel_status", map[string]any{"id": parts[0]})
			if e != nil {
				writeDashboardError(w, 404, e.Error())
				return
			}
			writeJSON(w, 200, out)
			return
		}
		if len(parts) == 2 && (parts[1] == "stop") && (r.Method == http.MethodPost || r.Method == http.MethodDelete) {
			out, e := h.registry.Call(r.Context(), "tunnel_stop", map[string]any{"id": parts[0]})
			if e != nil {
				writeDashboardError(w, 404, e.Error())
				return
			}
			writeJSON(w, 200, out)
			return
		}
		methodNotAllowed(w, "GET, POST, DELETE")
	default:
		methodNotAllowed(w, "GET, POST")
	}
}
func (h *consoleExtraAPI) processSnapshots(ctx context.Context) []map[string]any {
	items := managedprocess.Snapshots()
	if h.upstreamProcesses != nil {
		items = append(items, h.upstreamProcesses.ProcessSnapshots()...)
	}

	for _, item := range items {
		if item["source"] != "upstream" {
			continue
		}
		if item["status"] != "running" && item["status"] != "stopping" {
			continue
		}
		pid := 0
		switch v := item["pid"].(type) {
		case int:
			pid = v
		case int64:
			pid = int(v)
		case float64:
			pid = int(v)
		}
		if pid > 1 {
			for k, v := range managedprocess.ReadMetrics(pid) {
				item[k] = v
			}
		}
	}
	sort.SliceStable(items, func(i, j int) bool {
		a, _ := items[i]["startedAt"].(string)
		b, _ := items[j]["startedAt"].(string)
		return a > b
	})
	return items
}
func (h *consoleExtraAPI) managedProcessPIDs(ctx context.Context) map[int]bool {
	out := map[int]bool{}
	for _, item := range h.processSnapshots(ctx) {
		if item["status"] != "running" && item["status"] != "stopping" {
			continue
		}
		if pid, ok := item["pid"].(int); ok && pid > 1 {
			out[pid] = true
		} else if pid, ok := item["pid"].(int64); ok && pid > 1 {
			out[int(pid)] = true
		} else if pid, ok := item["pid"].(float64); ok && pid > 1 {
			out[int(pid)] = true
		}
	}
	return out
}
func (h *consoleExtraAPI) memoryBreakdown(ctx context.Context) map[string]any {
	upstream := map[int]bool{}
	for _, item := range h.processSnapshots(ctx) {
		if item["source"] != "upstream" || (item["status"] != "running" && item["status"] != "stopping") {
			continue
		}
		switch pid := item["pid"].(type) {
		case int:
			if pid > 1 {
				upstream[pid] = true
			}
		case int64:
			if pid > 1 {
				upstream[int(pid)] = true
			}
		case float64:
			if pid > 1 {
				upstream[int(pid)] = true
			}
		}
	}
	return memoryBreakdownWithUpstream(h.managedProcessPIDs(ctx), upstream)
}
func (h *consoleExtraAPI) stopLeftover(ctx context.Context, pid int, scope string) map[string]any {
	managed := h.managedProcessPIDs(ctx)
	if scope != "" {
		return stopDetachedScope(scope, managed)
	}
	return stopDetachedPID(pid, managed)
}

func (h *consoleExtraAPI) processes(w http.ResponseWriter, r *http.Request, p string) {
	if p == "/api/processes" && r.Method == http.MethodGet {
		writeJSON(w, 200, map[string]any{"processes": h.processSnapshots(r.Context()), "scope": "toolsmith-managed"})
		return
	}
	if p == "/api/processes/memory" && r.Method == http.MethodGet {
		writeJSON(w, 200, h.memoryBreakdown(r.Context()))
		return
	}
	if p == "/api/processes/leftovers/stop" && r.Method == http.MethodPost {
		var in struct {
			PID   int    `json:"pid"`
			Scope string `json:"scope"`
		}
		if decodeJSON(r, &in) != nil {
			writeDashboardError(w, 400, "Invalid JSON body")
			return
		}
		result := h.stopLeftover(r.Context(), in.PID, in.Scope)
		if result["ok"] != true {
			reason, _ := result["reason"].(string)
			status := 409
			message := "Only detached leftovers can be stopped here"
			if reason == "invalid" {
				status = 400
				message = "Give a pid or a toolsmith-cmd scope"
			} else if reason == "not_found" {
				status = 404
				message = "Process not found"
			}
			writeJSON(w, status, map[string]any{"error": message, "code": reason})
			return
		}
		writeJSON(w, 200, map[string]any{"stopped": true, "forced": result["forced"]})
		return
	}
	match := regexp.MustCompile(`^/api/processes/([^/]+)$`).FindStringSubmatch(p)
	if match != nil && r.Method == http.MethodDelete {
		items := h.processSnapshots(r.Context())
		var found map[string]any
		for _, item := range items {
			if item["id"] == match[1] {
				found = item
				break
			}
		}
		if found == nil {
			writeDashboardError(w, 404, "Process not found")
			return
		}
		if found["stoppable"] != true {
			writeDashboardError(w, 409, "Process cannot be stopped")
			return
		}
		stopped := false
		if strings.HasPrefix(match[1], "upstream:") && h.upstreamProcesses != nil {
			stopped = h.upstreamProcesses.StopProcess(strings.TrimPrefix(match[1], "upstream:"))
		}
		if !stopped && managedprocess.Source(match[1]) == "tunnel" && h.registry != nil {
			_, err := h.registry.Call(r.Context(), "tunnel_stop", map[string]any{"id": match[1]})
			stopped = err == nil
		}
		if !stopped {
			stopped = managedprocess.Stop(match[1])
			if stopped && h.terminal != nil {
				h.terminal.DisposeByProcessID(match[1])
			}
		}
		if !stopped && h.terminal != nil {
			stopped = h.terminal.Dispose(match[1])
		}
		if !stopped && h.registry != nil {
			_, err := h.registry.Call(r.Context(), "tunnel_stop", map[string]any{"id": match[1]})
			stopped = err == nil
		}
		if !stopped {
			writeDashboardError(w, 409, "Process cannot be stopped")
			return
		}
		found["status"] = "stopped"
		writeJSON(w, 200, map[string]any{"stopped": true, "process": found})
		return
	}
	methodNotAllowed(w, "GET, DELETE, POST")
}
func (h *consoleExtraAPI) tunnelEvents(w http.ResponseWriter, r *http.Request) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		writeDashboardError(w, 500, "streaming unsupported")
		return
	}
	w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache, no-store, must-revalidate")
	w.Header().Set("Connection", "keep-alive")
	w.WriteHeader(200)
	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()
	send := func() {
		out, err := h.registry.Call(r.Context(), "tunnel_list", map[string]any{})
		if err == nil {
			b, _ := json.Marshal(out)
			_, _ = fmt.Fprintf(w, "event: tunnels\ndata: %s\n\n", b)
			flusher.Flush()
		}
	}
	send()
	for {
		select {
		case <-r.Context().Done():
			return
		case <-ticker.C:
			send()
		}
	}
}

func (h *consoleExtraAPI) watch(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		methodNotAllowed(w, "POST")
		return
	}
	var in struct {
		Stream string   `json:"stream"`
		Topics []string `json:"topics"`
	}
	if decodeJSON(r, &in) != nil {
		writeDashboardError(w, 400, "Body harus JSON")
		return
	}
	if in.Stream == "" {
		writeDashboardError(w, 400, "stream wajib diisi")
		return
	}
	if len(in.Topics) > 16 {
		writeDashboardError(w, 400, "Topik harus array (maksimal 16)")
		return
	}
	allowed := []*regexp.Regexp{regexp.MustCompile(`^/api/dashboard$`), regexp.MustCompile(`^/api/server/(overview|processes|ports|schedule|disk)$`), regexp.MustCompile(`^/api/processes(/memory)?$`), regexp.MustCompile(`^/api/tunnels$`), regexp.MustCompile(`^/api/upstream$`), regexp.MustCompile(`^/api/logs$`), regexp.MustCompile(`^/api/mcp/connections$`), regexp.MustCompile(`^/api/remote-desktop$`), regexp.MustCompile(`^/api/workspace/git-status$`)}
	topics := []string{}
	for _, topic := range in.Topics {
		if len(topic) > 1000 || !strings.HasPrefix(topic, "/") {
			writeDashboardError(w, 400, "Topik tidak valid")
			return
		}
		path := strings.SplitN(topic, "?", 2)[0]
		ok := false
		for _, re := range allowed {
			if re.MatchString(path) {
				ok = true
				break
			}
		}
		if !ok {
			writeDashboardError(w, 400, "Topik tidak bisa dipantau: "+path)
			return
		}
		topics = append(topics, topic)
	}
	writeJSON(w, 200, map[string]any{"topics": topics})
}

var _ = context.Background
