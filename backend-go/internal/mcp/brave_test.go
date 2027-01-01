package mcp

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestBraveLaunchArgsValidateURL(t *testing.T) {
	args, err := buildBraveLaunchArgs("Work", "https://example.com/path")
	if err != nil {
		t.Fatal(err)
	}
	if len(args) != 2 || args[0] != "--container=Work" || args[1] != "https://example.com/path" {
		t.Fatalf("args=%v", args)
	}
	for _, url := range []string{"file:///etc/passwd", "javascript:alert(1)", "https:///missing-host"} {
		if _, err = buildBraveLaunchArgs("Work", url); err == nil {
			t.Fatalf("expected invalid URL rejection: %s", url)
		}
	}
}

func TestBraveContainerListAndLaunchWithTemporaryProfile(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "bin")
	profile := filepath.Join(dir, "config", "BraveSoftware", "Brave-Browser", "Default")
	if err := os.MkdirAll(bin, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(profile, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(profile, "Preferences"), []byte(`{"account_values":{"brave":{"containers":{"list":[{"name":"Work","id":"container-1"}]}}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	log := filepath.Join(dir, "args.log")
	script := "#!/bin/sh\nprintf '%s\\n' \"$*\" > \"$BRAVE_LOG\"\n"
	for _, name := range []string{"brave-origin", "brave-browser", "brave", "brave-browser-stable"} {
		if err := os.WriteFile(filepath.Join(bin, name), []byte(script), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(dir, "config"))
	t.Setenv("BRAVE_LOG", log)
	listed, err := braveContainerListTool(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	items := listed.(map[string]any)["containers"].([]braveContainer)
	if len(items) != 1 || items[0].Name != "Work" {
		t.Fatalf("containers=%#v", items)
	}
	opened, err := braveNewTabTool(context.Background(), map[string]any{"container": "Work", "url": "https://example.com/path"})
	if err != nil {
		t.Fatal(err)
	}
	if opened.(map[string]any)["grouped"] != false {
		t.Fatalf("expected ungrouped result: %#v", opened)
	}
	if _, err = braveNewTabTool(context.Background(), map[string]any{"container": "Work", "url": "file:///etc/passwd"}); err == nil {
		t.Fatal("unsafe URL scheme should fail")
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		if _, err := os.Stat(log); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("brave fake process did not write log")
		}
		time.Sleep(20 * time.Millisecond)
	}
}
