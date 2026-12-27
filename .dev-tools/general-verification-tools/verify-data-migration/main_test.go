package main

import (
	"context"
	"strings"
	"testing"
)

func TestRunRejectsUnsupportedMode(t *testing.T) {
	err := run(context.Background(), []string{"-mode", "unknown"})
	if err == nil {
		t.Fatal("expected error for unsupported mode")
	}
	if !strings.Contains(err.Error(), supportedMode) {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestRunRejectsInvalidRepoRoot(t *testing.T) {
	err := run(context.Background(), []string{"-root", t.TempDir()})
	if err == nil {
		t.Fatal("expected error for directory missing go.mod and fw-app.json")
	}
}
