package httpserver

import (
	"bufio"
	"github.com/arosyihuddin/toolsmith-mcp/backend-go/internal/processutil"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func TestProcMemoryInfoReadsCurrentProcess(t *testing.T) {
	p, ok := procMemoryInfo(os.Getpid(), true)
	if !ok || p.PID != os.Getpid() || p.Name == "" || !p.Managed {
		t.Fatalf("process snapshot=%#v ok=%v", p, ok)
	}
}

func TestStopDetachedRejectsUnsafePIDAndScope(t *testing.T) {
	if got := stopDetachedPID(1, map[int]bool{}); got["reason"] != "invalid" {
		t.Fatalf("pid 1 result=%#v", got)
	}
	if got := stopDetachedPID(os.Getpid(), map[int]bool{}); got["reason"] != "invalid" {
		t.Fatalf("self result=%#v", got)
	}
	if got := stopDetachedScope("../../toolsmith.service", map[int]bool{}); got["reason"] != "invalid" {
		t.Fatalf("scope traversal result=%#v", got)
	}
}

func writeCgroupFixture(t *testing.T, root, path, pids string, current, stat string) {
	t.Helper()
	dir := filepath.Join(root, path)
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	for name, value := range map[string]string{"cgroup.procs": pids, "memory.current": current, "memory.stat": stat} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(value), 0600); err != nil {
			t.Fatal(err)
		}
	}
}

func TestMemoryBreakdownUsesIsolatedCgroupFixture(t *testing.T) {
	root := t.TempDir()
	service := "user.slice/user-1000.slice/user@1000.service/app.slice/toolsmith.service"
	scope := "user.slice/user-1000.slice/user@1000.service/app.slice/toolsmith-cmd-test123.scope"
	writeCgroupFixture(t, root, service, strconv.Itoa(os.Getpid()), "4096", "anon 2048\nfile 1024\nkernel 512\nshmem 0\n")
	writeCgroupFixture(t, root, scope, "", "2048", "anon 1024\nfile 512\nkernel 128\nshmem 0\n")
	raw := memoryBreakdownAt(root, service, os.Getpid(), map[int]bool{os.Getpid(): true})
	if raw["supported"] != true {
		t.Fatalf("breakdown=%#v", raw)
	}
	groups, ok := raw["scopes"].([]memoryGroup)
	if !ok || len(groups) != 1 || groups[0].Unit != "toolsmith-cmd-test123.scope" {
		t.Fatalf("scope groups=%#v", raw["scopes"])
	}
	totals := raw["totals"].(map[string]int64)
	if totals["all"] != 6144 || totals["cache"] != 1536 {
		t.Fatalf("totals=%#v", totals)
	}
}

func TestStopDetachedPIDOnlyKillsFixtureProcess(t *testing.T) {
	root := t.TempDir()
	service := "user.slice/user-1000.slice/user@1000.service/app.slice/toolsmith.service"
	cmd := exec.Command("sleep", "30")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	writeCgroupFixture(t, root, service, strconv.Itoa(cmd.Process.Pid), "1024", "anon 512\nfile 0\n")
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	result := stopDetachedPIDAt(root, service, 1, cmd.Process.Pid, map[int]bool{})
	if result["ok"] != true {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		t.Fatalf("stop result=%#v", result)
	}
	if err := <-done; err != nil {
		if _, ok := err.(*exec.ExitError); !ok {
			t.Fatal(err)
		}
	}
}

func TestStopDetachedScopeUsesOnlyInjectedSystemctlAndProtectsManaged(t *testing.T) {
	root := t.TempDir()
	service := "user.slice/user-1000.slice/user@1000.service/app.slice/toolsmith.service"
	scope := "toolsmith-cmd-fixture123.scope"
	writeCgroupFixture(t, root, service, "", "100", "anon 50\nfile 0\n")
	writeCgroupFixture(t, root, filepath.ToSlash(filepath.Join(filepath.Dir(service), scope)), "", "100", "anon 50\nfile 0\n")
	bin := t.TempDir()
	marker := filepath.Join(bin, "args")
	script := filepath.Join(bin, "systemctl")
	body := "#!/bin/sh\nprintf '%s\\n' \"$@\" > \"" + marker + "\"\n"
	if err := os.WriteFile(script, []byte(body), 0700); err != nil {
		t.Fatal(err)
	}
	if got := stopDetachedScopeAt(root, service, scope, map[int]bool{}, script); got["ok"] != true {
		t.Fatalf("scope stop=%#v", got)
	}
	args, err := os.ReadFile(marker)
	if err != nil || !strings.Contains(string(args), "stop\n"+scope) {
		t.Fatalf("systemctl args=%q err=%v", args, err)
	}
	writeCgroupFixture(t, root, filepath.ToSlash(filepath.Join(filepath.Dir(service), scope)), strconv.Itoa(os.Getpid()), "100", "anon 50\nfile 0\n")
	if got := stopDetachedScopeAt(root, service, scope, map[int]bool{os.Getpid(): true}, script); got["reason"] != "not_detached" {
		t.Fatalf("managed scope should be protected: %#v", got)
	}
}

func TestMemoryBreakdownClassifiesAttachedAndDetachedFixtureProcesses(t *testing.T) {
	root := t.TempDir()
	service := "user.slice/user-1000.slice/user@1000.service/app.slice/toolsmith.service"
	attached := exec.Command("sleep", "30")
	if err := attached.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = attached.Process.Kill(); _ = attached.Wait() }()
	detached := exec.Command("sh", "-c", "sleep 30 & echo $!; wait")
	processutil.ConfigureGroup(detached)
	stdout, err := detached.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err = detached.Start(); err != nil {
		t.Fatal(err)
	}
	line, err := bufio.NewReader(stdout).ReadString('\n')
	if err != nil {
		processutil.TerminateGroup(detached.Process.Pid)
		_ = detached.Wait()
		t.Fatal(err)
	}
	detachedPID, err := strconv.Atoi(strings.TrimSpace(line))
	if err != nil {
		processutil.TerminateGroup(detached.Process.Pid)
		_ = detached.Wait()
		t.Fatal(err)
	}
	defer func() { processutil.TerminateGroup(detached.Process.Pid); _ = detached.Wait() }()
	writeCgroupFixture(t, root, service, strings.Join([]string{strconv.Itoa(os.Getpid()), strconv.Itoa(attached.Process.Pid), strconv.Itoa(detachedPID)}, "\n"), "8192", "anon 4096\nfile 1024\n")
	raw := memoryBreakdownAt(root, service, os.Getpid(), map[int]bool{})
	group := raw["service"].(memoryGroup)
	relations := map[int]string{}
	for _, p := range group.Processes {
		relations[p.PID] = p.Relation
	}
	if relations[os.Getpid()] != "self" || relations[attached.Process.Pid] != "attached" || relations[detachedPID] != "detached" {
		t.Fatalf("process relations=%#v", relations)
	}
}
