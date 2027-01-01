package httpserver

import (
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/google/uuid"
)

// Folder picker and project creation for the Console. Every path must resolve
// inside an allowed root, and folders are created through os.Root so a symlink
// swapped in after validation cannot escape that root.

const maxFolderEntries = 1000

var projectCreateMu sync.Mutex

type folderError struct {
	status  int
	message string
}

func (e *folderError) Error() string { return e.message }

func folderFail(status int, message string) error { return &folderError{status, message} }

func writeFolderError(w http.ResponseWriter, err error) {
	var known *folderError
	if errors.As(err, &known) {
		writeDashboardError(w, known.status, known.message)
		return
	}
	writeDashboardError(w, http.StatusServiceUnavailable, "operasi folder gagal")
}

// projectRoots returns the resolved directories the Console may browse: the
// home directory first, then TOOLSMITH_DEFAULT_CWD and TOOLSMITH_PROJECT_ROOTS
// (an OS path list). A filesystem root is accepted only from the latter.
func projectRoots() []string {
	roots := []string{}
	add := func(path string, allowFilesystemRoot bool) {
		if path == "" || !filepath.IsAbs(path) {
			return
		}
		real, err := filepath.EvalSymlinks(path)
		if err != nil {
			return
		}
		if info, err := os.Stat(real); err != nil || !info.IsDir() {
			return
		}
		if !allowFilesystemRoot && filepath.Dir(real) == real {
			return
		}
		for _, existing := range roots {
			if existing == real {
				return
			}
		}
		roots = append(roots, real)
	}
	home, _ := os.UserHomeDir()
	add(home, false)
	add(os.Getenv("TOOLSMITH_DEFAULT_CWD"), false)
	for _, path := range filepath.SplitList(os.Getenv("TOOLSMITH_PROJECT_ROOTS")) {
		add(path, true)
	}
	return roots
}

// containingRoot returns the allowed root holding path and path relative to it.
func containingRoot(roots []string, path string) (string, string, bool) {
	for _, root := range roots {
		rel, err := filepath.Rel(root, path)
		if err == nil && (rel == "." || filepath.IsLocal(rel)) {
			return root, rel, true
		}
	}
	return "", "", false
}

// resolveFolder turns client input (absolute or ~) into an existing directory
// inside an allowed root, with all symlinks resolved.
func resolveFolder(roots []string, input string) (string, error) {
	if strings.ContainsRune(input, 0) {
		return "", folderFail(http.StatusBadRequest, "Path tidak valid")
	}
	if input == "~" || strings.HasPrefix(input, "~/") {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		input = filepath.Join(home, strings.TrimPrefix(input, "~"))
	}
	if !filepath.IsAbs(input) {
		return "", folderFail(http.StatusBadRequest, "Path harus absolut")
	}
	real, err := filepath.EvalSymlinks(filepath.Clean(input))
	if errors.Is(err, fs.ErrNotExist) {
		return "", folderFail(http.StatusNotFound, "Folder tidak ditemukan")
	}
	if errors.Is(err, fs.ErrPermission) {
		return "", folderFail(http.StatusForbidden, "Akses folder ditolak")
	}
	if err != nil {
		return "", folderFail(http.StatusBadRequest, "Path tidak valid")
	}
	if _, _, ok := containingRoot(roots, real); !ok {
		return "", folderFail(http.StatusForbidden, "Folder di luar lokasi yang diizinkan")
	}
	if info, err := os.Stat(real); err != nil || !info.IsDir() {
		return "", folderFail(http.StatusBadRequest, "Path bukan folder")
	}
	return real, nil
}

func validFolderName(name string) bool {
	return name != "" && name != "." && name != ".." && len(name) <= 255 &&
		!strings.ContainsAny(name, `/\`) && strings.IndexFunc(name, unicode.IsControl) < 0 &&
		filepath.IsLocal(name)
}

// serveFolders handles GET /api/folders?path=<dir>&hidden=1.
func serveFolders(w http.ResponseWriter, r *http.Request, db *sql.DB) {
	roots := projectRoots()
	if len(roots) == 0 {
		writeDashboardError(w, http.StatusServiceUnavailable, "Tidak ada lokasi folder yang tersedia")
		return
	}
	input := r.URL.Query().Get("path")
	if input == "" {
		input = roots[0]
	}
	path, err := resolveFolder(roots, input)
	if err != nil {
		writeFolderError(w, err)
		return
	}
	registered := map[string]string{}
	rows, err := db.QueryContext(r.Context(), "SELECT id,root FROM projects")
	if err != nil {
		writeFolderError(w, err)
		return
	}
	defer rows.Close()
	for rows.Next() {
		var id, root string
		if err := rows.Scan(&id, &root); err != nil {
			writeFolderError(w, err)
			return
		}
		registered[root] = id
	}
	if err := rows.Err(); err != nil {
		writeFolderError(w, err)
		return
	}
	dir, err := os.ReadDir(path)
	if err != nil {
		writeDashboardError(w, http.StatusForbidden, "Folder tidak bisa dibaca")
		return
	}
	showHidden := r.URL.Query().Get("hidden") == "1"
	entries := []map[string]any{}
	truncated := false
	for _, entry := range dir {
		name := entry.Name()
		if !showHidden && strings.HasPrefix(name, ".") {
			continue
		}
		full := filepath.Join(path, name)
		if entry.Type()&fs.ModeSymlink != 0 {
			// Offer a link only when its target is an allowed directory.
			if full, err = resolveFolder(roots, full); err != nil {
				continue
			}
		} else if !entry.IsDir() {
			continue
		}
		if len(entries) == maxFolderEntries {
			truncated = true
			break
		}
		item := map[string]any{"name": name, "path": full, "projectId": nil}
		if id, ok := registered[full]; ok {
			item["projectId"] = id
		}
		entries = append(entries, item)
	}
	sort.SliceStable(entries, func(i, j int) bool {
		return strings.ToLower(entries[i]["name"].(string)) < strings.ToLower(entries[j]["name"].(string))
	})
	var parent, projectID any
	if up := filepath.Dir(path); up != path {
		if _, _, ok := containingRoot(roots, up); ok {
			parent = up
		}
	}
	if id, ok := registered[path]; ok {
		projectID = id
	}
	writeDashboardJSON(w, map[string]any{"path": path, "parent": parent, "projectId": projectID, "roots": roots, "entries": entries, "truncated": truncated})
}

// serveProjectCreate handles POST /api/projects {root, name, create}. With
// create, root is the parent directory and name the project folder, which is
// made when missing. Without create, root is an existing project folder.
func serveProjectCreate(w http.ResponseWriter, r *http.Request, db *sql.DB) {
	var input struct {
		Root   string `json:"root"`
		Name   string `json:"name"`
		Create bool   `json:"create"`
	}
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10))
	if err := decoder.Decode(&input); err != nil || decoder.Decode(&struct{}{}) != io.EOF {
		writeDashboardError(w, http.StatusBadRequest, "Body JSON tidak valid")
		return
	}
	input.Name = strings.TrimSpace(input.Name)
	if input.Root == "" {
		writeDashboardError(w, http.StatusBadRequest, "Folder proyek wajib dipilih")
		return
	}
	if input.Create && !validFolderName(input.Name) {
		writeDashboardError(w, http.StatusBadRequest, "Nama folder tidak valid")
		return
	}
	roots := projectRoots()
	path, err := resolveFolder(roots, input.Root)
	if err != nil {
		writeFolderError(w, err)
		return
	}

	projectCreateMu.Lock()
	defer projectCreateMu.Unlock()

	created := false
	var anchor *os.Root
	var rel string
	if input.Create {
		allowed, parentRel, _ := containingRoot(roots, path)
		if anchor, err = os.OpenRoot(allowed); err != nil {
			writeFolderError(w, err)
			return
		}
		defer anchor.Close()
		rel = filepath.Join(parentRel, input.Name)
		switch err = anchor.Mkdir(rel, 0o755); {
		case err == nil:
			created = true
		case errors.Is(err, fs.ErrExist):
			info, statErr := anchor.Lstat(rel)
			if statErr != nil || !info.IsDir() {
				writeDashboardError(w, http.StatusConflict, "Nama sudah dipakai file atau symlink")
				return
			}
		case errors.Is(err, fs.ErrPermission):
			writeDashboardError(w, http.StatusForbidden, "Tidak punya izin membuat folder di lokasi ini")
			return
		default:
			writeFolderError(w, err)
			return
		}
		path = filepath.Join(path, input.Name)
	}
	// Do not leave an empty folder behind when registration fails.
	committed := false
	defer func() {
		if created && !committed {
			_ = anchor.Remove(rel)
		}
	}()

	var existingID, existingName string
	err = db.QueryRowContext(r.Context(), "SELECT id,name FROM projects WHERE root=? ORDER BY created_at LIMIT 1", path).Scan(&existingID, &existingName)
	if err == nil {
		writeDashboardError(w, http.StatusConflict, "Folder ini sudah terdaftar sebagai proyek "+existingName+".")
		return
	}
	if !errors.Is(err, sql.ErrNoRows) {
		writeFolderError(w, err)
		return
	}
	name := input.Name
	if name == "" {
		name = filepath.Base(path)
	}
	if runes := []rune(name); len(runes) > 120 {
		name = string(runes[:120])
	}
	agent := strings.TrimSpace(r.Header.Get("X-Toolsmith-Actor"))
	if agent == "" {
		agent = "Console"
	}
	if runes := []rune(agent); len(runes) > 120 {
		agent = string(runes[:120])
	}
	id, now := uuid.NewString(), time.Now().UTC().Format(time.RFC3339Nano)
	if _, err = db.ExecContext(r.Context(), "INSERT INTO projects(id,name,root,summary,last_agent,last_active_at,created_at,updated_at) VALUES(?,?,?,'',?,?,?,?)", id, name, path, agent, now, now, now); err != nil {
		writeFolderError(w, err)
		return
	}
	committed = true

	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusCreated)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"project":       map[string]any{"id": id, "name": name, "root": path, "summary": "", "summaryUpdatedBy": nil, "summaryUpdatedAt": nil, "lastAgent": agent, "lastActiveAt": now, "createdAt": now, "updatedAt": now, "openTodos": 0, "notes": 0},
		"createdFolder": created,
	})
}
