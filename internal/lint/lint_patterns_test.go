package lint

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"m31labs.dev/canopy/pkg/index"
)

func TestEvaluatePatternsWithOptionsLangAndMetadata(t *testing.T) {
	dir := t.TempDir()
	files := map[string]string{
		"a.go": `package sample

func Foo() {}
`,
		"b.go": `package sample

func Bar() {}
`,
		"c.py": `def baz():
    return 1
`,
	}
	for name, content := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	patternPath := filepath.Join(dir, "go_funcs.scm")
	patternSrc := `; id: go/func-decl
; message: matched go function
; lang: go
(function_declaration name: (identifier) @violation)
`
	if err := os.WriteFile(patternPath, []byte(patternSrc), 0o644); err != nil {
		t.Fatal(err)
	}
	pat, err := LoadQueryPattern(patternPath)
	if err != nil {
		t.Fatalf("LoadQueryPattern: %v", err)
	}
	if pat.Language != "go" {
		t.Fatalf("expected Language=%q from metadata, got %q", "go", pat.Language)
	}

	idx, err := index.NewBuilder().BuildPath(dir)
	if err != nil {
		t.Fatalf("BuildPath: %v", err)
	}

	violations, err := EvaluatePatternsWithOptions(idx, []QueryPattern{pat}, PatternOptions{
		Lang:    "go",
		Workers: 2,
		Timeout: 2 * time.Second,
	})
	if err != nil {
		t.Fatalf("EvaluatePatternsWithOptions: %v", err)
	}
	if len(violations) != 2 {
		t.Fatalf("expected 2 violations across a.go and b.go, got %d: %+v", len(violations), violations)
	}

	// Filtering to python with a Go-only pattern yields 0 violations cleanly.
	pyViolations, err := EvaluatePatternsWithOptions(idx, []QueryPattern{pat}, PatternOptions{
		Lang: "python",
	})
	if err != nil {
		t.Fatalf("EvaluatePatternsWithOptions python: %v", err)
	}
	if len(pyViolations) != 0 {
		t.Fatalf("expected 0 violations for python filter, got %+v", pyViolations)
	}
}

func TestEvaluatePatternsInvalidQueryScopedErrors(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "a.go"), []byte("package sample\n\nfunc Foo() {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	idx, err := index.NewBuilder().BuildPath(dir)
	if err != nil {
		t.Fatalf("BuildPath: %v", err)
	}

	// Pattern explicitly scoped to go with an invalid query must error.
	scoped := QueryPattern{ID: "bad/scoped", Query: "(function_declaration", Language: "go"}
	if _, err := EvaluatePatternsWithOptions(idx, []QueryPattern{scoped}, PatternOptions{}); err == nil {
		t.Fatal("expected compile error for language-scoped invalid pattern")
	}

	// Caller language filter with an unscoped invalid pattern must also error.
	unscoped := QueryPattern{ID: "bad/unscoped", Query: "(function_declaration"}
	if _, err := EvaluatePatternsWithOptions(idx, []QueryPattern{unscoped}, PatternOptions{Lang: "go"}); err == nil {
		t.Fatal("expected compile error for invalid pattern under explicit language filter")
	}

	// Unscoped invalid pattern without a filter is skipped silently.
	if v, err := EvaluatePatternsWithOptions(idx, []QueryPattern{unscoped}, PatternOptions{}); err != nil || len(v) != 0 {
		t.Fatalf("unscoped invalid pattern: violations=%v err=%v, want none and nil", v, err)
	}
}

func TestEvaluatePatternsTimeoutSkipsSafely(t *testing.T) {
	dir := t.TempDir()
	var sb strings.Builder
	sb.WriteString("package big\n\nfunc Huge(x int) int {\n")
	for i := range 2500 {
		fmt.Fprintf(&sb, "\tif x == %d { x += %d }\n", i, i+1)
	}
	sb.WriteString("\treturn x\n}\n")
	if err := os.WriteFile(filepath.Join(dir, "huge.go"), []byte(sb.String()), 0o644); err != nil {
		t.Fatal(err)
	}

	idx, err := index.NewBuilder().BuildPath(dir)
	if err != nil {
		t.Fatalf("BuildPath: %v", err)
	}
	pat := QueryPattern{
		ID:       "go/if",
		Query:    "(if_statement) @violation",
		Language: "go",
	}
	violations, err := EvaluatePatternsWithOptions(idx, []QueryPattern{pat}, PatternOptions{
		Lang:    "go",
		Timeout: 1 * time.Microsecond,
	})
	if err != nil {
		t.Fatalf("EvaluatePatternsWithOptions with tiny timeout errored: %v", err)
	}
	if len(violations) != 0 {
		t.Fatalf("expected timed-out file to be skipped cleanly with 0 violations, got %d", len(violations))
	}
}
