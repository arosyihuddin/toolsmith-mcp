package processutil

import (
	"strings"
	"testing"
)

func TestBuildScopedCommandUsesToolsmithTransientScope(t *testing.T) {
	scoped := BuildScopedCommand("/bin/bash", []string{"-lc", "echo $HOME"}, "Agent bash", []string{"PATH=/usr/bin", "HOME=/tmp"}, "toolsmith-cmd-fixture.scope", []string{"--expand-environment=no"})
	if scoped.Command != "systemd-run" || scoped.Unit != "toolsmith-cmd-fixture.scope" {
		t.Fatalf("scope command=%#v", scoped)
	}
	joined := strings.Join(scoped.Args, " ")
	for _, want := range []string{"--user --scope --quiet --collect", "--expand-environment=no", "--unit toolsmith-cmd-fixture.scope", "--description Agent bash: echo $HOME", "-- /bin/bash -lc echo $HOME"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("scope args missing %q: %s", want, joined)
		}
	}
	if !strings.Contains(strings.Join(scoped.Env, " "), "DBUS_SESSION_BUS_ADDRESS=unix:path=/run/user/") {
		t.Fatalf("user bus environment missing: %#v", scoped.Env)
	}
}
func TestInScopeCanBeDisabledWithoutChangingCommand(t *testing.T) {
	t.Setenv("TOOLSMITH_SCOPE_COMMANDS", "0")
	scoped := InScope("/bin/sh", []string{"-lc", "true"}, "Agent bash", []string{"PATH=/bin"})
	if scoped.Command != "/bin/sh" || scoped.Unit != "" || len(scoped.Args) != 2 {
		t.Fatalf("disabled scope=%#v", scoped)
	}
}
