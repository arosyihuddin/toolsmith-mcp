package mcp

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/arosyihuddin/toolsmith-mcp/backend-go/internal/events"
	"github.com/arosyihuddin/toolsmith-mcp/backend-go/internal/managedprocess"
	"github.com/arosyihuddin/toolsmith-mcp/backend-go/internal/processutil"
	"github.com/arosyihuddin/toolsmith-mcp/backend-go/internal/securefs"
	"github.com/google/uuid"
	"io"
	"io/fs"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"
)

func agentToolDefinitions() []Tool {
	return []Tool{
		newTool("project_memory", "Search, add or edit this project’s decisions and knowledge.", map[string]ToolField{"path": {Type: "string"}, "query": {Type: "string"}, "kind": {Type: "string", Enum: []string{"decision", "knowledge"}}, "id": {Type: "string", Pattern: `^[0-9a-fA-F-]{36}$`}, "revision": {Type: "string", Pattern: `^[0-9a-fA-F-]{36}$`}, "title": {Type: "string", MinLength: intPtr(1), MaxLength: intPtr(200), Pattern: `^[^\n]+$`}, "text": {Type: "string", Nullable: true, MaxLength: intPtr(7600)}, "status": {Type: "string", Enum: []string{"active", "stale", "superseded"}}, "supersededBy": {Type: "string", Pattern: `^[0-9a-fA-F-]{36}$`}}),
		newTool("skill_list", "List the skills available for this project: reusable SKILL.md instructions installed in Toolsmith.", map[string]ToolField{"path": {Type: "string"}}),
		newTool("skill_load", "Load a skill's SKILL.md instructions and file list, or one file inside the skill.", map[string]ToolField{"name": {Type: "string", Required: true, MinLength: intPtr(1), MaxLength: intPtr(64)}, "file": {Type: "string", MaxLength: intPtr(500)}, "path": {Type: "string"}}),
		newTool("glob", "Find files matching a glob pattern such as src/**/*.go.", map[string]ToolField{"pattern": {Type: "string", Required: true, MinLength: intPtr(1)}, "path": {Type: "string"}, "include_hidden": {Type: "boolean", Default: false}, "max_results": {Type: "integer", Minimum: intPtr(1), Maximum: intPtr(1000), Default: 200}}),
		newTool("eval", "Execute JavaScript or Python in a child process. Arbitrary code execution is permission-gated.", map[string]ToolField{"code": {Type: "string", Required: true, MinLength: intPtr(1)}, "language": {Type: "string", Enum: []string{"javascript", "python"}, Default: "javascript"}, "timeout_ms": {Type: "integer", Minimum: intPtr(100), Maximum: intPtr(30000), Default: 10000}}),
		newTool("context_notes", "Read or replace notes scoped to the current MCP session.", map[string]ToolField{"action": {Type: "string", Required: true, Enum: []string{"read", "replace", "append"}}, "text": {Type: "string"}}),
		newTool("todo", "Manage a persistent task list scoped to the current MCP session.", map[string]ToolField{"action": {Type: "string", Required: true, Enum: []string{"list", "add", "update", "remove", "clear"}}, "id": {Type: "string"}, "title": {Type: "string"}, "status": {Type: "string", Enum: []string{"pending", "in_progress", "completed"}}}),
		newTool("wait", "Wait for a bounded duration; managed background-job polling is not supported.", map[string]ToolField{"duration_ms": {Type: "integer", Minimum: intPtr(0), Maximum: intPtr(30000), Default: 1000}, "process_id": {Type: "integer", Minimum: intPtr(1)}}),
		newTool("ast_grep", "Search source code using the bundled ast-grep structural engine.", map[string]ToolField{"pattern": {Type: "string", Required: true, MinLength: intPtr(1)}, "path": {Type: "string"}, "language": {Type: "string"}, "max_results": {Type: "integer", Minimum: intPtr(1), Maximum: intPtr(500), Default: 100}}),
		newTool("ast_edit", "Apply bundled ast-grep structural rewrites to workspace files; dry_run defaults to true.", map[string]ToolField{"pattern": {Type: "string", Required: true, MinLength: intPtr(1)}, "rewrite": {Type: "string", Required: true, MinLength: intPtr(1)}, "path": {Type: "string"}, "language": {Type: "string"}, "dry_run": {Type: "boolean", Default: true}}),
		newTool("github", "Use the bundled GitHub CLI for repository, issue, pull request, search and workflow operations. Run auth_status, then gh auth login once if needed.", map[string]ToolField{"operation": {Type: "string", Required: true, Enum: []string{"repo_view", "issue_list", "pr_list", "pr_view", "pr_diff", "search_repos", "search_issues", "search_prs", "search_code", "workflow_runs", "auth_status"}}, "repo": {Type: "string"}, "query": {Type: "string"}, "number": {Type: "integer", Minimum: intPtr(1)}, "limit": {Type: "integer", Minimum: intPtr(1), Maximum: intPtr(50), Default: 10}}),
		newTool("tunnel_list", "List Cloudflare Quick Tunnels managed by Toolsmith.", map[string]ToolField{}),
		newTool("tunnel_start", "Start a Cloudflare Quick Tunnel to a loopback HTTP(S) service.", map[string]ToolField{"target": {Type: "string", Required: true, MinLength: intPtr(1), MaxLength: intPtr(2048)}}),
		newTool("tunnel_stop", "Stop a managed Cloudflare Quick Tunnel by ID.", map[string]ToolField{"id": {Type: "string", Required: true, MinLength: intPtr(1)}}),
		newTool("tunnel_status", "Get the current state and recent logs for a managed Cloudflare Quick Tunnel.", map[string]ToolField{"id": {Type: "string", Required: true, MinLength: intPtr(1)}}),
		newTool("sudo_exec", "Run one root command directly without a shell, subject to configured root-command rules and permission policy.", map[string]ToolField{"command": {Type: "string", Required: true, MinLength: intPtr(1), MaxLength: intPtr(256), Pattern: "^[a-zA-Z0-9_.+-]+$"}, "args": {Type: "array", Required: true, ItemsType: "string", ItemsMaxLength: intPtr(256), MaxItems: intPtr(32)}}),
	}
}

func registerAgentTools(r *Registry, c ToolConfig) error {
	for _, tool := range agentToolDefinitions() {
		name := tool.Name
		switch name {
		case "skill_list", "skill_load":
			tool.Risk = "low"
		case "glob", "wait", "tunnel_list", "tunnel_status", "ast_grep":
			tool.Risk = "low"
		case "sudo_exec", "eval", "tunnel_start", "tunnel_stop":
			tool.Risk = "high"
		case "github":
			tool.Risk = "low"
		case "ast_edit":
			tool.Risk = "medium"
		default:
			tool.Risk = "medium"
		}
		handler := func(ctx context.Context, args map[string]any) (any, error) { return agentTool(ctx, c, name, args) }
		if err := r.Register(tool, handler); err != nil {
			return err
		}
	}
	return nil
}

func sessionID(ctx context.Context) string {
	v, _ := ctx.Value(sessionContextKey{}).(string)
	if v == "" {
		return "default"
	}
	return v
}

type sessionContextKey struct{}

func sessionStatePath(c ToolConfig, kind, session string) string {
	sum := sha256.Sum256([]byte(session))
	return filepath.Join(c.Workspace, ".toolsmith", kind+"-"+hex.EncodeToString(sum[:12])+".json")
}
func readJSONFile(path string, target any) error {
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	return json.Unmarshal(data, target)
}
func writeJSONFile(path string, value any) error {
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	data, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, append(data, '\n'), 0600)
}
func safeWorkspacePath(c ToolConfig, input string) (string, error) {
	if input == "" {
		input = "."
	}
	if strings.HasPrefix(input, "~") {
		return "", fmt.Errorf("home-relative paths are not supported here")
	}
	root, err := filepath.Abs(c.Workspace)
	if err != nil {
		return "", err
	}
	target := input
	if !filepath.IsAbs(target) {
		target = filepath.Join(root, target)
	}
	target, err = filepath.Abs(target)
	if err != nil {
		return "", err
	}
	rel, err := filepath.Rel(root, target)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("path escapes the configured workspace")
	}
	return target, nil
}
func agentTool(ctx context.Context, c ToolConfig, name string, a map[string]any) (any, error) {
	switch name {
	case "skill_list", "skill_load":
		return skillTool(ctx, c, name, a)
	case "project_memory":
		return projectMemoryTool(ctx, c, a)
	case "glob":
		return globTool(ctx, c, a)
	case "eval":
		return evalTool(ctx, c, a)
	case "context_notes", "todo":
		return sessionTool(ctx, c, name, a)
	case "wait":
		ms, e := intArg(a, "duration_ms", 1000, 0, 30000)
		if e != nil {
			return nil, e
		}
		if _, ok := a["process_id"]; ok {
			return nil, fmt.Errorf("polling arbitrary process IDs is not supported; use a managed job handle")
		}
		timer := time.NewTimer(time.Duration(ms) * time.Millisecond)
		defer timer.Stop()
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-timer.C:
			return map[string]any{"waited_ms": ms}, nil
		}
	case "ast_grep", "ast_edit":
		return astTool(ctx, c, name, a)
	case "github":
		return githubTool(ctx, c, a)
	case "sudo_exec":
		return sudoTool(ctx, c, a)
	case "tunnel_list", "tunnel_start", "tunnel_stop", "tunnel_status":
		return tunnelTool(ctx, c, name, a)
	}
	return nil, fmt.Errorf("unsupported agent tool %s", name)
}

func skillTool(ctx context.Context, c ToolConfig, name string, a map[string]any) (any, error) {
	if c.DB == nil {
		return nil, fmt.Errorf("skill storage unavailable")
	}
	path, _ := a["path"].(string)
	projectPath := c.Workspace
	if path != "" {
		var err error
		projectPath, err = resolvePath(path, c.Workspace)
		if err != nil {
			return nil, err
		}
	}
	projectID, projectName, err := ensureProject(ctx, c.DB, projectPath, internalAgentID)
	if err != nil {
		return nil, err
	}
	root := os.Getenv("TOOLSMITH_DATA_DIR")
	if root == "" {
		root = filepath.Join(os.TempDir(), "toolsmith")
	}
	root = filepath.Join(root, "skills")
	if name == "skill_list" {
		rows, err := c.DB.QueryContext(ctx, `SELECT s.name,s.description,s.has_scripts FROM skills s LEFT JOIN project_skills ps ON ps.skill_name=s.name AND ps.project_id=? WHERE s.enabled_by_default=1 AND (ps.enabled IS NULL OR ps.enabled=1) ORDER BY s.name`, projectID)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		items := []map[string]any{}
		for rows.Next() {
			var n, d string
			var scripts int
			if err := rows.Scan(&n, &d, &scripts); err != nil {
				return nil, err
			}
			items = append(items, map[string]any{"name": n, "description": d, "hasScripts": scripts != 0})
		}
		return map[string]any{"project": projectName, "skills": items}, rows.Err()
	}
	skill, _ := a["name"].(string)
	var desc string
	var enabled int
	err = c.DB.QueryRowContext(ctx, `SELECT s.description,COALESCE(ps.enabled,s.enabled_by_default) FROM skills s LEFT JOIN project_skills ps ON ps.skill_name=s.name AND ps.project_id=? WHERE s.name=?`, projectID, skill).Scan(&desc, &enabled)
	if err != nil {
		return nil, fmt.Errorf("skill %q not found; use skill_list", skill)
	}
	if enabled == 0 {
		return nil, fmt.Errorf("skill %q is disabled for this project", skill)
	}
	rel, _ := a["file"].(string)
	if rel == "" {
		rel = "SKILL.md"
	}
	if filepath.IsAbs(rel) || strings.Contains(filepath.ToSlash(rel), "../") {
		return nil, fmt.Errorf("skill file path escapes the skill directory")
	}
	target := filepath.Join(root, skill, filepath.Clean(rel))
	base := filepath.Join(root, skill)
	abs, _ := filepath.Abs(target)
	baseAbs, _ := filepath.Abs(base)
	if abs != baseAbs && !strings.HasPrefix(abs, baseAbs+string(filepath.Separator)) {
		return nil, fmt.Errorf("skill file path escapes the skill directory")
	}
	realBase, baseErr := filepath.EvalSymlinks(base)
	realTarget, targetErr := filepath.EvalSymlinks(abs)
	if baseErr != nil || targetErr != nil {
		return nil, fmt.Errorf("skill file path is unavailable")
	}
	if realTarget != realBase && !strings.HasPrefix(realTarget, realBase+string(filepath.Separator)) {
		return nil, fmt.Errorf("skill file path escapes the skill directory")
	}
	info, err := os.Lstat(abs)
	if err != nil {
		return nil, err
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		return nil, fmt.Errorf("skill file is not a regular file")
	}
	data, err := os.ReadFile(abs)
	if err != nil {
		return nil, err
	}
	if len(data) > 256*1024 {
		return nil, fmt.Errorf("skill file exceeds 256 KiB")
	}
	if rel != "SKILL.md" {
		return map[string]any{"skill": skill, "file": map[string]any{"path": rel, "content": string(data)}}, nil
	}
	entries := []map[string]any{}
	_ = filepath.WalkDir(base, func(p string, d fs.DirEntry, e error) error {
		if e != nil {
			return nil
		}
		if d.IsDir() {
			return nil
		}
		if d.Type()&os.ModeSymlink != 0 {
			return nil
		}
		r, _ := filepath.Rel(base, p)
		if r == "SKILL.md" {
			return nil
		}
		st, _ := d.Info()
		entries = append(entries, map[string]any{"path": filepath.ToSlash(r), "size": st.Size(), "script": regexp.MustCompile(`(?i)\.(sh|bash|zsh|py|js|mjs|cjs|ts|rb|pl|ps1|bat|cmd|php|lua)$`).MatchString(r)})
		return nil
	})
	return map[string]any{"skill": skill, "description": desc, "dir": base, "instructions": string(data), "files": entries}, nil
}
func globTool(ctx context.Context, c ToolConfig, a map[string]any) (any, error) {
	pattern, _ := a["pattern"].(string)
	path, _ := a["path"].(string)
	root, err := safeWorkspacePath(c, path)
	if err != nil {
		return nil, err
	}
	hidden, _ := a["include_hidden"].(bool)
	limit, e := intArg(a, "max_results", 200, 1, 1000)
	if e != nil {
		return nil, e
	}
	matches := []string{}
	err = filepath.WalkDir(root, func(p string, d fs.DirEntry, e error) error {
		if e != nil {
			return nil
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		rel, _ := filepath.Rel(root, p)
		if rel == "." {
			return nil
		}
		if !hidden && strings.Contains(rel, string(filepath.Separator)+".") {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if !hidden && strings.HasPrefix(filepath.Base(rel), ".") {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		ok := globPatternMatch(pattern, filepath.ToSlash(rel))
		if !ok {
			ok = globPatternMatch(pattern, filepath.Base(rel))
		}
		if ok {
			matches = append(matches, filepath.ToSlash(rel))
			if len(matches) >= limit {
				return errStopWalk
			}
		}
		return nil
	})
	if err != nil && err != errStopWalk {
		return nil, err
	}
	return map[string]any{"pattern": pattern, "path": root, "matches": matches, "truncated": len(matches) >= limit}, nil
}

var errStopWalk = errors.New("stop walk")

func bunRuntimePath() (string, error) {
	if configured := strings.TrimSpace(os.Getenv("TOOLSMITH_BUN_PATH")); configured != "" {
		if info, err := os.Stat(configured); err == nil && info.Mode().IsRegular() {
			return configured, nil
		}
		return "", fmt.Errorf("configured Bun runtime is unavailable")
	}
	if runtime.GOOS != "android" {
		executable, err := os.Executable()
		if err == nil {
			name := "bun"
			if runtime.GOOS == "windows" {
				name += ".exe"
			}
			candidate := filepath.Join(filepath.Dir(executable), name)
			if info, statErr := os.Stat(candidate); statErr == nil && info.Mode().IsRegular() {
				return candidate, nil
			}
		}
	}
	// Termux owns Bun on Android; other platforms use this only for local
	// development, while packaged installs always ship a sibling Bun binary.
	if path, err := exec.LookPath("bun"); err == nil {
		return path, nil
	}
	return "", fmt.Errorf("Bun runtime is unavailable; install the Toolsmith release runtime")
}

func evalTool(ctx context.Context, c ToolConfig, a map[string]any) (any, error) {
	code, _ := a["code"].(string)
	lang, _ := a["language"].(string)
	if lang == "" {
		lang = "javascript"
	}
	ms, e := intArg(a, "timeout_ms", 10000, 100, 30000)
	if e != nil {
		return nil, e
	}
	runCtx, cancel := context.WithTimeout(ctx, time.Duration(ms)*time.Millisecond)
	defer cancel()
	var cmd *exec.Cmd
	if lang == "python" {
		cmd = exec.Command("python3", "-c", code)
	} else {
		runtimePath, err := bunRuntimePath()
		if err != nil {
			return nil, err
		}
		cmd = exec.Command(runtimePath, "-e", code)
	}
	commandName, args := cmd.Path, cmd.Args[1:]
	scoped := processutil.InScope(commandName, args, "Agent code", os.Environ())
	cmd = exec.Command(scoped.Command, scoped.Args...)
	cmd.Dir = c.Workspace
	cmd.Env = scoped.Env
	processutil.ConfigureGroup(cmd)
	out, stderr := &cappedBuffer{limit: 1_000_000}, &cappedBuffer{limit: 20_000}
	cmd.Stdout = out
	cmd.Stderr = stderr
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	managed := managedprocess.Register(c.Bus, cmd.Process.Pid, "eval", "Code execution", c.Workspace)
	done := make(chan error, 1)
	go func() { err := cmd.Wait(); managed.Finish(err); done <- err }()
	var err error
	select {
	case err = <-done:
	case <-runCtx.Done():
		processutil.TerminateGroup(cmd.Process.Pid)
		err = <-done
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, fmt.Errorf("code execution timed out after %dms", ms)
	}
	codeNum := 0
	if err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			codeNum = exit.ExitCode()
		} else {
			return nil, err
		}
	}
	return map[string]any{"language": lang, "exit_code": codeNum, "stdout": out.String(), "stderr": stderr.String()}, nil
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}
func sessionTool(ctx context.Context, c ToolConfig, name string, a map[string]any) (any, error) {
	session := sessionID(ctx)
	if name == "context_notes" {
		path := sessionStatePath(c, "context-notes", session)
		var state struct {
			Text      string `json:"text"`
			UpdatedAt string `json:"updated_at"`
		}
		if err := readJSONFile(path, &state); err != nil {
			return nil, err
		}
		action, _ := a["action"].(string)
		if action == "read" {
			return state, nil
		}
		text, ok := a["text"].(string)
		if !ok {
			return nil, fmt.Errorf("'text' is required for replace/append")
		}
		if action == "replace" {
			state.Text = text
		} else {
			if state.Text == "" {
				state.Text = text
			} else if text != "" {
				state.Text = strings.TrimRight(state.Text, "\n") + "\n" + text
			}
		}
		if len(state.Text) > 16384 {
			return nil, fmt.Errorf("context notes exceed the 16 KiB limit")
		}
		state.UpdatedAt = time.Now().UTC().Format(time.RFC3339Nano)
		if err := writeJSONFile(path, state); err != nil {
			return nil, err
		}
		return map[string]any{"text": state.Text, "updated_at": state.UpdatedAt, "path": path}, nil
	}
	path := sessionStatePath(c, "todo", session)
	items := []map[string]any{}
	if err := readJSONFile(path, &items); err != nil {
		return nil, err
	}
	action, _ := a["action"].(string)
	if action == "list" {
		return map[string]any{"items": items}, nil
	}
	if action == "clear" {
		if err := writeJSONFile(path, items[:0]); err != nil {
			return nil, err
		}
		return map[string]any{"items": []any{}}, nil
	}
	id, _ := a["id"].(string)
	title, _ := a["title"].(string)
	status, _ := a["status"].(string)
	now := time.Now().UTC().Format(time.RFC3339Nano)
	if action == "add" {
		if strings.TrimSpace(title) == "" {
			return nil, fmt.Errorf("'title' is required")
		}
		item := map[string]any{"id": newID(), "title": truncate(strings.TrimSpace(title), 500), "status": status, "created_at": now, "updated_at": now}
		if status == "" {
			item["status"] = "pending"
		}
		items = append(items, item)
		if err := writeJSONFile(path, items); err != nil {
			return nil, err
		}
		return map[string]any{"item": item, "items": items}, nil
	}
	idx := -1
	for i, item := range items {
		if item["id"] == id {
			idx = i
			break
		}
	}
	if idx < 0 {
		return nil, fmt.Errorf("todo item not found")
	}
	if action == "remove" {
		items = append(items[:idx], items[idx+1:]...)
	} else {
		if title != "" {
			items[idx]["title"] = truncate(strings.TrimSpace(title), 500)
		}
		if status != "" {
			items[idx]["status"] = status
		}
		items[idx]["updated_at"] = now
	}
	if err := writeJSONFile(path, items); err != nil {
		return nil, err
	}
	return map[string]any{"items": items}, nil
}

var astLanguageByExtension = map[string]string{".ts": "ts", ".tsx": "tsx", ".js": "javascript", ".jsx": "javascript", ".mjs": "javascript", ".cjs": "javascript", ".py": "python", ".rs": "rust", ".go": "go", ".java": "java", ".kt": "kotlin", ".kts": "kotlin", ".c": "c", ".h": "c", ".cc": "cpp", ".cpp": "cpp", ".cxx": "cpp", ".hpp": "cpp", ".cs": "csharp", ".css": "css", ".scss": "scss", ".html": "html", ".htm": "html", ".json": "json", ".yaml": "yaml", ".yml": "yaml", ".sh": "bash", ".bash": "bash", ".rb": "ruby", ".php": "php", ".swift": "swift", ".scala": "scala", ".lua": "lua", ".dart": "dart", ".ex": "elixir", ".exs": "elixir", ".md": "markdown", ".toml": "toml", ".vue": "html", ".svelte": "html", ".xml": "xml", ".sql": "sql", ".proto": "proto", ".hcl": "hcl", ".tf": "hcl", ".graphql": "graphql", ".gql": "graphql", ".mts": "ts", ".cts": "ts"}

func resolveToolBinary(c ToolConfig, name string) (string, error) {
	if runtime.GOOS == "windows" && !strings.HasSuffix(strings.ToLower(name), ".exe") {
		name += ".exe"
	}
	candidates := []string{}
	if c.BinaryDir != "" {
		candidates = append(candidates, filepath.Join(c.BinaryDir, name))
	}
	if dir := strings.TrimSpace(os.Getenv("TOOLSMITH_BIN_DIR")); dir != "" {
		candidates = append(candidates, filepath.Join(dir, name))
	}
	if executable, err := os.Executable(); err == nil {
		candidates = append(candidates, filepath.Join(filepath.Dir(executable), name))
	}
	for _, candidate := range candidates {
		if info, err := os.Stat(candidate); err == nil && info.Mode().IsRegular() && (runtime.GOOS == "windows" || info.Mode()&0o111 != 0) {
			return candidate, nil
		}
	}
	if path, err := exec.LookPath(name); err == nil {
		return path, nil
	}
	return "", fmt.Errorf("%s binary is unavailable; reinstall Toolsmith or set TOOLSMITH_BIN_DIR", name)
}

func runAstGrep(ctx context.Context, binary string, source []byte, args []string) ([]any, string, error) {
	runCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	cmd := exec.CommandContext(runCtx, binary, args...)
	cmd.Stdin = strings.NewReader(string(source))
	out, stderr := &cappedBuffer{limit: 1_000_000}, &cappedBuffer{limit: 4_000}
	cmd.Stdout = out
	cmd.Stderr = stderr
	runErr := cmd.Run()
	if runCtx.Err() == context.DeadlineExceeded {
		return nil, stderr.String(), fmt.Errorf("ast-grep timed out after 15 seconds")
	}
	if ctx.Err() != nil {
		return nil, stderr.String(), ctx.Err()
	}
	if out.truncated {
		return nil, stderr.String(), fmt.Errorf("ast-grep output exceeded 1 MiB; narrow the pattern or path")
	}
	var matches []any
	if err := json.Unmarshal(out.Bytes(), &matches); err != nil {
		var exit *exec.ExitError
		if errors.As(runErr, &exit) && exit.ExitCode() == 1 && len(strings.TrimSpace(out.String())) == 0 {
			return []any{}, stderr.String(), nil
		}
		return nil, stderr.String(), fmt.Errorf("ast-grep returned invalid JSON: %s", truncate(out.String(), 1000))
	}
	if runErr != nil {
		var exit *exec.ExitError
		if errors.As(runErr, &exit) && exit.ExitCode() == 1 && len(matches) == 0 {
			return matches, stderr.String(), nil
		}
		return nil, stderr.String(), fmt.Errorf("ast-grep failed: %s", truncate(stderr.String(), 2000))
	}
	return matches, stderr.String(), nil
}
func astTool(ctx context.Context, c ToolConfig, name string, a map[string]any) (any, error) {
	binary, err := resolveToolBinary(c, "ast-grep")
	if err != nil && runtime.GOOS == "android" {
		return nil, fmt.Errorf("ast-grep is not currently published in the official Termux main repository; install the Termux ast-grep package when it becomes available")
	}
	if err != nil {
		return nil, fmt.Errorf("ast-grep runtime unavailable: %w", err)
	}
	path, _ := a["path"].(string)
	root, err := safeWorkspacePath(c, path)
	if err != nil {
		return nil, err
	}
	pattern, _ := a["pattern"].(string)
	language, _ := a["language"].(string)
	dry := true
	if configured, ok := a["dry_run"].(bool); ok {
		dry = configured
	}
	limit := 500
	if name == "ast_edit" {
		limit = 5000
	}
	files, _, err := securefs.Find(ctx, root, securefs.FindOptions{Type: "file", Hidden: false, MaxResults: limit})
	if err != nil {
		return nil, err
	}
	matches := []any{}
	stderrSet := map[string]bool{}
	applied := 0
	for _, file := range files {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		fileLanguage := language
		if fileLanguage == "" {
			fileLanguage = astLanguageByExtension[strings.ToLower(filepath.Ext(file))]
		}
		if fileLanguage == "" {
			continue
		}
		source, err := securefs.ReadFile(file)
		if err != nil {
			continue
		}
		if len(source) > 10*1024*1024 {
			return nil, fmt.Errorf("source file exceeds 10 MiB: %s", file)
		}
		args := []string{"run", "--pattern", pattern, "--lang", fileLanguage, "--stdin", "--json=compact", "--color", "never"}
		if name == "ast_edit" {
			rewrite, _ := a["rewrite"].(string)
			args = append(args, "--rewrite", rewrite)
		}
		found, stderr, err := runAstGrep(ctx, binary, source, args)
		if err != nil {
			return nil, err
		}
		if strings.TrimSpace(stderr) != "" {
			stderrSet[strings.TrimSpace(stderr)] = true
		}
		if len(found) == 0 {
			continue
		}
		rel, _ := filepath.Rel(c.Workspace, file)
		for _, item := range found {
			if record, ok := item.(map[string]any); ok {
				record["file"] = filepath.ToSlash(rel)
			}
			matches = append(matches, item)
		}
		if name == "ast_grep" && len(matches) >= limit {
			break
		}
		if name != "ast_edit" || dry {
			continue
		}
		type replacement struct {
			start, end int
			value      []byte
		}
		replacements := make([]replacement, 0, len(found))
		for _, item := range found {
			record, ok := item.(map[string]any)
			if !ok {
				return nil, fmt.Errorf("ast-grep returned an invalid replacement record")
			}
			value, ok := record["replacement"].(string)
			offsets, offsetOK := record["replacementOffsets"].(map[string]any)
			if !ok || !offsetOK {
				return nil, fmt.Errorf("ast-grep returned invalid replacement offsets")
			}
			startFloat, startOK := offsets["start"].(float64)
			endFloat, endOK := offsets["end"].(float64)
			if !startOK || !endOK || startFloat != float64(int(startFloat)) || endFloat != float64(int(endFloat)) {
				return nil, fmt.Errorf("ast-grep returned invalid replacement offsets")
			}
			start, end := int(startFloat), int(endFloat)
			if start < 0 || end < start || end > len(source) {
				return nil, fmt.Errorf("ast-grep returned replacement offsets outside source file")
			}
			replacements = append(replacements, replacement{start: start, end: end, value: []byte(value)})
		}
		sort.Slice(replacements, func(i, j int) bool { return replacements[i].start > replacements[j].start })
		updated := append([]byte{}, source...)
		for _, rep := range replacements {
			next := make([]byte, 0, len(updated)-(rep.end-rep.start)+len(rep.value))
			next = append(next, updated[:rep.start]...)
			next = append(next, rep.value...)
			next = append(next, updated[rep.end:]...)
			updated = next
		}
		if !bytes.Equal(updated, source) {
			if err := securefs.WriteFileAtomic(file, updated); err != nil {
				return nil, err
			}
			applied += len(replacements)
		}
	}
	stderrParts := []string{}
	for part := range stderrSet {
		stderrParts = append(stderrParts, part)
	}
	sort.Strings(stderrParts)
	stderr := strings.Join(stderrParts, "\n")
	if name == "ast_grep" {
		if len(matches) > limit {
			matches = matches[:limit]
		}
		return map[string]any{"pattern": pattern, "matches": matches, "truncated": len(matches) >= limit, "stderr": stderr}, nil
	}
	if dry && len(matches) == 0 {
		return nil, fmt.Errorf("ast-grep found no matches")
	}
	if !dry && applied == 0 {
		return nil, fmt.Errorf("ast-grep found no applicable rewrites")
	}
	output := ""
	if dry {
		encoded, _ := json.Marshal(matches)
		output = string(encoded)
	} else {
		stderr = strings.TrimSpace(stderr + fmt.Sprintf("\nApplied %d changes", applied))
	}
	note := "Review the diff and run tests after rewriting."
	if dry {
		note = "Preview only; no file changes were requested."
	}
	return map[string]any{"dry_run": dry, "output": output, "stderr": stderr, "note": note}, nil
}
func githubTool(ctx context.Context, c ToolConfig, a map[string]any) (any, error) {
	gh, err := resolveToolBinary(c, "gh")
	if err != nil {
		return nil, fmt.Errorf("GitHub CLI is unavailable: reinstall Toolsmith to restore its bundled gh runtime")
	}
	operation, _ := a["operation"].(string)
	repo, _ := a["repo"].(string)
	query, _ := a["query"].(string)
	limit, _ := intArg(a, "limit", 10, 1, 50)
	number, _ := intArg(a, "number", 0, 1, 0)
	args := []string{}
	target := []string{}
	if repo != "" {
		target = []string{"-R", repo}
	}
	jsonArgs := func(fields string) []string { return []string{"--json", fields} }
	switch operation {
	case "auth_status":
		args = []string{"auth", "status"}
	case "repo_view":
		args = append([]string{"repo", "view"}, target...)
		args = append(args, jsonArgs("name,description,url,defaultBranchRef,visibility")...)
	case "issue_list":
		args = append([]string{"issue", "list"}, target...)
		args = append(args, "--limit", fmt.Sprint(limit))
		args = append(args, jsonArgs("number,title,state,url,labels")...)
	case "pr_list":
		args = append([]string{"pr", "list"}, target...)
		args = append(args, "--limit", fmt.Sprint(limit))
		args = append(args, jsonArgs("number,title,state,url,headRefName,baseRefName")...)
	case "pr_view":
		if number == 0 {
			return nil, fmt.Errorf("'number' is required")
		}
		args = append([]string{"pr", "view", fmt.Sprint(number)}, target...)
		args = append(args, jsonArgs("number,title,state,url,body,headRefName,baseRefName")...)
	case "pr_diff":
		if number == 0 {
			return nil, fmt.Errorf("'number' is required")
		}
		args = append([]string{"pr", "diff", fmt.Sprint(number)}, target...)
	case "search_repos", "search_issues", "search_prs", "search_code":
		if strings.TrimSpace(query) == "" {
			return nil, fmt.Errorf("'query' is required")
		}
		kind := strings.TrimPrefix(operation, "search_")
		args = []string{"search", kind, query, "--limit", fmt.Sprint(limit)}
		fields := map[string]string{"repos": "fullName,description,url,stargazersCount", "issues": "number,title,state,url,repository", "prs": "number,title,state,url,repository", "code": "path,repository,textMatches"}
		args = append(args, jsonArgs(fields[kind])...)
	case "workflow_runs":
		args = append([]string{"run", "list"}, target...)
		args = append(args, "--limit", fmt.Sprint(limit))
		args = append(args, jsonArgs("databaseId,name,status,conclusion,url,createdAt,headBranch")...)
	default:
		return nil, fmt.Errorf("unsupported github operation")
	}
	runCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	cmd := exec.CommandContext(runCtx, gh, args...)
	cmd.Dir = c.Workspace
	out, errOut := &cappedBuffer{limit: 100000}, &cappedBuffer{limit: 4000}
	cmd.Stdout = out
	cmd.Stderr = errOut
	runErr := cmd.Run()
	if errors.Is(runCtx.Err(), context.DeadlineExceeded) {
		return nil, fmt.Errorf("GitHub CLI timed out after 20 seconds")
	}
	if operation == "auth_status" {
		if runErr != nil {
			detail := strings.TrimSpace(errOut.String() + " " + out.String())
			lower := strings.ToLower(detail)
			if !strings.Contains(lower, "not logged") && !strings.Contains(lower, "not authenticated") && !strings.Contains(lower, "no authentication") {
				return nil, fmt.Errorf("GitHub authentication status check failed: %s", truncate(detail, 2000))
			}
			loginCommand := fmt.Sprintf("%q auth login", gh)
			return map[string]any{"operation": operation, "authenticated": false, "login_required": true, "login_command": loginCommand, "message": fmt.Sprintf("GitHub CLI is installed but no authenticated GitHub account is available. Run `%s` once in your terminal; Toolsmith will reuse the saved gh credentials.", loginCommand), "detail": truncate(detail, 2000)}, nil
		}
		return map[string]any{"operation": operation, "authenticated": true, "login_required": false, "output": out.String(), "stderr": errOut.String()}, nil
	}
	if runErr != nil {
		detail := strings.TrimSpace(errOut.String() + " " + out.String())
		lower := strings.ToLower(detail)
		if strings.Contains(lower, "not logged") || strings.Contains(lower, "authentication token") || strings.Contains(lower, "gh auth login") || strings.Contains(lower, "authentication required") {
			return nil, fmt.Errorf("GitHub authentication is required. Run %q auth login once in your terminal; Toolsmith reuses the saved credentials. Details: %s", gh, truncate(detail, 2000))
		}
		return nil, fmt.Errorf("GitHub CLI failed: %s", truncate(detail, 4000))
	}
	return map[string]any{"operation": operation, "output": out.String(), "stderr": errOut.String()}, nil
}
func sudoTool(ctx context.Context, c ToolConfig, a map[string]any) (any, error) {
	if c.DB == nil {
		return nil, fmt.Errorf("root command policy unavailable")
	}
	command, _ := a["command"].(string)
	args, err := stringArrayArg(a, "args")
	if err != nil {
		return nil, err
	}
	if !regexp.MustCompile(`^[a-zA-Z0-9_.+-]+$`).MatchString(command) || strings.Contains(command, "..") {
		return nil, fmt.Errorf("invalid command name")
	}
	var raw string
	if err = c.DB.QueryRowContext(ctx, `SELECT value FROM workspace_prefs WHERE key='root-command-config'`).Scan(&raw); err != nil {
		return nil, fmt.Errorf("root command configuration is not set")
	}
	var cfg struct {
		Rules []struct {
			Command string   `json:"command"`
			Args    []string `json:"args"`
			Enabled bool     `json:"enabled"`
		} `json:"rules"`
		EncryptedPassword string `json:"encryptedPassword"`
	}
	if json.Unmarshal([]byte(raw), &cfg) != nil {
		return nil, fmt.Errorf("invalid root command configuration")
	}
	matches := 0
	for _, rule := range cfg.Rules {
		if rule.Enabled && filepath.Base(rule.Command) == command && equalArgs(rule.Args, args) {
			matches++
		}
	}
	if matches > 1 {
		return nil, fmt.Errorf("root command rule is ambiguous")
	}
	if cfg.EncryptedPassword == "" {
		return nil, fmt.Errorf("sudo password has not been configured")
	}
	password, err := decryptUpstreamSecret(cfg.EncryptedPassword)
	if err != nil {
		return nil, err
	}
	blocked := map[string]bool{"bash": true, "sh": true, "dash": true, "zsh": true, "fish": true, "env": true, "python": true, "python2": true, "python3": true, "perl": true, "ruby": true, "node": true, "php": true, "busybox": true}
	if blocked[command] {
		return nil, fmt.Errorf("shells and interpreters are not allowed")
	}
	trusted := []string{"/usr/bin", "/usr/sbin", "/bin", "/sbin"}
	var executable string
	for _, dir := range trusted {
		candidate := filepath.Join(dir, command)
		resolved, e := filepath.EvalSymlinks(candidate)
		if e != nil {
			continue
		}
		parent, e := filepath.EvalSymlinks(filepath.Dir(resolved))
		if e != nil {
			continue
		}
		allowed := false
		for _, trustedDir := range trusted {
			if real, e := filepath.EvalSymlinks(trustedDir); e == nil && parent == real {
				allowed = true
			}
		}
		systemctlAlias := (command == "shutdown" || command == "reboot") && filepath.Base(resolved) == "systemctl"
		if allowed && (filepath.Base(resolved) == command || systemctlAlias) {
			if info, e := os.Stat(resolved); e == nil && info.Mode().IsRegular() && info.Mode()&0111 != 0 {
				if systemctlAlias {
					executable = candidate
				} else {
					executable = resolved
				}
				break
			}
		}
	}
	if executable == "" {
		return nil, fmt.Errorf("command not found in trusted system directories or not executable")
	}
	sudoArgs := append([]string{"-S", "-k", "-p", "", "--", executable}, args...)
	runCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	cmd := exec.Command("sudo", sudoArgs...)
	processutil.ConfigureGroup(cmd)
	cmd.Env = []string{"PATH=/usr/sbin:/usr/bin:/sbin:/bin", "LANG=C.UTF-8"}
	cmd.Stdin = strings.NewReader(password + "\n")
	out, errOut := &cappedBuffer{limit: 16_000}, &cappedBuffer{limit: 8_000}
	cmd.Stdout = out
	cmd.Stderr = errOut
	if err = cmd.Start(); err != nil {
		return nil, err
	}
	managed := managedprocess.Register(c.Bus, cmd.Process.Pid, "sudo", "Privileged command", "")
	done := make(chan error, 1)
	go func() { waitErr := cmd.Wait(); managed.Finish(waitErr); done <- waitErr }()
	select {
	case err = <-done:
	case <-runCtx.Done():
		processutil.TerminateGroup(cmd.Process.Pid)
		err = <-done
	}
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if errors.Is(runCtx.Err(), context.DeadlineExceeded) {
		return nil, fmt.Errorf("sudo command timed out after 30 seconds")
	}
	exitCode := 0
	if err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			exitCode = exit.ExitCode()
		} else {
			return nil, err
		}
	}
	return map[string]any{"exit_code": exitCode, "stdout": truncate(out.String(), 16000), "stderr": truncate(errOut.String(), 8000)}, nil
}
func equalArgs(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func validateLoopbackURL(input string) (string, error) {
	if len(input) > 2048 {
		return "", fmt.Errorf("target URL too long")
	}
	u, err := url.Parse(input)
	if err != nil || u.Host == "" {
		return "", fmt.Errorf("invalid target URL")
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return "", fmt.Errorf("only HTTP and HTTPS targets are supported")
	}
	host := strings.Trim(u.Hostname(), "[]")
	if host != "localhost" && host != "127.0.0.1" && host != "::1" {
		return "", fmt.Errorf("tunnel targets must use localhost, 127.0.0.1, or ::1")
	}
	if u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return "", fmt.Errorf("credentials, query strings and fragments are not allowed")
	}
	return u.String(), nil
}

type tunnelRecord struct {
	ID        string   `json:"id"`
	Target    string   `json:"target"`
	State     string   `json:"state"`
	CreatedAt string   `json:"createdAt"`
	UpdatedAt string   `json:"updatedAt"`
	PublicURL string   `json:"publicUrl,omitempty"`
	Error     string   `json:"error,omitempty"`
	Logs      []string `json:"logs"`
	cmd       *exec.Cmd
	managed   *managedprocess.Handle
	mu        sync.Mutex
}

var tunnelState = struct {
	sync.Mutex
	items map[string]*tunnelRecord
}{items: map[string]*tunnelRecord{}}

func tunnelSnapshot(t *tunnelRecord) map[string]any {
	t.mu.Lock()
	defer t.mu.Unlock()
	pid := 0
	if t.cmd != nil && t.cmd.Process != nil {
		pid = t.cmd.Process.Pid
	}
	return map[string]any{"id": t.ID, "pid": pid, "target": t.Target, "state": t.State, "createdAt": t.CreatedAt, "updatedAt": t.UpdatedAt, "publicUrl": t.PublicURL, "error": t.Error, "logs": append([]string{}, t.Logs...)}
}
func tunnelTool(ctx context.Context, c ToolConfig, name string, a map[string]any) (any, error) {
	tunnelState.Lock()
	defer tunnelState.Unlock()
	id, _ := a["id"].(string)
	switch name {
	case "tunnel_list":
		items := []map[string]any{}
		for _, t := range tunnelState.items {
			items = append(items, tunnelSnapshot(t))
		}
		return map[string]any{"tunnels": items}, nil
	case "tunnel_status":
		t := tunnelState.items[id]
		if t == nil {
			return nil, fmt.Errorf("tunnel not found")
		}
		return map[string]any{"tunnel": tunnelSnapshot(t)}, nil
	case "tunnel_stop":
		t := tunnelState.items[id]
		if t == nil {
			return nil, fmt.Errorf("tunnel not found")
		}
		if t.cmd != nil && t.cmd.Process != nil {
			t.State = "stopping"
			t.UpdatedAt = time.Now().UTC().Format(time.RFC3339Nano)
			if t.managed != nil {
				managedprocess.Stop(t.managed.ID())
			} else {
				_ = t.cmd.Process.Signal(os.Interrupt)
			}
		}
		return map[string]any{"tunnel": tunnelSnapshot(t)}, nil
	case "tunnel_start":
		target, _ := a["target"].(string)
		target, err := validateLoopbackURL(target)
		if err != nil {
			return nil, err
		}
		for _, t := range tunnelState.items {
			if t.Target == target && (t.State == "starting" || t.State == "running") {
				return map[string]any{"tunnel": tunnelSnapshot(t)}, nil
			}
		}
		binary, err := exec.LookPath("cloudflared")
		if err != nil {
			return nil, fmt.Errorf("cloudflared is not installed")
		}
		cmd := exec.CommandContext(context.Background(), binary, "tunnel", "--no-autoupdate", "--url", target)
		processutil.ConfigureGroup(cmd)
		stdout, err := cmd.StdoutPipe()
		if err != nil {
			return nil, err
		}
		stderr, err := cmd.StderrPipe()
		if err != nil {
			return nil, err
		}
		if err = cmd.Start(); err != nil {
			return nil, err
		}
		now := time.Now().UTC().Format(time.RFC3339Nano)
		t := &tunnelRecord{ID: newID(), Target: target, State: "starting", CreatedAt: now, UpdatedAt: now, Logs: []string{}, cmd: cmd}
		t.managed = managedprocess.RegisterWithID(c.Bus, t.ID, cmd.Process.Pid, "tunnel", "service", "cloudflared tunnel", c.Workspace)
		tunnelState.items[t.ID] = t
		go func() {
			scan := func(r io.Reader) {
				s := bufio.NewScanner(r)
				for s.Scan() {
					line := truncate(s.Text(), 2000)
					t.mu.Lock()
					t.Logs = append(t.Logs, line)
					if len(t.Logs) > 300 {
						t.Logs = t.Logs[len(t.Logs)-300:]
					}
					if m := regexp.MustCompile(`https://[-\w]+\.trycloudflare\.com`).FindString(line); m != "" {
						t.PublicURL = m
						t.State = "running"
					}
					t.UpdatedAt = time.Now().UTC().Format(time.RFC3339Nano)
					t.mu.Unlock()
				}
			}
			go scan(stdout)
			go scan(stderr)
			code := cmd.Wait()
			if t.managed != nil {
				t.managed.Finish(code)
			}
			t.mu.Lock()
			defer t.mu.Unlock()
			if t.State == "stopping" || code == nil {
				t.State = "stopped"
			} else {
				t.State = "error"
				t.Error = code.Error()
			}
			t.UpdatedAt = time.Now().UTC().Format(time.RFC3339Nano)
		}()
		return map[string]any{"tunnel": tunnelSnapshot(t)}, nil
	}
	return nil, fmt.Errorf("unsupported tunnel action")
}
func CloseTunnels() {
	tunnelState.Lock()
	defer tunnelState.Unlock()
	for _, t := range tunnelState.items {
		if t.managed != nil {
			managedprocess.Stop(t.managed.ID())
		} else if t.cmd != nil && t.cmd.Process != nil {
			_ = t.cmd.Process.Kill()
		}
	}
}

type memoryPartsGo struct {
	Title        string
	Status       string
	SupersededBy string
	Body         string
}

func parseMemoryGo(content string) memoryPartsGo {
	lines := strings.Split(strings.ReplaceAll(content, "\r\n", "\n"), "\n")
	out := memoryPartsGo{Status: "active"}
	index := 0
	if len(lines) > 0 && strings.HasPrefix(lines[0], "# ") {
		out.Title = strings.TrimSpace(strings.TrimPrefix(lines[0], "# "))
		index++
	}
	if index < len(lines) {
		match := regexp.MustCompile(`(?i)^status:\s*(active|stale|superseded)(?:\s+by\s+([0-9a-f-]{36}))?\s*$`).FindStringSubmatch(lines[index])
		if len(match) > 0 {
			out.Status = strings.ToLower(match[1])
			if len(match) > 2 {
				out.SupersededBy = strings.ToLower(match[2])
			}
			index++
		}
	}
	out.Body = strings.TrimSpace(strings.Join(lines[index:], "\n"))
	if out.Title == "" {
		out.Title = truncate(strings.Trim(strings.TrimLeft(out.Body, "#>*- `"), " \n"), 100)
		if out.Title == "" {
			out.Title = "Tanpa judul"
		}
	}
	if len(out.Title) > 200 {
		out.Title = out.Title[:200]
	}
	return out
}
func composeMemoryGo(parts memoryPartsGo) string {
	title := truncate(strings.Join(strings.Fields(parts.Title), " "), 200)
	status := ""
	if parts.Status != "" && parts.Status != "active" {
		status = "Status: " + parts.Status
		if parts.Status == "superseded" && parts.SupersededBy != "" {
			status += " by " + parts.SupersededBy
		}
		status += "\n"
	}
	return "# " + title + "\n" + status + "\n" + strings.TrimSpace(parts.Body)
}
func uuidString() string {
	return uuid.NewString()
}
func commitBrainMemory(ctx context.Context, db *sql.DB, bus *events.Bus, project, kind, id, expected string, content *string, author string) (string, error) {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return "", err
	}
	defer tx.Rollback()
	brain, origin, mode := "local", project, ""
	shared := false
	var linkBrain, replica, state, modeValue, categories string
	linkErr := tx.QueryRowContext(ctx, `SELECT brain,replica,state,mode,categories FROM brain_links WHERE project=?`, project).Scan(&linkBrain, &replica, &state, &modeValue, &categories)
	if linkErr == nil && state != "disconnecting" {
		var list []string
		_ = json.Unmarshal([]byte(categories), &list)
		for _, item := range list {
			if item == kind {
				shared = true
				break
			}
		}
	}
	if shared {
		brain = linkBrain
		origin = replica
		mode = modeValue
	}
	item := kind + ":" + id
	rows, err := tx.QueryContext(ctx, `SELECT e.revision FROM brain_events e WHERE e.project=? AND e.brain=? AND e.item=? AND NOT EXISTS (SELECT 1 FROM brain_events child,json_each(child.payload,'$.parents') p WHERE child.project=e.project AND child.brain=e.brain AND child.item=e.item AND p.value=e.revision)`, project, brain, item)
	if err != nil {
		return "", err
	}
	parents := []string{}
	for rows.Next() {
		var revision string
		if err := rows.Scan(&revision); err != nil {
			rows.Close()
			return "", err
		}
		parents = append(parents, revision)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return "", err
	}
	rows.Close()
	if len(parents) > 1 {
		return "", fmt.Errorf("memory has conflicting revisions; resolve the conflict before editing")
	}
	if expected == "" && len(parents) > 0 {
		return "", fmt.Errorf("memory entry already exists")
	}
	if expected != "" && (len(parents) != 1 || parents[0] != expected) {
		return "", fmt.Errorf("revision conflict; search again and use the latest revision")
	}
	revision := uuidString()
	at := projectNow()
	value := any(nil)
	if content != nil {
		value = map[string]any{"kind": kind, "text": *content}
	}
	payload, _ := json.Marshal(map[string]any{"revision": revision, "origin": origin, "author": author, "at": at, "parents": parents, "kind": kind, "id": id, "value": value})
	pending := 0
	if shared && mode == "replica" {
		pending = 1
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO brain_events(project,brain,item,revision,payload,pending) VALUES(?,?,?,?,?,?)`, project, brain, item, revision, string(payload), pending); err != nil {
		return "", err
	}
	if content == nil {
		_, err = tx.ExecContext(ctx, `DELETE FROM brain_memory WHERE project=? AND id=? AND kind=?`, project, id, kind)
	} else {
		parts := parseMemoryGo(*content)
		_, err = tx.ExecContext(ctx, `INSERT OR REPLACE INTO brain_memory(project,id,kind,content,revision,author,updated,title,status) VALUES(?,?,?,?,?,?,?,?,?)`, project, id, kind, *content, revision, author, at, parts.Title, parts.Status)
	}
	if err != nil {
		return "", err
	}
	if err = tx.Commit(); err != nil {
		return "", err
	}
	if bus != nil {
		bus.PublishBrain(events.BrainChange{Project: project, Brain: brain, Origin: origin, Source: "local"})
	}
	return revision, nil
}
func projectMemoryTool(ctx context.Context, c ToolConfig, a map[string]any) (any, error) {
	if c.DB == nil {
		return nil, fmt.Errorf("project memory storage unavailable")
	}
	path, _ := a["path"].(string)
	projectPath := c.Workspace
	if path != "" {
		var err error
		projectPath, err = resolvePath(path, c.Workspace)
		if err != nil {
			return nil, err
		}
	}
	project, _, err := ensureProject(ctx, c.DB, projectPath, internalAgentID)
	if err != nil {
		return nil, err
	}
	query, _ := a["query"].(string)
	id, _ := a["id"].(string)
	textValue, hasText := a["text"]
	title, _ := a["title"].(string)
	kind, _ := a["kind"].(string)
	status, _ := a["status"].(string)
	revision, _ := a["revision"].(string)
	superseded, _ := a["supersededBy"].(string)
	writing := hasText || id != "" && (title != "" || status != "" || superseded != "")
	if !writing {
		rows, err := c.DB.QueryContext(ctx, `SELECT id,kind,title,content,revision,author,updated,status FROM brain_memory WHERE project=? AND (?='' OR content LIKE '%'||?||'%' OR title LIKE '%'||?||'%') AND (?='' OR kind=?) ORDER BY status='active' DESC,updated DESC LIMIT 50`, project, query, query, query, kind, kind)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		items := []map[string]any{}
		for rows.Next() {
			var i, k, t, body, rev, author, updated, state string
			if err := rows.Scan(&i, &k, &t, &body, &rev, &author, &updated, &state); err != nil {
				return nil, err
			}
			parts := parseMemoryGo(body)
			items = append(items, map[string]any{"id": i, "kind": k, "title": t, "text": parts.Body, "revision": rev, "author": displayAgent(author), "updated": updated, "status": state})
		}
		return map[string]any{"items": items}, rows.Err()
	}
	if kind != "decision" && kind != "knowledge" {
		return nil, fmt.Errorf("kind must be decision or knowledge")
	}
	if id == "" {
		if strings.TrimSpace(title) == "" && hasText {
			if body, ok := textValue.(string); ok {
				title = parseMemoryGo(body).Title
			}
		}
		body, ok := textValue.(string)
		if !ok || strings.TrimSpace(body) == "" || len(body) > 7600 {
			return nil, fmt.Errorf("text is required and must not exceed 7600 characters")
		}
		parsedBody := parseMemoryGo(body)
		if strings.HasPrefix(strings.TrimSpace(body), "# ") {
			body = parsedBody.Body
			if title == "" {
				title = parsedBody.Title
			}
			if status == "" {
				status = parsedBody.Status
			}
			if superseded == "" {
				superseded = parsedBody.SupersededBy
			}
		}
		if title == "" {
			title = parseMemoryGo(body).Title
		}
		if len(title) > 200 || strings.Contains(title, "\n") {
			return nil, fmt.Errorf("title must be one line and at most 200 characters")
		}
		if status == "" {
			status = "active"
		}
		if status != "active" && status != "stale" && status != "superseded" {
			return nil, fmt.Errorf("invalid status")
		}
		if superseded != "" {
			var exists int
			if err := c.DB.QueryRowContext(ctx, `SELECT count(*) FROM brain_memory WHERE project=? AND id=?`, project, superseded).Scan(&exists); err != nil || exists == 0 {
				return nil, fmt.Errorf("superseded entry not found")
			}
			status = "superseded"
		}
		parts := memoryPartsGo{Title: title, Status: status, SupersededBy: superseded, Body: body}
		content := composeMemoryGo(parts)
		id = uuidString()
		next, err := commitBrainMemory(ctx, c.DB, c.Bus, project, kind, id, "", &content, internalAgentID)
		if err != nil {
			return nil, err
		}
		return map[string]any{"id": id, "kind": kind, "title": title, "status": status, "revision": next, "author": displayAgent(internalAgentID), "updated": projectNow()}, nil
	}
	if len(id) != 36 || len(revision) != 36 {
		return nil, fmt.Errorf("id and revision must be UUIDs")
	}
	var oldKind, oldContent string
	err = c.DB.QueryRowContext(ctx, `SELECT kind,content FROM brain_memory WHERE project=? AND id=?`, project, id).Scan(&oldKind, &oldContent)
	if err != nil {
		return nil, fmt.Errorf("memory entry not found")
	}
	if oldKind != kind {
		return nil, fmt.Errorf("memory kind does not match")
	}
	old := parseMemoryGo(oldContent)
	if textValue == nil && hasText {
		next, err := commitBrainMemory(ctx, c.DB, c.Bus, project, kind, id, revision, nil, internalAgentID)
		if err != nil {
			return nil, err
		}
		return map[string]any{"id": id, "revision": next, "deleted": true}, nil
	}
	body := old.Body
	if hasText {
		var ok bool
		body, ok = textValue.(string)
		if !ok {
			return nil, fmt.Errorf("text must be a string or null")
		}
		if strings.HasPrefix(strings.TrimSpace(body), "# ") {
			parsedBody := parseMemoryGo(body)
			body = parsedBody.Body
			if title == "" {
				title = parsedBody.Title
			}
			if status == "" {
				status = parsedBody.Status
			}
			if superseded == "" {
				superseded = parsedBody.SupersededBy
			}
		}
	}
	if len(body) > 7600 {
		return nil, fmt.Errorf("text exceeds 7600 characters")
	}
	if title == "" {
		title = old.Title
	}
	if status == "" {
		status = old.Status
	}
	if superseded == "" {
		superseded = old.SupersededBy
	}
	if status != "active" && status != "stale" && status != "superseded" {
		return nil, fmt.Errorf("invalid status")
	}
	if superseded != "" {
		if superseded == id {
			return nil, fmt.Errorf("entry cannot supersede itself")
		}
		var exists int
		if err := c.DB.QueryRowContext(ctx, `SELECT count(*) FROM brain_memory WHERE project=? AND id=?`, project, superseded).Scan(&exists); err != nil || exists == 0 {
			return nil, fmt.Errorf("superseded entry not found")
		}
		status = "superseded"
	}
	content := composeMemoryGo(memoryPartsGo{Title: title, Status: status, SupersededBy: superseded, Body: body})
	next, err := commitBrainMemory(ctx, c.DB, c.Bus, project, kind, id, revision, &content, internalAgentID)
	if err != nil {
		return nil, err
	}
	return map[string]any{"id": id, "kind": kind, "title": title, "status": status, "revision": next, "author": displayAgent(internalAgentID), "updated": projectNow()}, nil
}

func globPatternMatch(pattern, path string) bool {
	var b strings.Builder
	for i := 0; i < len(pattern); i++ {
		if pattern[i] == '*' {
			if i+1 < len(pattern) && pattern[i+1] == '*' {
				i++
				if i+1 < len(pattern) && pattern[i+1] == '/' {
					i++
					b.WriteString("(?:.*/)?")
				} else {
					b.WriteString(".*")
				}
			} else {
				b.WriteString("[^/]*")
			}
		} else if pattern[i] == '?' {
			b.WriteString("[^/]")
		} else {
			b.WriteString(regexp.QuoteMeta(string(pattern[i])))
		}
	}
	matched, err := regexp.MatchString("^"+b.String()+"$", path)
	return err == nil && matched
}
