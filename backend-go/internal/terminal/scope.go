//go:build !windows

package terminal

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
)

type scopedCommand struct {
	command string
	args    []string
	env     []string
	unit    string
}

var scopeProbe sync.Once
var scopeEnabled bool
var scopeLiteral sync.Once
var literalArgs []string

func userBusEnv(env []string) []string {
	values := map[string]string{}
	for _, item := range env {
		key, value, ok := strings.Cut(item, "=")
		if ok {
			values[key] = value
		}
	}
	uid := os.Getuid()
	runtimeDir := values["XDG_RUNTIME_DIR"]
	if runtimeDir == "" {
		runtimeDir = filepath.Join("/run/user", strconv.Itoa(uid))
	}
	if values["DBUS_SESSION_BUS_ADDRESS"] == "" {
		values["DBUS_SESSION_BUS_ADDRESS"] = "unix:path=" + filepath.Join(runtimeDir, "bus")
	}
	values["XDG_RUNTIME_DIR"] = runtimeDir
	out := make([]string, 0, len(values))
	for k, v := range values {
		out = append(out, k+"="+v)
	}
	return out
}
func scopesAvailable() bool {
	scopeProbe.Do(func() {
		if runtime.GOOS != "linux" || os.Getenv("TOOLSMITH_SCOPE_COMMANDS") == "0" || os.Getenv("NODE_ENV") == "test" {
			return
		}
		binary, err := exec.LookPath("systemd-run")
		if err != nil {
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, binary, "--user", "--scope", "--quiet", "--collect", "--", "true")
		cmd.Env = userBusEnv(os.Environ())
		cmd.Stdout = nil
		cmd.Stderr = nil
		scopeEnabled = cmd.Run() == nil
	})
	return scopeEnabled
}
func buildScopedCommand(shell string, args []string, title string, env []string, enabled bool) scopedCommand {
	if !enabled {
		return scopedCommand{command: shell, args: append([]string{}, args...), env: append([]string{}, env...)}
	}
	unit := "toolsmith-cmd-" + strings.ReplaceAll(uuid.NewString(), "-", "")[:12] + ".scope"
	scopeLiteral.Do(func() {
		if binary, err := exec.LookPath("systemd-run"); err == nil {
			if out, err := exec.Command(binary, "--help").Output(); err == nil && strings.Contains(string(out), "--expand-environment") {
				literalArgs = []string{"--expand-environment=no"}
			}
		}
	})
	commandArgs := []string{"--user", "--scope", "--quiet", "--collect"}
	commandArgs = append(commandArgs, literalArgs...)
	commandArgs = append(commandArgs, "--unit", unit, "--description", scopeDescription(title, args), "--", shell)
	commandArgs = append(commandArgs, args...)
	return scopedCommand{command: "systemd-run", args: commandArgs, env: userBusEnv(env), unit: unit}
}
func scopeDescription(title string, args []string) string {
	first := ""
	if len(args) > 0 {
		first = strings.TrimSpace(strings.Split(args[len(args)-1], "\n")[0])
	}
	if len(first) > 120 {
		first = first[:117] + "…"
	}
	if title == "" {
		title = "Terminal"
	}
	if first == "" {
		return title
	}
	return title + ": " + first
}
