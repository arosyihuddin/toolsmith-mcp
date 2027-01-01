//go:build windows

package terminal

import (
	"os"
	"testing"
	"time"
)

func TestWindowsConPTYCreateResizeInputAndDispose(t *testing.T) {
	m := NewManager("test-token")
	defer m.DisposeAll()
	info, err := m.Create(t.TempDir(), "windows-pty", "general", "")
	if err != nil {
		t.Fatal(err)
	}
	if info.Status != "running" {
		t.Fatalf("terminal=%+v", info)
	}
	if !m.resize(info.ID, 100, 40) {
		t.Fatal("ConPTY resize failed")
	}
	if !m.input(info.ID, "Write-Output CONPTY_MARKER\r\n") {
		t.Fatal("ConPTY input failed")
	}
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		m.mu.RLock()
		output := m.items[info.ID].output
		m.mu.RUnlock()
		if containsMarker(output, "CONPTY_MARKER") {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	m.mu.RLock()
	output := m.items[info.ID].output
	m.mu.RUnlock()
	if !containsMarker(output, "CONPTY_MARKER") {
		t.Fatalf("ConPTY output missing: %q", output)
	}
	if !m.Dispose(info.ID) {
		t.Fatal("ConPTY dispose failed")
	}
}
func containsMarker(output, marker string) bool {
	return len(output) >= len(marker) && (output == marker || (len(output) > len(marker) && findMarker(output, marker)))
}
func findMarker(s, marker string) bool {
	for i := 0; i+len(marker) <= len(s); i++ {
		if s[i:i+len(marker)] == marker {
			return true
		}
	}
	return false
}

var _ = os.TempDir
