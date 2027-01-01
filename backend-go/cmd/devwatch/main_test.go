package main

import (
	"context"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func write(t *testing.T, path, content string, mode os.FileMode) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), mode); err != nil {
		t.Fatal(err)
	}
}

func TestSnapshot(t *testing.T) {
	dir := t.TempDir()
	write(t, filepath.Join(dir, "a.go"), "a", 0o600)
	before := snapshot(dir)
	for _, ignored := range []string{"a_test.go", ".a.go.swp", "a.go~"} {
		write(t, filepath.Join(dir, ignored), "x", 0o600)
	}
	if !maps.Equal(before, snapshot(dir)) {
		t.Fatal("ignored files changed the snapshot")
	}
	write(t, filepath.Join(dir, "schema.sql"), "x", 0o600)
	if maps.Equal(before, snapshot(dir)) {
		t.Fatal("new embedded file not seen")
	}
}

func TestRunRestartsOnlyAfterASuccessfulBuildAndStops(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses sh")
	}
	base := t.TempDir()
	src, starts, stops, fail := filepath.Join(base, "src"), filepath.Join(base, "starts"), filepath.Join(base, "stops"), filepath.Join(base, "fail")
	if err := os.Mkdir(src, 0o700); err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(base, "server")
	write(t, bin, "#!/bin/sh\ntrap 'echo x >> "+stops+"; exit 0' INT\necho x >> "+starts+"\nwhile :; do sleep 0.02; done\n", 0o700)
	count := func(path string) int {
		data, _ := os.ReadFile(path)
		return strings.Count(string(data), "x")
	}
	wait := func(path string, want int) {
		t.Helper()
		for deadline := time.Now().Add(5 * time.Second); count(path) < want; time.Sleep(10 * time.Millisecond) {
			if time.Now().After(deadline) {
				t.Fatalf("%s: got %d want %d", filepath.Base(path), count(path), want)
			}
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		run(ctx, src, bin, []string{"sh", "-c", "test ! -e " + fail}, 20*time.Millisecond)
		close(done)
	}()
	defer func() { cancel(); <-done }()
	wait(starts, 1)

	write(t, fail, "", 0o600)
	write(t, filepath.Join(src, "a.go"), "broken", 0o600)
	time.Sleep(300 * time.Millisecond)
	if count(starts) != 1 || count(stops) != 0 {
		t.Fatal("failed build touched the running server")
	}

	if err := os.Remove(fail); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(src, "a.go"), "fixed now", 0o600)
	wait(starts, 2)
	wait(stops, 1)

	cancel()
	<-done
	wait(stops, 2)
}
