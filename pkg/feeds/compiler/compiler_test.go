package compiler

import (
	"log/slog"
	"testing"

	"m31labs.dev/canopy/pkg/feeds"
	"m31labs.dev/canopy/pkg/scope"
)

func TestParseColonFormat(t *testing.T) {
	output := []byte(`main.go:10:5: undefined: Foo
main.go:25:12: cannot use x as type y
other.go:5:1: some error
`)
	diags := parseColonFormat(output, "main.go", "go vet")
	if len(diags) != 2 {
		t.Fatalf("expected 2 diagnostics for main.go, got %d", len(diags))
	}
	if diags[0].Line != 10 {
		t.Errorf("diag[0].Line = %d, want 10", diags[0].Line)
	}
	if diags[0].Column != 5 {
		t.Errorf("diag[0].Column = %d, want 5", diags[0].Column)
	}
	if diags[0].Message != "undefined: Foo" {
		t.Errorf("diag[0].Message = %q", diags[0].Message)
	}
	if diags[0].Severity != "error" {
		t.Errorf("diag[0].Severity = %q, want error", diags[0].Severity)
	}
	if diags[0].Source != "go vet" || diags[0].File != "main.go" {
		t.Errorf("diag[0] source/file = %q/%q", diags[0].Source, diags[0].File)
	}
	if diags[1].Line != 25 {
		t.Errorf("diag[1].Line = %d, want 25", diags[1].Line)
	}
}

func TestParseColonFormatMalformedAndEmpty(t *testing.T) {
	output := []byte("\nnot a diagnostic\nmain.go:abc:1: bad line\nmain.go:3: missing col\n" +
		"/abs/path/main.go:7:2: absolute path\nother.go:8:1: different file\n")
	diags := parseColonFormat(output, "main.go", "mypy")
	if len(diags) != 1 {
		t.Fatalf("expected 1 diagnostic, got %d: %+v", len(diags), diags)
	}
	if diags[0].Line != 7 || diags[0].Message != "absolute path" {
		t.Errorf("unexpected diag %+v", diags[0])
	}

	if got := parseColonFormat(nil, "main.go", "mypy"); len(got) != 0 {
		t.Errorf("nil output: got %d diags", len(got))
	}
	if got := parseColonFormat([]byte(""), "", ""); len(got) != 0 {
		t.Errorf("empty output: got %d diags", len(got))
	}
}

func TestParseColonFormatWarning(t *testing.T) {
	output := []byte(`main.py:5:1: warning: unused import
`)
	diags := parseColonFormat(output, "main.py", "mypy")
	if len(diags) != 1 {
		t.Fatalf("expected 1 diagnostic, got %d", len(diags))
	}
	if diags[0].Severity != "warning" {
		t.Errorf("severity = %q, want warning", diags[0].Severity)
	}
	if diags[0].Message != "unused import" {
		t.Errorf("message = %q, want 'unused import'", diags[0].Message)
	}
}

func TestParseGoVetAndColonDiag(t *testing.T) {
	output := []byte("pkg/a.go:3:4: vet complaint\n")
	goDiags := parseGoVet(output, "pkg/a.go")
	if len(goDiags) != 1 || goDiags[0].Source != "go vet" {
		t.Errorf("parseGoVet = %+v", goDiags)
	}
	pyDiags := parseColonDiag([]byte("mod.py:1:1: warning: hint\n"), "mod.py")
	if len(pyDiags) != 1 || pyDiags[0].Source != "mypy" || pyDiags[0].Severity != "warning" {
		t.Errorf("parseColonDiag = %+v", pyDiags)
	}
}

func TestParseTSC(t *testing.T) {
	output := []byte(`app.ts(10,5): error TS2304: Cannot find name 'foo'
app.ts(20,1): warning TS6133: 'x' is declared but never used
other.ts(5,1): error TS1005: ';' expected
`)
	diags := parseTSC(output, "app.ts")
	if len(diags) != 2 {
		t.Fatalf("expected 2 diagnostics for app.ts, got %d", len(diags))
	}
	if diags[0].Line != 10 || diags[0].Severity != "error" {
		t.Errorf("diag[0] = line %d severity %q", diags[0].Line, diags[0].Severity)
	}
	if diags[0].Column != 5 || diags[0].Source != "tsc" || diags[0].Message != "Cannot find name 'foo'" {
		t.Errorf("diag[0] = %+v", diags[0])
	}
	if diags[1].Line != 20 || diags[1].Severity != "warning" {
		t.Errorf("diag[1] = line %d severity %q", diags[1].Line, diags[1].Severity)
	}
}

func TestParseTSCPathMatchingAndMalformed(t *testing.T) {
	output := []byte(`src/app.ts(3,1): error TS1: suffix match
other.ts(4,1): error TS1: different file
not a line
app.ts(x,1): error TS1: bad number
app.ts(5,1): info TS1: unsupported severity
`)
	diags := parseTSC(output, "app.ts")
	if len(diags) != 1 {
		t.Fatalf("expected 1 diagnostic, got %d: %+v", len(diags), diags)
	}
	if diags[0].Line != 3 || diags[0].File != "app.ts" {
		t.Errorf("diag = %+v", diags[0])
	}

	if got := parseTSC(nil, "app.ts"); len(got) != 0 {
		t.Errorf("nil output: got %d", len(got))
	}
}

func TestFeedName(t *testing.T) {
	f := &Feed{specs: map[string]*CompilerSpec{"go": {}}}
	if f.Name() != "compiler" {
		t.Errorf("Name() = %q", f.Name())
	}
	if f.Priority() != 60 {
		t.Errorf("Priority() = %d", f.Priority())
	}
}

func TestFeedSupports(t *testing.T) {
	f := &Feed{specs: map[string]*CompilerSpec{"go": {}, "python": {}}}
	if !f.Supports("go") {
		t.Error("should support go")
	}
	if !f.Supports("python") {
		t.Error("should support python")
	}
	if f.Supports("rust") {
		t.Error("should not support rust (not configured)")
	}
	empty := &Feed{}
	if empty.Supports("go") {
		t.Error("feed with no specs should support nothing")
	}
}

func TestFeedSkipsNoScope(t *testing.T) {
	graph := scope.NewGraph()
	f := &Feed{specs: map[string]*CompilerSpec{"go": {}}}
	err := f.Feed(graph, "main.go", nil, nil)
	if err != nil {
		t.Errorf("expected nil error, got %v", err)
	}
}

func TestFeedSkipsEmptyDefsAndUnsupportedLang(t *testing.T) {
	graph := scope.NewGraph()
	fs := scope.NewScope(scope.ScopeFile, nil)
	graph.AddFileScope("empty.go", fs)
	f := &Feed{specs: map[string]*CompilerSpec{"go": {}}}
	if err := f.Feed(graph, "empty.go", nil, nil); err != nil {
		t.Errorf("empty defs: %v", err)
	}

	fs2 := scope.NewScope(scope.ScopeFile, nil)
	fs2.AddDef(scope.Definition{Name: "X", Kind: scope.DefFunction,
		Loc: scope.Location{File: "lib.rs", StartLine: 1, EndLine: 2}})
	graph.AddFileScope("lib.rs", fs2)
	if err := f.Feed(graph, "lib.rs", nil, nil); err != nil {
		t.Errorf("unsupported lang: %v", err)
	}
}

func TestFeedRunsCompilerAndMapsDiagnostics(t *testing.T) {
	graph := scope.NewGraph()
	fs := scope.NewScope(scope.ScopeFile, nil)
	fs.AddDef(scope.Definition{Name: "A", Kind: scope.DefFunction,
		Loc: scope.Location{File: "main.go", StartLine: 1, EndLine: 5}})
	fs.AddDef(scope.Definition{Name: "B", Kind: scope.DefFunction,
		Loc: scope.Location{File: "main.go", StartLine: 10, EndLine: 12}})
	fs.AddDef(scope.Definition{Name: "C", Kind: scope.DefFunction,
		Loc: scope.Location{File: "main.go", StartLine: 20, EndLine: 25}})
	graph.AddFileScope("main.go", fs)

	spec := &CompilerSpec{
		Command: "sh",
		Args: []string{"-c", "echo 'main.go:2:1: boom'; echo 'main.go:11:3: warning: careful'; " +
			"echo 'main.go:99:1: outside'"},
		Languages: []string{"go"},
		Parser: func(output []byte, file string) []Diagnostic {
			return parseColonFormat(output, file, "go vet")
		},
	}
	f := &Feed{specs: map[string]*CompilerSpec{"go": spec}, logger: slog.Default()}
	ctx := &feeds.FeedContext{WorkspaceRoot: t.TempDir()}
	if err := f.Feed(graph, "main.go", nil, ctx); err != nil {
		t.Fatalf("Feed() error: %v", err)
	}

	diagsA, ok := scope.GetMeta[[]Diagnostic](&fs.Defs[0], "compiler.diagnostics")
	if !ok || len(diagsA) != 1 || diagsA[0].Message != "boom" {
		t.Errorf("A diagnostics = %+v ok=%v", diagsA, ok)
	}
	diagsB, ok := scope.GetMeta[[]Diagnostic](&fs.Defs[1], "compiler.diagnostics")
	if !ok || len(diagsB) != 1 || diagsB[0].Severity != "warning" || diagsB[0].Message != "careful" {
		t.Errorf("B diagnostics = %+v ok=%v", diagsB, ok)
	}
	if _, ok := scope.GetMeta[[]Diagnostic](&fs.Defs[2], "compiler.diagnostics"); ok {
		t.Error("C should have no diagnostics")
	}
}

func TestFeedNoDiagnosticsOutput(t *testing.T) {
	graph := scope.NewGraph()
	fs := scope.NewScope(scope.ScopeFile, nil)
	fs.AddDef(scope.Definition{Name: "A", Kind: scope.DefFunction,
		Loc: scope.Location{File: "main.go", StartLine: 1, EndLine: 5}})
	graph.AddFileScope("main.go", fs)

	spec := &CompilerSpec{
		Command: "sh",
		Args:    []string{"-c", "echo clean"},
		Parser: func(output []byte, file string) []Diagnostic {
			return parseColonFormat(output, file, "go vet")
		},
	}
	f := &Feed{specs: map[string]*CompilerSpec{"go": spec}}
	ctx := &feeds.FeedContext{WorkspaceRoot: t.TempDir()}
	if err := f.Feed(graph, "main.go", nil, ctx); err != nil {
		t.Fatalf("Feed() error: %v", err)
	}
	if _, ok := scope.GetMeta[[]Diagnostic](&fs.Defs[0], "compiler.diagnostics"); ok {
		t.Error("no diagnostics expected")
	}
}

func TestLangFromFile(t *testing.T) {
	tests := map[string]string{
		"main.go":   "go",
		"x.py":      "python",
		"x.pyi":     "python",
		"app.ts":    "typescript",
		"App.tsx":   "typescript",
		"lib.rs":    "rust",
		"util.c":    "c",
		"util.h":    "c",
		"README.md": "",
		"":          "",
	}
	for file, want := range tests {
		if got := langFromFile(file); got != want {
			t.Errorf("langFromFile(%q) = %q, want %q", file, got, want)
		}
	}
}

func TestDetect(t *testing.T) {
	// Detect depends on installed tools; it must not panic and must return
	// either nil or a feed whose Name/Priority are stable.
	f := Detect(nil)
	if f == nil {
		return
	}
	if f.Name() != "compiler" || f.Priority() != 60 {
		t.Errorf("unexpected detected feed identity")
	}
	for lang := range f.specs {
		if !f.Supports(lang) {
			t.Errorf("Supports(%q) = false for configured lang", lang)
		}
	}
}
