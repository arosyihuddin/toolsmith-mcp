package managedprocess

import (
	"github.com/arosyihuddin/toolsmith-mcp/backend-go/internal/events"
	"github.com/arosyihuddin/toolsmith-mcp/backend-go/internal/processutil"
	"os/exec"
	"testing"
	"time"
)

func TestRegisterFinishAndStopManagedCommand(t *testing.T) {
	bus := events.New()
	cmd := exec.Command("sleep", "30")
	processutil.ConfigureGroup(cmd)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	h := Register(bus, cmd.Process.Pid, "bash", "fixture command", t.TempDir())
	if h == nil {
		t.Fatal("registration missing")
	}
	items := Snapshots()
	found := false
	for _, item := range items {
		if item["id"] == h.id && item["source"] == "bash" && item["status"] == "running" && item["stoppable"] == true {
			found = true
		}
	}
	if !found {
		t.Fatalf("process missing from inventory: %#v", items)
	}
	if !Stop(h.id) {
		t.Fatal("registered command did not stop")
	}
	_ = cmd.Wait()
	items = Snapshots()
	for _, item := range items {
		if item["id"] == h.id && item["status"] != "stopped" {
			t.Fatalf("status after stop=%v", item["status"])
		}
	}
}
func TestFinishRecordsEvalExit(t *testing.T) {
	cmd := exec.Command("sh", "-c", "exit 7")
	processutil.ConfigureGroup(cmd)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	h := Register(nil, cmd.Process.Pid, "eval", "eval fixture", "")
	err := cmd.Wait()
	h.Finish(err)
	time.Sleep(5 * time.Millisecond)
	for _, item := range Snapshots() {
		if item["id"] == h.id && item["status"] != "failed" {
			t.Fatalf("expected failed record: %#v", item)
		}
	}
}

func TestRegisterWithIDPreservesServiceKindAndSource(t *testing.T) {
	cmd := exec.Command("sleep", "30")
	processutil.ConfigureGroup(cmd)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	handle := RegisterWithID(nil, "fixture-tunnel-id", cmd.Process.Pid, "tunnel", "service", "cloudflared tunnel", t.TempDir())
	if handle == nil {
		t.Fatal("register failed")
	}
	found := false
	for _, item := range Snapshots() {
		if item["id"] == "fixture-tunnel-id" && item["source"] == "tunnel" && item["kind"] == "service" {
			found = true
		}
	}
	if !found {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		t.Fatalf("tunnel process missing: %#v", Snapshots())
	}
	Stop(handle.ID())
	_ = cmd.Wait()
}
