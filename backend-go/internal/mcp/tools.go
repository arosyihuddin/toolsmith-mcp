package mcp

import (
	"bytes"
	"context"
	"crypto/sha1"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"time"

	browserclient "github.com/arosyihuddin/toolsmith-mcp/backend-go/internal/browser"
	"github.com/arosyihuddin/toolsmith-mcp/backend-go/internal/controlplane"
	"github.com/arosyihuddin/toolsmith-mcp/backend-go/internal/events"
	"github.com/arosyihuddin/toolsmith-mcp/backend-go/internal/managedprocess"
	"github.com/arosyihuddin/toolsmith-mcp/backend-go/internal/processutil"
	"github.com/arosyihuddin/toolsmith-mcp/backend-go/internal/securefs"
)

type ProjectChangeRecorder interface {
	RecordProjectChange(context.Context, string, string, string, any, string) error
}

type ToolConfig struct {
	Workspace string
	BinaryDir string
	DB        *sql.DB
	Bus       *events.Bus
	Brain     ProjectChangeRecorder
	Policy    *controlplane.Manager
	Browser   *browserclient.Manager
	Upstream  *UpstreamLifecycle
}

func RegisterCoreTools(config ToolConfig) (*Registry, error) {
	if config.Workspace == "" {
		config.Workspace, _ = os.Getwd()
	}
	if absolute, err := filepath.Abs(config.Workspace); err == nil {
		config.Workspace = absolute
	} else {
		config.Workspace = filepath.Clean(config.Workspace)
	}
	registry := NewRegistry()
	if config.Upstream != nil {
		registry.upstream = config.Upstream.manager
	}
	defs := toolDefinitions()
	handlers := []Handler{
		func(_ context.Context, args map[string]any) (any, error) { return readTool(config, args) },
		func(_ context.Context, args map[string]any) (any, error) { return writeTool(config, args) },
		func(ctx context.Context, args map[string]any) (any, error) { return bashTool(ctx, config, args) },
		func(ctx context.Context, args map[string]any) (any, error) { return findTool(ctx, config, args) },
	}
	defs = append(defs, grepToolDefinition())
	handlers = append(handlers, func(ctx context.Context, args map[string]any) (any, error) { return grepTool(ctx, config, args) })
	defs = append(defs, newTool("find", "Find files and directories from the supplied path.", map[string]ToolField{"pattern": {Type: "string"}, "path": {Type: "string"}, "type": {Type: "string", Enum: []string{"file", "directory", "both"}, Default: "both"}, "hidden": {Type: "boolean", Default: false}, "max_results": {Type: "integer", Minimum: intPtr(1), Maximum: intPtr(1000), Default: 100}, "max_depth": {Type: "integer", Minimum: intPtr(0)}}))
	defs = append(defs, newTool("grep", "Search file contents from the supplied path using ripgrep.", map[string]ToolField{"pattern": {Type: "string", Required: true}, "path": {Type: "string"}, "glob": {Type: "string"}, "hidden": {Type: "boolean", Default: false}, "max_results": {Type: "integer", Minimum: intPtr(1), Maximum: intPtr(1000), Default: 100}, "max_depth": {Type: "integer", Minimum: intPtr(0)}, "fixed_strings": {Type: "boolean", Default: false}}))
	defs = append(defs, editToolDefinition())
	handlers = append(handlers,
		func(ctx context.Context, args map[string]any) (any, error) { return findTool(ctx, config, args) },
		func(ctx context.Context, args map[string]any) (any, error) { return grepTool(ctx, config, args) },
		func(ctx context.Context, args map[string]any) (any, error) { return editTool(ctx, config, args) },
	)
	defs = append(defs, computerToolDefinitions()...)
	defs = append(defs, projectToolDefinitions()...)
	defs = append(defs, desktopToolDefinitions()...)
	defs = append(defs, systemToolDefinitions()...)
	defs = append(defs, braveToolDefinitions()...)
	handlers = append(handlers,
		func(ctx context.Context, args map[string]any) (any, error) { return keyboardTypeTool(ctx, args) },
		func(ctx context.Context, args map[string]any) (any, error) { return keyboardShortcutTool(ctx, args) },
		func(ctx context.Context, args map[string]any) (any, error) { return mouseMoveTool(ctx, args) },
		func(ctx context.Context, args map[string]any) (any, error) { return mouseClickTool(ctx, args) },
		func(ctx context.Context, args map[string]any) (any, error) { return mouseScrollTool(ctx, args) },
		func(ctx context.Context, args map[string]any) (any, error) {
			return savedShortcutTool(ctx, config, args)
		},
	)
	for i, handler := range handlers {
		if err := registry.Register(defs[i], handler); err != nil {
			return nil, err
		}
	}
	for _, name := range []string{"project_list", "project_context", "project_search", "project_summary", "project_handoff", "project_todo"} {
		toolName := name
		if err := registry.Register(toolDefinitionByName(defs, toolName), func(ctx context.Context, args map[string]any) (any, error) {
			args["__tool"] = toolName
			result, err := projectTool(ctx, config, args)
			if err == nil && config.Bus != nil && (toolName == "project_summary" || toolName == "project_handoff" || toolName == "project_todo") {
				config.Bus.PublishDashboard(events.DashboardEvent{Type: "project.updated", Data: map[string]any{"tool": toolName}})
			}
			return result, err
		}); err != nil {
			return nil, err
		}
	}
	for _, name := range []string{"window_list", "window_active", "app_list", "screenshot"} {
		toolName := name
		var handler Handler
		switch toolName {
		case "window_list":
			handler = func(ctx context.Context, _ map[string]any) (any, error) { return windowListTool(ctx) }
		case "window_active":
			handler = func(ctx context.Context, _ map[string]any) (any, error) { return windowActiveTool(ctx) }
		case "app_list":
			handler = func(ctx context.Context, args map[string]any) (any, error) { return appListTool(ctx, args) }
		case "screenshot":
			handler = func(ctx context.Context, args map[string]any) (any, error) { return screenshotTool(ctx, config, args) }
		}
		if err := registry.Register(toolDefinitionByName(defs, toolName), handler); err != nil {
			return nil, err
		}
	}
	for _, name := range []string{"system_info", "hardware_info", "capabilities"} {
		toolName := name
		if err := registry.Register(toolDefinitionByName(defs, toolName), func(ctx context.Context, _ map[string]any) (any, error) { return systemTool(ctx, toolName) }); err != nil {
			return nil, err
		}
	}
	if config.Browser != nil {
		if err := registerBrowserTools(registry, config, config.Browser); err != nil {
			return nil, err
		}
	}
	if config.Upstream != nil {
		if err := config.Upstream.manager.register(context.Background(), registry); err != nil {
			return nil, err
		}
	}
	if err := registerAgentTools(registry, config); err != nil {
		return nil, err
	}
	for _, name := range []string{"brave_container_list", "brave_container_new_tab"} {
		toolName := name
		var handler Handler
		if toolName == "brave_container_list" {
			handler = func(ctx context.Context, _ map[string]any) (any, error) { return braveContainerListTool(ctx) }
		} else {
			handler = braveNewTabTool
		}
		if err := registry.Register(toolDefinitionByName(defs, toolName), handler); err != nil {
			return nil, err
		}
	}
	return registry, nil
}

func stringArg(args map[string]any, name string, required bool) (string, error) {
	value, ok := args[name]
	if !ok {
		if required {
			return "", fmt.Errorf("%s is required", name)
		}
		return "", nil
	}
	text, ok := value.(string)
	if !ok || (required && strings.TrimSpace(text) == "") {
		return "", fmt.Errorf("%s must be a non-empty string", name)
	}
	return text, nil
}

func intArg(args map[string]any, name string, fallback, min, max int) (int, error) {
	value, ok := args[name]
	if !ok {
		return fallback, nil
	}
	number, ok := value.(float64)
	if !ok || number != float64(int(number)) || int(number) < min || (max > 0 && int(number) > max) {
		return 0, fmt.Errorf("%s must be an integer between %d and %d", name, min, max)
	}
	return int(number), nil
}

func boolArg(args map[string]any, name string, fallback bool) (bool, error) {
	value, ok := args[name]
	if !ok {
		return fallback, nil
	}
	result, ok := value.(bool)
	if !ok {
		return false, fmt.Errorf("%s must be a boolean", name)
	}
	return result, nil
}

func resolvePath(input, workspace string) (string, error) {
	if input == "" {
		input = "."
	}
	if input == "~" {
		input = os.Getenv("HOME")
	} else if strings.HasPrefix(input, "~/") {
		input = filepath.Join(os.Getenv("HOME"), input[2:])
	} else if strings.HasPrefix(input, "~") {
		return "", fmt.Errorf("unsupported home-directory path; use '~' or '~/…'")
	}
	if !filepath.IsAbs(input) {
		input = filepath.Join(workspace, input)
	}
	return filepath.Abs(input)
}

func readTool(config ToolConfig, args map[string]any) (any, error) {
	path, err := stringArg(args, "path", true)
	if err != nil {
		return nil, err
	}
	start, err := intArg(args, "start_line", 0, 1, 0)
	if err != nil {
		return nil, err
	}
	end, err := intArg(args, "end_line", 0, 1, 0)
	if err != nil {
		return nil, err
	}
	parsedPath, rangeStart, rangeEnd, hasRange, err := parseLineRange(path)
	if err != nil {
		return nil, err
	}
	if hasRange && (start > 0 || end > 0) {
		return nil, fmt.Errorf("specify line ranges either in path or with start_line/end_line, not both")
	}
	target, err := resolvePath(parsedPath, config.Workspace)
	if err != nil {
		return nil, err
	}
	data, err := securefs.ReadFile(target)
	if err != nil {
		return nil, err
	}
	text := string(data)
	lines := strings.Split(text, "\n")
	if start == 0 {
		start = rangeStart
	}
	if start == 0 {
		start = 1
	}
	if end == 0 {
		end = rangeEnd
	}
	if end == 0 {
		end = len(lines)
	}
	if start > len(lines) {
		start = len(lines)
	}
	if end < start {
		end = start
	}
	if end > len(lines) {
		end = len(lines)
	}
	home, _ := os.UserHomeDir()
	display := target
	if home != "" && strings.HasPrefix(target, home+string(os.PathSeparator)) {
		display = "~" + strings.TrimPrefix(target, home)
	}
	sum := sha1.Sum(data)
	anchor := strings.ToUpper(hex.EncodeToString(sum[:])[:4])
	selected := lines[start-1 : end]
	var numbered strings.Builder
	for i, line := range selected {
		if i > 0 {
			numbered.WriteByte('\n')
		}
		fmt.Fprintf(&numbered, "%d:%s", start+i, line)
	}
	return map[string]any{"content": []map[string]string{{"type": "text", "text": fmt.Sprintf("[%s#%s]\n%s", display, anchor, numbered.String())}}}, nil
}

var lineRange = regexp.MustCompile(`^(.*):(\d+)(?:-(\d+))?$`)

func parseLineRange(path string) (string, int, int, bool, error) {
	match := lineRange.FindStringSubmatch(path)
	if match == nil || match[1] == "" {
		return path, 0, 0, false, nil
	}
	start, err := strconv.Atoi(match[2])
	if err != nil || start < 1 {
		return "", 0, 0, false, fmt.Errorf("invalid line range; expected path:START-END")
	}
	end := start
	if match[3] != "" {
		end, err = strconv.Atoi(match[3])
		if err != nil || end < start {
			return "", 0, 0, false, fmt.Errorf("invalid line range; END must be >= START")
		}
	}
	return match[1], start, end, true, nil
}

func writeTool(config ToolConfig, args map[string]any) (any, error) {
	path, err := stringArg(args, "path", true)
	if err != nil {
		return nil, err
	}
	content, ok := args["content"].(string)
	if !ok {
		return nil, fmt.Errorf("content must be a string")
	}
	target, err := resolvePath(path, config.Workspace)
	if err != nil {
		return nil, err
	}
	if err := securefs.WriteFileAtomic(target, []byte(content)); err != nil {
		return nil, err
	}
	return map[string]any{"path": path, "bytes_written": len([]byte(content))}, nil
}

type cappedBuffer struct {
	bytes.Buffer
	limit     int
	truncated bool
}

func (b *cappedBuffer) Write(p []byte) (int, error) {
	original := len(p)
	remaining := b.limit - b.Len()
	if remaining > 0 {
		if len(p) > remaining {
			p = p[:remaining]
			b.truncated = true
		}
		_, _ = b.Buffer.Write(p)
	} else if len(p) > 0 {
		b.truncated = true
	}
	return original, nil
}

func terminateProcessGroup(pid int) { processutil.TerminateGroup(pid) }

func bashTool(ctx context.Context, config ToolConfig, args map[string]any) (any, error) {
	if ctx.Err() != nil {
		return nil, fmt.Errorf("Command aborted before start.")
	}
	command, err := stringArg(args, "command", true)
	if err != nil {
		return nil, err
	}
	workdir, err := stringArg(args, "workdir", false)
	if err != nil {
		return nil, err
	}
	timeoutMS, err := intArg(args, "timeout_ms", 30000, 100, 120000)
	if err != nil {
		return nil, err
	}
	cwd := config.Workspace
	if workdir != "" {
		cwd, err = resolvePath(workdir, config.Workspace)
		if err != nil {
			return nil, err
		}
	}
	info, err := os.Stat(cwd)
	if err != nil || !info.IsDir() {
		return nil, fmt.Errorf("workdir bukan folder: %s", workdir)
	}
	shell, shellArgs := "/bin/sh", []string{"-lc", command}
	if runtime.GOOS != "windows" {
		if path, lookErr := exec.LookPath("bash"); lookErr == nil {
			shell = path
		}
	}
	if runtime.GOOS == "windows" {
		shell, shellArgs = "cmd.exe", []string{"/C", command}
	}
	scoped := processutil.InScope(shell, shellArgs, "Agent bash", os.Environ())
	cmd := exec.Command(scoped.Command, scoped.Args...)
	cmd.Dir = cwd
	cmd.Env = scoped.Env
	processutil.ConfigureGroup(cmd)
	stdout, stderr := &cappedBuffer{limit: 50000}, &cappedBuffer{limit: 20000}
	cmd.Stdout = stdout
	cmd.Stderr = stderr
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	managed := managedprocess.Register(config.Bus, cmd.Process.Pid, "bash", "Shell command", cwd)
	done := make(chan error, 1)
	go func() { waitErr := cmd.Wait(); managed.Finish(waitErr); done <- waitErr }()
	timer := time.NewTimer(time.Duration(timeoutMS) * time.Millisecond)
	defer timer.Stop()
	timedOut := false
	select {
	case err = <-done:
		terminateProcessGroup(cmd.Process.Pid)
	case <-timer.C:
		timedOut = true
		terminateProcessGroup(cmd.Process.Pid)
		err = <-done
	case <-ctx.Done():
		terminateProcessGroup(cmd.Process.Pid)
		<-done
		return nil, fmt.Errorf("Command aborted.")
	}
	exitCode := 0
	if err != nil {
		if exit, ok := err.(*exec.ExitError); ok {
			exitCode = exit.ExitCode()
		} else {
			return nil, err
		}
	}
	result := map[string]any{"exit_code": exitCode, "timed_out": timedOut, "aborted": false, "stdout": stdout.String(), "stderr": stderr.String(), "output_truncated": stdout.truncated || stderr.truncated}
	if workdir != "" {
		result["cwd"] = cwd
	}
	return result, nil
}

func findTool(ctx context.Context, config ToolConfig, args map[string]any) (any, error) {
	pattern, err := stringArg(args, "pattern", false)
	if err != nil {
		return nil, err
	}
	path, err := stringArg(args, "path", false)
	if err != nil {
		return nil, err
	}
	kind, err := stringArg(args, "type", false)
	if err != nil {
		return nil, err
	}
	if kind == "" {
		kind = "both"
	}
	if kind != "file" && kind != "directory" && kind != "both" {
		return nil, fmt.Errorf("type must be file, directory, or both")
	}
	hidden, err := boolArg(args, "hidden", false)
	if err != nil {
		return nil, err
	}
	maxResults, err := intArg(args, "max_results", 100, 1, 1000)
	if err != nil {
		return nil, err
	}
	maxDepthValue, hasMaxDepth := args["max_depth"]
	var maxDepth *int
	if hasMaxDepth {
		value, ok := maxDepthValue.(float64)
		if !ok || value != float64(int(value)) || value < 0 {
			return nil, fmt.Errorf("max_depth must be a non-negative integer")
		}
		depth := int(value)
		maxDepth = &depth
	}
	target, err := resolvePath(path, config.Workspace)
	if err != nil {
		return nil, err
	}
	var matcher *regexp.Regexp
	if pattern != "" {
		matcher, err = regexp.Compile("(?i)" + pattern)
		if err != nil {
			return nil, fmt.Errorf("pattern must be a valid regular expression")
		}
	}
	options := securefs.FindOptions{Pattern: pattern, Type: kind, Hidden: hidden, MaxResults: maxResults, MaxDepth: maxDepth, Matcher: matcher}
	searchCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	results, truncated, err := securefs.Find(searchCtx, target, options)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("Path not found: %s", target)
		}
		return nil, err
	}
	return map[string]any{"results": results, "count": len(results), "truncated": truncated}, nil
}

func toolDefinitionByName(defs []Tool, name string) Tool {
	for _, tool := range defs {
		if tool.Name == name {
			return tool
		}
	}
	return Tool{}
}
