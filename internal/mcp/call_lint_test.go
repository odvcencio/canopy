package mcp

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"m31labs.dev/canopy/internal/lint"
)

const lintTestSource = "package sample\n\nfunc A() {}\n\nfunc B() { A() }\n"

func TestCallLintInlinePatternWorks(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "main.go"), []byte(lintTestSource), 0o644); err != nil {
		t.Fatal(err)
	}
	svc := NewService(dir, "")
	result, err := svc.Call("gts_lint", map[string]any{
		"path":    dir,
		"pattern": "(function_declaration name: (identifier) @violation)",
	})
	if err != nil {
		t.Fatalf("gts_lint inline pattern: %v", err)
	}
	violations := result.(map[string]any)["violations"].([]lint.Violation)
	if len(violations) != 2 {
		t.Fatalf("inline pattern violations = %d, want 2 (A and B)", len(violations))
	}
}

func TestCallLintRejectsWorkspaceEscape(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "main.go"), []byte(lintTestSource), 0o644); err != nil {
		t.Fatal(err)
	}
	outsideDir := t.TempDir()
	outside := filepath.Join(outsideDir, "secret.scm")
	if err := os.WriteFile(outside, []byte("(function_declaration) @violation\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	rel, err := filepath.Rel(dir, outside)
	if err != nil {
		t.Fatal(err)
	}

	svc := NewService(dir, "")
	for _, pattern := range []string{outside, rel} {
		_, err := svc.Call("gts_lint", map[string]any{"path": dir, "pattern": pattern})
		if err == nil || !strings.Contains(err.Error(), "outside the workspace") {
			t.Fatalf("pattern %q: err = %v, want outside-the-workspace rejection", pattern, err)
		}
	}
}

func TestCallLintEmptyViolationsEncodeAsArray(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "main.go"), []byte(lintTestSource), 0o644); err != nil {
		t.Fatal(err)
	}
	svc := NewService(dir, "")
	result, err := svc.Call("gts_lint", map[string]any{
		"path":    dir,
		"pattern": "(type_declaration) @violation",
	})
	if err != nil {
		t.Fatalf("gts_lint: %v", err)
	}
	raw, err := json.Marshal(result)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"violations":[]`) {
		t.Fatalf("empty violations must encode as [], got %s", raw)
	}
}
