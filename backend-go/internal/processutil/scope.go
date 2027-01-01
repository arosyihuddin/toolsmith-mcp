package processutil

import (
	"context"
	"github.com/google/uuid"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"runtime"

	"strings"
	"sync"
	"time"
)

const ScopePrefix = "toolsmith-cmd-"

type ScopedCommand struct {
	Command string
	Args    []string
	Env     []string
	Unit    string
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
	runtimeDir := values["XDG_RUNTIME_DIR"]
	if runtimeDir == "" {
		uid := values["UID"]
		if uid == "" {
			if current, err := user.Current(); err == nil {
				uid = current.Uid
			}
		}
		runtimeDir = filepath.Join("/run/user", uid)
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
func ScopesAvailable() bool {
	scopeProbe.Do(func() {
		if runtime.GOOS != "linux" || os.Getenv("TOOLSMITH_SCOPE_COMMANDS") == "0" || os.Getenv("NODE_ENV") == "test" || strings.HasSuffix(os.Args[0], ".test") {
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
		scopeEnabled = cmd.Run() == nil
	})
	return scopeEnabled
}
func BuildScopedCommand(command string, args []string, label string, env []string, unit string, literal []string) ScopedCommand {
	if unit == "" {
		unit = ScopePrefix + strings.ReplaceAll(uuid.NewString(), "-", "")[:12] + ".scope"
	}
	description := scopeDescription(label, args)
	commandArgs := []string{"--user", "--scope", "--quiet", "--collect"}
	commandArgs = append(commandArgs, literal...)
	commandArgs = append(commandArgs, "--unit", unit, "--description", description, "--", command)
	commandArgs = append(commandArgs, args...)
	return ScopedCommand{Command: "systemd-run", Args: commandArgs, Env: userBusEnv(env), Unit: unit}
}
func scopeDescription(label string, args []string) string {
	first := ""
	if len(args) > 0 {
		first = strings.TrimSpace(strings.Split(args[len(args)-1], "\n")[0])
	}
	if len(first) > 120 {
		first = first[:117] + "…"
	}
	if label == "" {
		label = "Command"
	}
	if first == "" {
		return label
	}
	return label + ": " + first
}
func InScope(command string, args []string, label string, env []string) ScopedCommand {
	if !ScopesAvailable() {
		return ScopedCommand{Command: command, Args: append([]string{}, args...), Env: append([]string{}, env...)}
	}
	scopeLiteral.Do(func() {
		if binary, err := exec.LookPath("systemd-run"); err == nil {
			if out, err := exec.Command(binary, "--help").Output(); err == nil && strings.Contains(string(out), "--expand-environment") {
				literalArgs = []string{"--expand-environment=no"}
			}
		}
	})
	return BuildScopedCommand(command, args, label, env, "", literalArgs)
}
