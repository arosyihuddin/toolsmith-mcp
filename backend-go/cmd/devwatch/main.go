// Command devwatch backs `make dev-go`: it runs the server and, when a file
// under the watched directory changes, rebuilds and restarts it. It polls file
// metadata so that it needs nothing beyond the standard library.
//
//	devwatch -dir backend-go -bin ./dist/toolsmith-go -- <build command>
package main

import (
	"context"
	"flag"
	"io/fs"
	"log"
	"maps"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

type fileState struct {
	size     int64
	modified int64
}

// snapshot records every file that can end up in the binary (sources, go.mod and
// embedded assets). Tests, hidden files and editor temporaries are left out.
func snapshot(dir string) map[string]fileState {
	files := map[string]fileState{}
	_ = filepath.WalkDir(dir, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return nil // removed while walking
		}
		name := entry.Name()
		if path != dir && strings.HasPrefix(name, ".") {
			if entry.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if entry.IsDir() || strings.HasSuffix(name, "_test.go") || strings.HasSuffix(name, "~") {
			return nil
		}
		if info, err := entry.Info(); err == nil {
			files[path] = fileState{info.Size(), info.ModTime().UnixNano()}
		}
		return nil
	})
	return files
}

type server struct {
	cmd  *exec.Cmd
	done chan struct{}
}

func start(bin string) *server {
	cmd := exec.Command(bin)
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	if err := cmd.Start(); err != nil {
		log.Printf("devwatch: server gagal dijalankan: %v", err)
		return nil
	}
	s := &server{cmd: cmd, done: make(chan struct{})}
	go func() {
		if err := cmd.Wait(); err != nil {
			log.Printf("devwatch: server berhenti: %v", err)
		}
		close(s.done)
	}()
	return s
}

// stop asks the server to shut down and kills it if it does not in time.
func (s *server) stop(grace time.Duration) {
	if s == nil {
		return
	}
	if err := s.cmd.Process.Signal(os.Interrupt); err != nil {
		_ = s.cmd.Process.Kill()
	}
	select {
	case <-s.done:
	case <-time.After(grace):
		_ = s.cmd.Process.Kill()
		<-s.done
	}
}

// run serves bin until ctx ends. A failed build leaves the old server running.
func run(ctx context.Context, dir, bin string, build []string, interval time.Duration) {
	built := snapshot(dir)
	current := start(bin)
	defer func() { current.stop(10 * time.Second) }()
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	last := built
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
		next := snapshot(dir)
		// Wait for one quiet interval so a burst of saves builds once.
		settled := maps.Equal(next, last)
		last = next
		if !settled || maps.Equal(next, built) {
			continue
		}
		built = next
		log.Print("devwatch: ada perubahan, build ulang...")
		cmd := exec.CommandContext(ctx, build[0], build[1:]...)
		cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
		if err := cmd.Run(); err != nil {
			if ctx.Err() == nil {
				log.Printf("devwatch: build gagal, server lama tetap jalan: %v", err)
			}
			continue
		}
		current.stop(10 * time.Second)
		if ctx.Err() != nil {
			current = nil
			return
		}
		current = start(bin)
	}
}

func main() {
	dir := flag.String("dir", "backend-go", "directory to watch")
	bin := flag.String("bin", "dist/toolsmith-go", "server binary to run")
	flag.Parse()
	if flag.NArg() == 0 {
		log.Fatal("devwatch: build command required after --")
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	defer cancel()
	log.Printf("devwatch: memantau %s (Ctrl+C untuk berhenti)", *dir)
	run(ctx, *dir, *bin, flag.Args(), 500*time.Millisecond)
}
