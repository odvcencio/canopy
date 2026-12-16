package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestStructuralGrepSinglePassIgnoresAndLangFilter(t *testing.T) {
	dir := t.TempDir()
	files := map[string]string{
		".canopyignore": "ignored/\n",
		"a.go": `package sample

import "fmt"

func A() {
	fmt.Println("hello")
}
`,
		"b.go": `package sample

import "fmt"

func B(msg string) {
	fmt.Println(msg)
}
`,
		"ignored/skip.go": `package ignored

import "fmt"

func Skip() {
	fmt.Println("ignored")
}
`,
		"vendor/dep/dep.go": `package dep

import "fmt"

func Dep() {
	fmt.Println("vendor")
}
`,
		"script.py": `def hello():
    print("python")
`,
	}
	for rel, content := range files {
		full := filepath.Join(dir, rel)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	out, err := executeStructuralGrep("fmt.Println($X)", dir, "go", "", "", 100)
	if err != nil {
		t.Fatalf("executeStructuralGrep: %v", err)
	}
	if out.stats.compiledLanguages != 1 {
		t.Fatalf("expected query compiled once for go, got compiledLanguages=%d", out.stats.compiledLanguages)
	}
	// Only a.go and b.go should be parsed (ignored/, vendor/, and script.py skipped).
	if out.stats.parsedFiles != 2 {
		t.Fatalf("expected exactly 2 parsed files (a.go, b.go), got parsedFiles=%d", out.stats.parsedFiles)
	}
	if len(out.matches) != 2 {
		t.Fatalf("expected 2 matches, got %d: %+v", len(out.matches), out.matches)
	}
	if out.matches[0].File != "a.go" || out.matches[0].Text != `fmt.Println("hello")` || out.matches[0].Captures["X"] == "" {
		t.Errorf("unexpected first match: %+v", out.matches[0])
	}
	if out.matches[1].File != "b.go" || out.matches[1].Text != `fmt.Println(msg)` || out.matches[1].Captures["X"] == "" {
		t.Errorf("unexpected second match: %+v", out.matches[1])
	}
}

func TestStructuralGrepWhereAndRewrite(t *testing.T) {
	dir := t.TempDir()
	src := `package sample

func Run(a, b error) {
	_ = a.Unwrap()
	_ = b.Unwrap()
}
`
	if err := os.WriteFile(filepath.Join(dir, "main.go"), []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}

	out, err := executeStructuralGrep("$ERR.Unwrap()", dir, "go", `matches($ERR, "^a$")`, "$ERR.Error()", 100)
	if err != nil {
		t.Fatalf("executeStructuralGrep: %v", err)
	}
	if len(out.matches) != 1 {
		t.Fatalf("expected 1 filtered match, got %d: %+v", len(out.matches), out.matches)
	}
	if out.matches[0].Captures["ERR"] != "a" {
		t.Fatalf("expected capture ERR=a, got %+v", out.matches[0].Captures)
	}
	if len(out.rewriteEdits) != 1 || len(out.rewriteEdits[0].Edits) != 1 {
		t.Fatalf("expected 1 rewrite edit, got %+v", out.rewriteEdits)
	}
	gotRepl := string(out.rewriteEdits[0].Edits[0].Replacement)
	if gotRepl != "a.Error()" {
		t.Errorf("replacement = %q, want %q", gotRepl, "a.Error()")
	}
}
