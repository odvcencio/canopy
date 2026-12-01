package mcp

import (
	"os"
	"path/filepath"
	"testing"
)

func TestMCPGrepStructuralPatternAndSexp(t *testing.T) {
	dir := t.TempDir()
	goSrc := `package sample

import "fmt"

func Greet(name string) {
	fmt.Println("hi")
	fmt.Println(name)
}
`
	pySrc := `def greet(name):
    print(name)
`
	if err := os.WriteFile(filepath.Join(dir, "main.go"), []byte(goSrc), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "main.py"), []byte(pySrc), 0o644); err != nil {
		t.Fatal(err)
	}

	svc := NewService(dir, "")

	// 1. Structural code pattern with metavariable capture + lang filter.
	resRaw, err := svc.Call("gts_grep", map[string]any{
		"pattern": "fmt.Println($X)",
		"lang":    "go",
	})
	if err != nil {
		t.Fatalf("gts_grep pattern failed: %v", err)
	}
	res := resRaw.(map[string]any)
	if res["mode"] != "structural" {
		t.Fatalf("expected mode=structural, got %v", res["mode"])
	}
	if res["count"].(int) != 2 {
		t.Fatalf("expected 2 structural matches, got %v (%+v)", res["count"], res["matches"])
	}
	matches := res["matches"].([]mcpStructuralMatch)
	if matches[0].Text != `fmt.Println("hi")` || matches[1].Text != `fmt.Println(name)` {
		t.Fatalf("unexpected matches: %+v", matches)
	}
	if matches[0].Captures["X"] == "" || matches[1].Captures["X"] == "" {
		t.Fatalf("expected non-empty X captures: %+v", matches)
	}

	// 2. Structural pattern with where clause.
	whereRaw, err := svc.Call("gts_grep", map[string]any{
		"pattern": "fmt.Println($X)",
		"lang":    "go",
		"where":   `matches($X, "name")`,
	})
	if err != nil {
		t.Fatalf("gts_grep pattern+where failed: %v", err)
	}
	if whereRaw.(map[string]any)["count"].(int) != 1 {
		t.Fatalf("expected 1 where-filtered match, got %+v", whereRaw)
	}

	// 3. Raw S-expression mode via sexp parameter.
	sexpRaw, err := svc.Call("gts_grep", map[string]any{
		"sexp": "(function_declaration name: (identifier) @fn)",
		"lang": "go",
	})
	if err != nil {
		t.Fatalf("gts_grep sexp failed: %v", err)
	}
	sexpRes := sexpRaw.(map[string]any)
	if sexpRes["mode"] != "sexp" || sexpRes["count"].(int) != 1 {
		t.Fatalf("unexpected sexp result: %+v", sexpRes)
	}

	// 4. Mutual exclusion validation.
	if _, err := svc.Call("gts_grep", map[string]any{}); err == nil {
		t.Fatal("expected error when none of selector/pattern/sexp is provided")
	}
	if _, err := svc.Call("gts_grep", map[string]any{"selector": "function_definition", "pattern": "fmt.Println($X)"}); err == nil {
		t.Fatal("expected error when both selector and pattern are provided")
	}

	// 5. gts_query with lang filter produces zero language errors on polyglot repo.
	qRaw, err := svc.Call("gts_query", map[string]any{
		"pattern": "(function_declaration name: (identifier) @fn)",
		"lang":    "go",
	})
	if err != nil {
		t.Fatalf("gts_query lang=go failed: %v", err)
	}
	qMap := qRaw.(map[string]any)
	if qMap["count"].(int) != 1 {
		t.Fatalf("expected 1 Go query capture, got %+v", qMap)
	}
}
