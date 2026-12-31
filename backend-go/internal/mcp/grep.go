package mcp

import (
	"context"
	"fmt"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

func grepToolDefinition() Tool {
	return newTool("fs_grep", "Recursive content search using ripgrep without following symbolic links. Read-only.", map[string]ToolField{"pattern": {Type: "string", Required: true}, "path": {Type: "string"}, "glob": {Type: "string"}, "hidden": {Type: "boolean", Default: false}, "max_results": {Type: "integer", Minimum: intPtr(1), Maximum: intPtr(1000), Default: 100}, "max_depth": {Type: "integer", Minimum: intPtr(0)}, "fixed_strings": {Type: "boolean", Default: false}})
}
func grepTool(ctx context.Context, c ToolConfig, args map[string]any) (any, error) {
	pattern, err := stringArg(args, "pattern", true)
	if err != nil {
		return nil, err
	}
	path, err := stringArg(args, "path", false)
	if err != nil {
		return nil, err
	}
	glob, err := stringArg(args, "glob", false)
	if err != nil {
		return nil, err
	}
	hidden, err := boolArg(args, "hidden", false)
	if err != nil {
		return nil, err
	}
	fixed, err := boolArg(args, "fixed_strings", false)
	if err != nil {
		return nil, err
	}
	limit, err := intArg(args, "max_results", 100, 1, 1000)
	if err != nil {
		return nil, err
	}
	depth, err := intArg(args, "max_depth", -1, 0, 0)
	if err != nil {
		return nil, err
	}
	target, err := resolvePath(path, c.Workspace)
	if err != nil {
		return nil, err
	}
	if !filepath.IsAbs(target) {
		return nil, fmt.Errorf("invalid search path")
	}
	if _, err = exec.LookPath("rg"); err != nil {
		return nil, fmt.Errorf("ripgrep (rg) is required for fs_grep")
	}
	argv := []string{"--line-number", "--with-filename", "--no-heading", "--color", "never", "--no-follow", "--max-count", fmt.Sprint(limit)}
	if hidden {
		argv = append(argv, "--hidden")
	}
	if fixed {
		argv = append(argv, "--fixed-strings")
	}
	if glob != "" {
		argv = append(argv, "--glob", glob)
	}
	if depth >= 0 {
		argv = append(argv, "--max-depth", fmt.Sprint(depth))
	}
	argv = append(argv, "--", pattern, target)
	searchCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(searchCtx, "rg", argv...)
	stdout, stderr := &cappedBuffer{limit: 1_000_000}, &cappedBuffer{limit: 20_000}
	cmd.Stdout, cmd.Stderr = stdout, stderr
	runErr := cmd.Run()
	out := stdout.Bytes()
	if runErr != nil {
		if _, ok := runErr.(*exec.ExitError); !ok {
			return nil, fmt.Errorf("ripgrep failed: %w: %s", runErr, strings.TrimSpace(stderr.String()))
		}
		if len(strings.TrimSpace(string(out))) == 0 {
			return map[string]any{"matches": []string{}, "count": 0, "truncated": false}, nil
		}
	}
	lines := strings.Split(strings.TrimRight(string(out), "\n"), "\n")
	truncated := len(lines) > limit || stdout.truncated
	if truncated {
		lines = lines[:limit]
	}
	return map[string]any{"matches": lines, "count": len(lines), "truncated": truncated}, nil
}
