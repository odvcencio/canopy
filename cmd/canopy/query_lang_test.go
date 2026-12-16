package main

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"m31labs.dev/canopy/pkg/index"
)

func TestQueryLangFilterSkipsOtherLanguages(t *testing.T) {
	dir := t.TempDir()
	files := map[string]string{
		"a.go": `package sample

func Alpha() {}
func Beta() {}
`,
		"b.go": `package sample

func Gamma() {}
`,
		"other.py": `def py_func():
    return 1
`,
	}
	for name, content := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	idx, err := index.NewBuilder().BuildPath(dir)
	if err != nil {
		t.Fatalf("BuildPath: %v", err)
	}

	// Go-specific node type: without lang filter python fails to compile;
	// with langFilter="go" python is skipped so languageErrors is empty.
	qr := runQueryAcrossFilesWithOptions(idx, "(function_declaration name: (identifier) @fn)", nil, 100, "go", 2*time.Second)
	if len(qr.languageErrors) != 0 {
		t.Fatalf("expected 0 language errors when filtered to go, got %+v", qr.languageErrors)
	}
	if len(qr.results) != 3 {
		t.Fatalf("expected 3 Go function captures, got %d: %+v", len(qr.results), qr.results)
	}
	for _, r := range qr.results {
		if r.Language != "go" {
			t.Errorf("unexpected language %q in filtered query result", r.Language)
		}
	}

	// Verify CLI flag wiring on newQueryCmd.
	if err := runQuery([]string{"--lang", "go", "--count", "(function_declaration name: (identifier) @fn)", dir}); err != nil {
		t.Fatalf("runQuery --lang go failed: %v", err)
	}
}
