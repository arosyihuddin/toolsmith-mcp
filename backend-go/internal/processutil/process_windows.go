//go:build windows

package processutil

import (
	"os"
	"os/exec"
)

// Windows has no POSIX process groups; commands are started normally and
// termination falls back to the process handle exposed by os/exec.
func ConfigureGroup(*exec.Cmd) {}
func TerminateGroup(pid int) {
	if process, err := os.FindProcess(pid); err == nil {
		_ = process.Kill()
	}
}
func SignalPID(pid int, _ bool) error {
	process, err := os.FindProcess(pid)
	if err != nil {
		return err
	}
	return process.Kill()
}
