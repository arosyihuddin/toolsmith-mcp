package controlplane

import (
	"context"
	"testing"
)

func TestSectionPermissionChangeClearsPerToolOverrides(t *testing.T) {
	m, _ := testManager(t)
	ctx := context.Background()
	blocked := Block
	if err := m.SetTool(ctx, "project_todo", nil, &blocked, nil); err != nil {
		t.Fatal(err)
	}
	before, err := m.Policy(ctx, "project_todo", "high")
	if err != nil {
		t.Fatal(err)
	}
	if before.PermissionOverride == nil || *before.PermissionOverride != Block {
		t.Fatalf("override not applied: %+v", before)
	}
	if err = m.SetSection(ctx, EditDelete, Allow, nil, map[string]string{"project_todo": "high", "project_summary": "high", "read_file": "low"}); err != nil {
		t.Fatal(err)
	}
	after, err := m.Policy(ctx, "project_todo", "high")
	if err != nil {
		t.Fatal(err)
	}
	if after.PermissionOverride != nil || after.Permission != Allow {
		t.Fatalf("section update retained per-tool override: %+v", after)
	}
	read, err := m.Policy(ctx, "read_file", "low")
	if err != nil {
		t.Fatal(err)
	}
	if read.PermissionOverride != nil {
		t.Fatalf("unrelated section override changed unexpectedly: %+v", read)
	}
}
