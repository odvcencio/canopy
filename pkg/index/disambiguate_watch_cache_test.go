package index

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"m31labs.dev/canopy/pkg/ignore"
	"m31labs.dev/canopy/pkg/model"
)

func TestDisambiguateExtension_AllSevenCollisions(t *testing.T) {
	cases := []struct {
		name    string
		file    string
		content string
		want    string
	}{
		{"fs_fsharp", "Worker.fs", "module App.Worker\nlet run x = x + 1\n", "fsharp"},
		{"fs_forth", "stack.fs", "\\ Forth words\n: DOUBLE DUP + ;\nVARIABLE counter\n", "forth"},
		{"m_objc", "Worker.m", "#import \"Worker.h\"\n@implementation Worker\n- (void)run {}\n@end\n", "objc"},
		{"m_matlab", "compute.m", "% MATLAB script\nfunction y = compute(x)\n    y = x + 1;\nend\n", "matlab"},
		{"m_wolfram", "pkg.m", "BeginPackage[\"MyPkg`\"]\n(* Wolfram package *)\nf[x_] := x^2\nEndPackage[]\n", "wolfram"},
		{"h_c", "util.h", "#ifndef UTIL_H\n#define UTIL_H\nint helper(int x);\n#endif\n", "c"},
		{"h_cpp", "worker.h", "#pragma once\nnamespace app {\nclass Worker {\npublic:\n    void run();\n};\n}\n", "cpp"},
		{"hh_cpp", "vec.hh", "#include <vector>\nnamespace m { class Vec {}; }\n", "cpp"},
		{"hh_hack", "Worker.hh", "<?hh\nclass Worker { public function run(): void {} }\n", "hack"},
		{"v_vlang", "app.v", "module main\npub fn helper() {}\nfn main() { helper() }\n", "v"},
		{"v_verilog", "alu.v", "`timescale 1ns/1ps\nmodule alu(input wire a, output reg y);\n  always @(*) y = a;\nendmodule\n", "verilog"},
		{"pl_perl", "tool.pl", "#!/usr/bin/perl\nuse strict;\nuse warnings;\nsub run { my $x = 1; }\n", "perl"},
		{"pl_prolog", "rules.pl", "% Prolog facts\nparent(alice, bob).\nancestor(X, Y) :- parent(X, Y).\n", "prolog"},
		{"pp_puppet", "init.pp", "class webserver {\n  package { 'nginx': ensure => installed }\n}\n", "puppet"},
		{"pp_pascal", "hello.pp", "program Hello;\nprocedure Run;\nbegin\n  x := 1;\nend.\n", "pascal"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := DisambiguateExtension(tc.file, []byte(tc.content))
			if got != tc.want {
				t.Fatalf("DisambiguateExtension(%q) = %q, want %q", tc.file, got, tc.want)
			}
		})
	}
}

func TestBuildPath_DisambiguatesCollidingExtensionsEndToEnd(t *testing.T) {
	dir := t.TempDir()
	files := map[string]string{
		"Worker.fs":  "module App.Worker\nlet helper x = x + 1\nlet run x = helper x\n",
		"Worker.m":   "#import <Foundation/Foundation.h>\n@implementation Worker\n- (void)run { [self helper]; }\n- (void)helper {}\n@end\n",
		"calc.m":     "% MATLAB function\nfunction y = calc(x)\n    y = x + 1;\nend\n",
		"header.h":   "#pragma once\nnamespace app {\nclass HeaderClass {\npublic:\n    void run() {}\n};\n}\n",
		"c_util.h":   "int c_helper(int x) { return x; }\n",
		"service.hh": "<?hh\nclass HackService { public function run(): void {} }\n",
		"mod.v":      "fn v_helper() {}\nfn main() { v_helper() }\n",
		"init.pp":    "class nginx {\n  package { 'nginx': ensure => present }\n}\n",
	}
	for name, body := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	builder := NewBuilder()
	idx, err := builder.BuildPath(dir)
	if err != nil {
		t.Fatalf("BuildPath: %v", err)
	}
	if len(idx.Errors) != 0 {
		t.Fatalf("unexpected parse errors: %+v", idx.Errors)
	}

	wantLang := map[string]string{
		"Worker.fs":  "fsharp",
		"Worker.m":   "objc",
		"calc.m":     "matlab",
		"header.h":   "cpp",
		"c_util.h":   "c",
		"service.hh": "hack",
		"mod.v":      "v",
		"init.pp":    "puppet",
	}
	gotLang := map[string]string{}
	for _, f := range idx.Files {
		gotLang[f.Path] = f.Language
		if len(f.Symbols) == 0 {
			t.Errorf("expected >0 symbols for disambiguated file %s (%s)", f.Path, f.Language)
		}
	}
	for path, want := range wantLang {
		if got := gotLang[path]; got != want {
			t.Errorf("file %s indexed as %q, want %q (all=%v)", path, got, want, gotLang)
		}
	}
}

func TestApplyWatchChanges_PreservesConfigHashesAndRespectsIgnores(t *testing.T) {
	root := t.TempDir()
	mainPath := filepath.Join(root, "main.go")
	vendorPath := filepath.Join(root, "vendor", "dep.go")
	ignoredPath := filepath.Join(root, "generated", "gen.go")

	if err := os.MkdirAll(filepath.Dir(vendorPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(ignoredPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(mainPath, []byte("package app\nfunc A() {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(vendorPath, []byte("package dep\nfunc Dep() {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(ignoredPath, []byte("package gen\nfunc Gen() {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	builder := NewBuilder()
	builder.SetIgnore(ignore.ParsePatterns([]string{"generated/**"}))
	wantHashes := map[string]string{".canopyignore": "abc123"}
	builder.SetConfigHashes(wantHashes)

	base, _, err := builder.BuildPathIncremental(context.Background(), root, nil)
	if err != nil {
		t.Fatalf("BuildPathIncremental: %v", err)
	}
	if base.FileCount() != 1 {
		t.Fatalf("expected 1 initial file, got %d", base.FileCount())
	}

	// Mutate main.go and fire watch events for main.go, vendor/dep.go, and generated/gen.go.
	if err := os.WriteFile(mainPath, []byte("package app\nfunc A() {}\nfunc B() {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	state := NewWatchState()
	defer state.Release()

	next, stats, err := builder.ApplyWatchChanges(base, []string{mainPath, vendorPath, ignoredPath}, state, WatchUpdateOptions{SubfileIncremental: true})
	if err != nil {
		t.Fatalf("ApplyWatchChanges: %v", err)
	}
	if stats.ParsedFiles != 1 {
		t.Fatalf("expected only main.go parsed (ParsedFiles=1), got %+v", stats)
	}
	if next.FileCount() != 1 || next.Files[0].Path != "main.go" {
		t.Fatalf("expected vendor/ and generated/ skipped; files=%+v", next.Files)
	}
	if !reflect.DeepEqual(next.ConfigHashes, wantHashes) {
		t.Fatalf("ConfigHashes lost during ApplyWatchChanges: got=%v want=%v", next.ConfigHashes, wantHashes)
	}
}

func TestWatchState_LRUCapEvictsLeastRecentlyUsed(t *testing.T) {
	root := t.TempDir()
	builder := NewBuilder()
	for i := 0; i < 4; i++ {
		p := filepath.Join(root, fmt.Sprintf("f%d.go", i))
		if err := os.WriteFile(p, []byte(fmt.Sprintf("package p\nfunc F%d() {}\n", i)), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	current, _, err := builder.BuildPathIncremental(context.Background(), root, nil)
	if err != nil {
		t.Fatal(err)
	}

	state := NewWatchStateWithLimit(2)
	defer state.Release()

	for i := 0; i < 4; i++ {
		p := filepath.Join(root, fmt.Sprintf("f%d.go", i))
		current, _, err = builder.ApplyWatchChanges(current, []string{p}, state, WatchUpdateOptions{SubfileIncremental: true})
		if err != nil {
			t.Fatalf("ApplyWatchChanges f%d.go: %v", i, err)
		}
		if state.Len() > 2 {
			t.Fatalf("WatchState exceeded LRU limit 2: got %d", state.Len())
		}
	}
	if state.Len() != 2 {
		t.Fatalf("expected WatchState Len=2, got %d", state.Len())
	}
	if _, ok := state.get("f0.go"); ok {
		t.Fatal("expected oldest entry f0.go to have been evicted")
	}
	if _, ok := state.get("f1.go"); ok {
		t.Fatal("expected second-oldest entry f1.go to have been evicted")
	}
	if _, ok := state.get("f2.go"); !ok {
		t.Fatal("expected f2.go to remain in LRU cache")
	}
	if _, ok := state.get("f3.go"); !ok {
		t.Fatal("expected f3.go to remain in LRU cache")
	}
}

func TestCacheSaveCompactJSONAndLoadLegacyIndented(t *testing.T) {
	dir := t.TempDir()
	idx := &model.Index{
		Version:     schemaVersion,
		Root:        "/repo",
		GeneratedAt: time.Unix(1700000000, 0).UTC(),
		Files: []model.FileSummary{
			{
				Path:     "main.go",
				Language: "go",
				Symbols: []model.Symbol{
					{File: "main.go", Kind: "function_definition", Name: "Main", StartLine: 1, EndLine: 3},
				},
				References: []model.Reference{
					{File: "main.go", Kind: "reference.call", Name: "Run", Qualifier: "svc", StartLine: 2, EndLine: 2},
				},
			},
		},
	}

	compactPath := filepath.Join(dir, "compact.json")
	if err := Save(compactPath, idx); err != nil {
		t.Fatalf("Save: %v", err)
	}
	raw, err := os.ReadFile(compactPath)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(raw, []byte("\n  ")) {
		t.Fatalf("expected compact JSON without indentation, got:\n%s", string(raw))
	}
	loadedCompact, err := Load(compactPath)
	if err != nil {
		t.Fatalf("Load compact: %v", err)
	}
	if !reflect.DeepEqual(loadedCompact, idx) {
		t.Fatalf("compact round-trip mismatch: got=%+v want=%+v", loadedCompact, idx)
	}

	// Verify legacy pretty-printed indented JSON still decodes cleanly.
	indentedBytes, err := json.MarshalIndent(idx, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	legacyPath := filepath.Join(dir, "legacy.json")
	if err := os.WriteFile(legacyPath, indentedBytes, 0o644); err != nil {
		t.Fatal(err)
	}
	loadedLegacy, err := Load(legacyPath)
	if err != nil {
		t.Fatalf("Load legacy indented: %v", err)
	}
	if !reflect.DeepEqual(loadedLegacy, idx) {
		t.Fatalf("legacy indented round-trip mismatch: got=%+v want=%+v", loadedLegacy, idx)
	}
}
