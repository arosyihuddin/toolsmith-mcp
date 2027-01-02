package main

import (
	"strings"
	"testing"
)

func TestStartupMessageIsUserFacingAndImplementationNeutral(t *testing.T) {
	got := startupMessage("127.0.0.1:48765")
	if got != "Toolsmith server listening on 127.0.0.1:48765" {
		t.Fatalf("startup message = %q", got)
	}
	if strings.Contains(strings.ToLower(got), "go") {
		t.Fatalf("startup message exposes implementation label: %q", got)
	}
}
