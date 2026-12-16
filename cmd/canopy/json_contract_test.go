package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"

	"github.com/spf13/cobra"
	"m31labs.dev/canopy/pkg/model"
	"m31labs.dev/canopy/pkg/xref"
)

// captureContractStdout runs fn with os.Stdout redirected to a pipe
// (emitJSON and fmt.Println write there directly, not to cobra's
// output) and returns everything written.
func captureContractStdout(t *testing.T, fn func() error) string {
	t.Helper()
	originalStdout := os.Stdout
	readPipe, writePipe, err := os.Pipe()
	if err != nil {
		t.Fatalf("os.Pipe: %v", err)
	}
	os.Stdout = writePipe
	runErr := fn()
	_ = writePipe.Close()
	os.Stdout = originalStdout
	var buf bytes.Buffer
	if _, err := buf.ReadFrom(readPipe); err != nil {
		t.Fatalf("ReadFrom: %v", err)
	}
	if runErr != nil {
		t.Fatalf("command failed: %v (output: %s)", runErr, buf.String())
	}
	return buf.String()
}

// runContractCmd executes a freshly built cobra command with args,
// capturing its stdout.
func runContractCmd(t *testing.T, cmd *cobra.Command, args []string) string {
	t.Helper()
	cmd.SilenceUsage = true
	cmd.SilenceErrors = true
	cmd.SetArgs(args)
	return captureContractStdout(t, cmd.Execute)
}

func decodeContractObject(t *testing.T, raw string) map[string]any {
	t.Helper()
	var obj map[string]any
	if err := json.Unmarshal([]byte(raw), &obj); err != nil {
		t.Fatalf("decode JSON object %q: %v", raw, err)
	}
	return obj
}

func sortedMapKeys(m map[string]any) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// assertExactKeys pins the full top-level field-name set of a JSON
// object: adding or renaming a field must be a deliberate test change.
func assertExactKeys(t *testing.T, obj map[string]any, want ...string) {
	t.Helper()
	sortedWant := append([]string(nil), want...)
	sort.Strings(sortedWant)
	if got := sortedMapKeys(obj); !reflect.DeepEqual(got, sortedWant) {
		t.Fatalf("JSON keys = %v, want exactly %v (object: %v)", got, sortedWant, obj)
	}
}

func assertHasKeys(t *testing.T, obj map[string]any, want ...string) {
	t.Helper()
	for _, key := range want {
		if _, ok := obj[key]; !ok {
			t.Fatalf("JSON object missing key %q (keys: %v)", key, sortedMapKeys(obj))
		}
	}
}

func assertArrayLen(t *testing.T, obj map[string]any, key string, want int) []any {
	t.Helper()
	arr, ok := obj[key].([]any)
	if !ok {
		t.Fatalf("key %q is %T, want JSON array", key, obj[key])
	}
	if len(arr) != want {
		t.Fatalf("key %q has %d elements, want %d (%v)", key, len(arr), want, arr)
	}
	return arr
}

// writeContractProject builds the shared sample project:
//
//	A (called by B twice and C once), Dead1, Dead2 (dead), B (called by
//	main), C (dead), main (entrypoint).
//
// Facts pinned by the contract tests: refs A = 3, dead functions = 3
// (Dead1, Dead2, C) out of 5 scanned non-entrypoint functions.
func writeContractProject(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	source := `package sample

func A() {}
func Dead1() {}
func Dead2() {}

func B() {
	A()
	A()
}

func C() {
	A()
}

func main() {
	B()
}
`
	if err := os.WriteFile(filepath.Join(dir, "main.go"), []byte(source), 0o644); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	return dir
}

func TestJSONContractImpact(t *testing.T) {
	dir := writeContractProject(t)
	raw := runContractCmd(t, newImpactCmd(), []string{"--changed=A", "--json", dir})
	obj := decodeContractObject(t, raw)
	assertExactKeys(t, obj, "changed", "affected", "affected_files", "total_affected")
	if obj["total_affected"] == float64(0) {
		t.Fatalf("impact of A must report affected symbols, got %s", raw)
	}
	affected := obj["affected"].([]any)
	if len(affected) == 0 {
		t.Fatalf("affected must be non-empty: %s", raw)
	}
	first, ok := affected[0].(map[string]any)
	if !ok {
		t.Fatalf("affected[0] is %T, want object", affected[0])
	}
	assertExactKeys(t, first, "name", "file", "kind", "start_line", "end_line", "distance", "risk")
}

func TestJSONContractCalls(t *testing.T) {
	dir := writeContractProject(t)

	raw := runContractCmd(t, newCallgraphCmd(), []string{"main", dir, "--json"})
	obj := decodeContractObject(t, raw)
	assertExactKeys(t, obj, "roots", "nodes", "edges", "depth", "reverse", "unresolved_call_count")
	if obj["depth"] != float64(2) || obj["reverse"] != false {
		t.Fatalf("depth/reverse = %v/%v, want 2/false", obj["depth"], obj["reverse"])
	}
	edges := assertArrayLen(t, obj, "edges", 2)
	edge, ok := edges[0].(map[string]any)
	if !ok {
		t.Fatalf("edges[0] is %T, want object", edges[0])
	}
	assertHasKeys(t, edge, "caller", "callee", "resolution", "count")
	for _, side := range []string{"caller", "callee"} {
		def, ok := edge[side].(map[string]any)
		if !ok {
			t.Fatalf("edge.%s is %T, want Definition object", side, edge[side])
		}
		assertHasKeys(t, def, "id", "file", "package", "kind", "name", "start_line", "end_line", "callable")
	}
	roots := assertArrayLen(t, obj, "roots", 1)

	countRaw := runContractCmd(t, newCallgraphCmd(), []string{"main", dir, "--json", "--count"})
	countObj := decodeContractObject(t, countRaw)
	assertExactKeys(t, countObj, "root_count", "node_count", "edge_count", "unresolved_call_count")
	if countObj["edge_count"] != float64(2) || countObj["root_count"] != float64(1) {
		t.Fatalf("count shape = %s, want root_count=1 edge_count=2", countRaw)
	}
	_ = roots
}

func TestJSONContractDead(t *testing.T) {
	dir := writeContractProject(t)

	t.Run("plain", func(t *testing.T) {
		raw := captureContractStdout(t, func() error {
			return runDead([]string{dir, "--kind", "function", "--json"})
		})
		obj := decodeContractObject(t, raw)
		assertExactKeys(t, obj, "kind", "scanned", "count", "matches")
		if obj["kind"] != "function" || obj["count"] != float64(3) || obj["scanned"] != float64(5) {
			t.Fatalf("dead summary = %s, want kind=function scanned=5 count=3", raw)
		}
		matches := assertArrayLen(t, obj, "matches", 3)
		first, ok := matches[0].(map[string]any)
		if !ok {
			t.Fatalf("matches[0] is %T, want object", matches[0])
		}
		assertHasKeys(t, first, "file", "package", "kind", "name", "start_line", "end_line", "incoming", "outgoing")
		if first["name"] != "Dead1" || first["incoming"] != float64(0) {
			t.Fatalf("matches[0] = %v, want dead Dead1 with incoming=0", first)
		}
	})

	t.Run("count", func(t *testing.T) {
		raw := captureContractStdout(t, func() error {
			return runDead([]string{dir, "--kind", "function", "--json", "--count"})
		})
		obj := decodeContractObject(t, raw)
		assertExactKeys(t, obj, "count", "scanned")
		if obj["count"] != float64(3) || obj["scanned"] != float64(5) {
			t.Fatalf("dead --count = %s, want count=3 scanned=5", raw)
		}
	})

	t.Run("limit", func(t *testing.T) {
		raw := captureContractStdout(t, func() error {
			return runDead([]string{dir, "--kind", "function", "--json", "--limit", "2"})
		})
		obj := decodeContractObject(t, raw)
		assertExactKeys(t, obj, "kind", "scanned", "count", "truncated", "matches")
		if obj["truncated"] != true || obj["count"] != float64(2) || obj["scanned"] != float64(5) {
			t.Fatalf("dead --limit = %s, want truncated=true count=2 scanned=5", raw)
		}
		assertArrayLen(t, obj, "matches", 2)
	})

	t.Run("limit count", func(t *testing.T) {
		raw := captureContractStdout(t, func() error {
			return runDead([]string{dir, "--kind", "function", "--json", "--count", "--limit", "2"})
		})
		obj := decodeContractObject(t, raw)
		assertExactKeys(t, obj, "count", "scanned", "truncated")
		if obj["truncated"] != true || obj["count"] != float64(2) {
			t.Fatalf("dead --count --limit = %s, want truncated=true count=2", raw)
		}
	})
}

func TestJSONContractRefs(t *testing.T) {
	dir := writeContractProject(t)

	t.Run("array shape", func(t *testing.T) {
		raw := captureContractStdout(t, func() error {
			return runRefs([]string{"A", dir, "--json"})
		})
		var arr []any
		if err := json.Unmarshal([]byte(raw), &arr); err != nil {
			t.Fatalf("refs --json must be a bare array, got %q: %v", raw, err)
		}
		if len(arr) != 3 {
			t.Fatalf("refs A = %d matches, want 3 (%s)", len(arr), raw)
		}
		first, ok := arr[0].(map[string]any)
		if !ok {
			t.Fatalf("refs[0] is %T, want object", arr[0])
		}
		assertHasKeys(t, first, "file", "kind", "name", "start_line", "end_line", "start_column", "end_column")
	})

	t.Run("truncated shape", func(t *testing.T) {
		raw := captureContractStdout(t, func() error {
			return runRefs([]string{"A", dir, "--json", "--limit", "2"})
		})
		obj := decodeContractObject(t, raw)
		assertExactKeys(t, obj, "matches", "truncated")
		if obj["truncated"] != true {
			t.Fatalf("refs --limit must set truncated=true, got %s", raw)
		}
		assertArrayLen(t, obj, "matches", 2)
	})

	t.Run("count shape", func(t *testing.T) {
		raw := captureContractStdout(t, func() error {
			return runRefs([]string{"A", dir, "--json", "--count"})
		})
		obj := decodeContractObject(t, raw)
		assertExactKeys(t, obj, "count")
		if obj["count"] != float64(3) {
			t.Fatalf("refs --count = %s, want count=3", raw)
		}
	})

	t.Run("count truncated shape", func(t *testing.T) {
		raw := captureContractStdout(t, func() error {
			return runRefs([]string{"A", dir, "--json", "--count", "--limit", "2"})
		})
		obj := decodeContractObject(t, raw)
		assertExactKeys(t, obj, "count", "truncated")
		if obj["truncated"] != true || obj["count"] != float64(2) {
			t.Fatalf("refs --count --limit = %s, want count=2 truncated=true", raw)
		}
	})
}

func TestJSONContractHotspot(t *testing.T) {
	dir := writeContractProject(t)

	raw := runContractCmd(t, newHotspotCmd(), []string{dir, "--json"})
	obj := decodeContractObject(t, raw)
	assertExactKeys(t, obj, "functions", "count")
	functions := obj["functions"].([]any)
	if len(functions) == 0 {
		t.Fatalf("hotspot functions must be non-empty for the sample project: %s", raw)
	}
	if obj["count"] != float64(len(functions)) {
		t.Fatalf("hotspot count=%v must equal len(functions)=%d", obj["count"], len(functions))
	}
	first, ok := functions[0].(map[string]any)
	if !ok {
		t.Fatalf("functions[0] is %T, want object", functions[0])
	}
	assertHasKeys(t, first, "file", "name", "kind", "start_line", "end_line", "churn", "complexity", "centrality", "score", "commits", "authors", "cyclomatic", "fan_in")

	countRaw := runContractCmd(t, newHotspotCmd(), []string{dir, "--json", "--count"})
	countObj := decodeContractObject(t, countRaw)
	assertExactKeys(t, countObj, "count")
}

func TestJSONContractReviewShape(t *testing.T) {
	// Unit-level pin of the exact report struct the command emits,
	// including the newer warnings field.
	report := reviewReport{
		Base:         "HEAD~1",
		ChangedFiles: 2,
		Files:        []string{"a.go", "b.go"},
		IndexScope:   "repository",
		ComplexityDelta: []reviewComplexityDelta{
			{File: "a.go", Name: "A", Cyclomatic: 3, Cognitive: 2, Lines: 10},
		},
		NewCapabilities: []reviewCapaMatch{
			{Name: "exec", Category: "process", Confidence: "high"},
		},
		BlastRadius: 4,
		Warnings:    []string{"xref: boom"},
	}
	raw, err := json.Marshal(report)
	if err != nil {
		t.Fatal(err)
	}
	obj := decodeContractObject(t, string(raw))
	assertExactKeys(t, obj, "base", "changed_files", "files", "index_scope", "complexity_delta", "new_capabilities", "blast_radius", "warnings")
	delta := obj["complexity_delta"].([]any)[0].(map[string]any)
	assertExactKeys(t, delta, "file", "name", "cyclomatic", "cognitive", "lines")
	capa := obj["new_capabilities"].([]any)[0].(map[string]any)
	assertHasKeys(t, capa, "name", "category", "confidence")

	// Empty-changed report: omitempty slices drop out entirely.
	emptyRaw, err := json.Marshal(reviewReport{Base: "HEAD", ChangedFiles: 0, Files: []string{}, IndexScope: "changed"})
	if err != nil {
		t.Fatal(err)
	}
	emptyObj := decodeContractObject(t, string(emptyRaw))
	assertExactKeys(t, emptyObj, "base", "changed_files", "files", "index_scope", "blast_radius")
}

func TestJSONContractReviewCommandNoChanges(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}
	dir := writeContractProject(t)
	runGit := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
		cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=test", "GIT_AUTHOR_EMAIL=test@example.com", "GIT_COMMITTER_NAME=test", "GIT_COMMITTER_EMAIL=test@example.com")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v (%s)", args, err, out)
		}
	}
	runGit("init", "-q")
	runGit("add", ".")
	runGit("commit", "-q", "-m", "init")

	raw := runContractCmd(t, newReviewCmd(), []string{"--base", "HEAD", "--json", dir})
	obj := decodeContractObject(t, raw)
	assertExactKeys(t, obj, "base", "changed_files", "files", "index_scope", "blast_radius")
	if obj["base"] != "HEAD" || obj["changed_files"] != float64(0) || obj["index_scope"] != "changed" {
		t.Fatalf("review no-changes = %s, want base=HEAD changed_files=0 index_scope=changed", raw)
	}
	if files, ok := obj["files"].([]any); !ok || len(files) != 0 {
		t.Fatalf("review no-changes files must be [], got %v", obj["files"])
	}
}

func TestDeadTargetDeduplication(t *testing.T) {
	root := t.TempDir()
	idx := &model.Index{Root: root, Files: []model.FileSummary{
		{Path: "a.go"},
		{Path: filepath.Join(root, "a.go")},
		{Path: "sub/../a.go"},
		{Path: "b.go"},
		{Path: filepath.Join(root, "sub", "c.go")},
	}}
	keyA := indexFileKey(idx, "a.go")
	if got := indexFileKey(idx, filepath.Join(root, "a.go")); got != keyA {
		t.Fatalf("absolute path key %q != relative key %q", got, keyA)
	}
	if got := indexFileKey(idx, "sub/../a.go"); got != keyA {
		t.Fatalf("unclean path key %q != %q", got, keyA)
	}
	if got := indexFileKey(idx, "b.go"); got == keyA {
		t.Fatal("different files must not share an indexFileKey")
	}
	if got := indexFileKey(idx, filepath.Join(root, "sub", "c.go")); got == keyA {
		t.Fatal("nested file must not collide with a.go")
	}

	dedupeIndexFiles(idx, nil)
	var paths []string
	for _, f := range idx.Files {
		paths = append(paths, f.Path)
	}
	// First occurrence wins; a.go variants collapse to one entry.
	if len(paths) != 3 || paths[0] != "a.go" || paths[1] != "b.go" {
		t.Fatalf("deduped paths = %v, want [a.go b.go <abs sub/c.go>]", paths)
	}

	// A pre-seeded seen set (the multi-target merge pattern) also works.
	seen := map[string]bool{indexFileKey(idx, "a.go"): true}
	other := &model.Index{Root: root, Files: []model.FileSummary{{Path: "a.go"}, {Path: "d.go"}}}
	dedupeIndexFiles(other, seen)
	if len(other.Files) != 1 || other.Files[0].Path != "d.go" {
		t.Fatalf("merge with seeded seen = %v, want only d.go", other.Files)
	}

	// End to end: passing the same dead target twice must not
	// double-count scanned/matches.
	dir := writeContractProject(t)
	raw := captureContractStdout(t, func() error {
		return runDead([]string{dir, dir, "--kind", "function"})
	})
	if !strings.Contains(raw, "dead: kind=function scanned=5 matches=3") {
		t.Fatalf("duplicate targets must be deduplicated, got:\n%s", raw)
	}
}

type failingWriter struct {
	failAt int
	calls  int
	err    error
}

func (w *failingWriter) Write(p []byte) (int, error) {
	w.calls++
	if w.calls >= w.failAt {
		return 0, w.err
	}
	return len(p), nil
}

func TestStreamCallgraphJSONToPropagatesWriteErrors(t *testing.T) {
	sentinel := errors.New("disk full")

	idx := &model.Index{
		Root: ".",
		Files: []model.FileSummary{{
			Path: "main.go",
			Symbols: []model.Symbol{
				{Name: "A", Kind: "function_definition", StartLine: 1, EndLine: 1},
				{Name: "main", Kind: "function_definition", StartLine: 3, EndLine: 5},
			},
			References: []model.Reference{
				{File: "main.go", Kind: "reference.call", Name: "A", StartLine: 4, EndLine: 4, StartColumn: 2, EndColumn: 3},
			},
		}},
	}
	graph, err := xref.Build(idx)
	if err != nil {
		t.Fatalf("xref.Build: %v", err)
	}
	roots, err := graph.FindDefinitions("main", false)
	if err != nil || len(roots) != 1 {
		t.Fatalf("FindDefinitions(main) = %v, %v", roots, err)
	}
	walk := graph.Walk([]string{roots[0].ID}, 2, false)
	if len(walk.Edges) != 1 {
		t.Fatalf("walk edges = %d, want 1", len(walk.Edges))
	}

	// Failure on the very first write.
	err = streamCallgraphJSONTo(&failingWriter{failAt: 1, err: sentinel}, &graph, walk, 0)
	if !errors.Is(err, sentinel) {
		t.Fatalf("first-write failure: got %v, want sentinel", err)
	}
	// Failure mid-stream (after roots/nodes/edges header writes).
	err = streamCallgraphJSONTo(&failingWriter{failAt: 4, err: sentinel}, &graph, walk, 7)
	if !errors.Is(err, sentinel) {
		t.Fatalf("mid-stream failure: got %v, want sentinel", err)
	}

	// Success path still emits the exact top-level shape.
	var buf bytes.Buffer
	if err := streamCallgraphJSONTo(&buf, &graph, walk, 7); err != nil {
		t.Fatalf("streamCallgraphJSONTo: %v", err)
	}
	obj := decodeContractObject(t, buf.String())
	assertExactKeys(t, obj, "roots", "nodes", "edges", "depth", "reverse", "unresolved_call_count")
	if obj["unresolved_call_count"] != float64(7) {
		t.Fatalf("unresolved_call_count = %v, want 7", obj["unresolved_call_count"])
	}
	assertArrayLen(t, obj, "edges", 1)
}

// captureContractStdoutErr is like captureContractStdout but returns the
// command error instead of failing the test, so exit-code paths can be checked.
func captureContractStdoutErr(t *testing.T, fn func() error) (string, error) {
	t.Helper()
	originalStdout := os.Stdout
	readPipe, writePipe, err := os.Pipe()
	if err != nil {
		t.Fatalf("os.Pipe: %v", err)
	}
	os.Stdout = writePipe
	runErr := fn()
	_ = writePipe.Close()
	os.Stdout = originalStdout
	var buf bytes.Buffer
	if _, err := buf.ReadFrom(readPipe); err != nil {
		t.Fatalf("ReadFrom: %v", err)
	}
	return buf.String(), runErr
}

func TestJSONContractLintFailOnViolationsExitCode(t *testing.T) {
	dir := writeContractProject(t)
	patternPath := filepath.Join(t.TempDir(), "funcs.scm")
	if err := os.WriteFile(patternPath, []byte("(function_declaration name: (identifier) @violation)\n"), 0o644); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	raw, err := captureContractStdoutErr(t, func() error {
		cmd := newLintCmd()
		cmd.SilenceUsage = true
		cmd.SilenceErrors = true
		cmd.SetArgs([]string{"--no-defaults", "--json", "--fail-on-violations", "--pattern", patternPath, dir})
		return cmd.Execute()
	})
	var coded interface{ ExitCode() int }
	if !errors.As(err, &coded) || coded.ExitCode() != 3 {
		t.Fatalf("lint --json --fail-on-violations with violations: err = %v, want exit code 3", err)
	}
	obj := decodeContractObject(t, raw)
	if obj["count"] == float64(0) || obj["count"] == nil {
		t.Fatalf("JSON must be emitted before failing, got %s", raw)
	}
	assertArrayLen(t, obj, "violations", int(obj["count"].(float64)))
}

func TestJSONContractRefactorSkipsGeneratedFiles(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "main.go"), []byte("package sample\n\nfunc OldName() {}\n"), 0o644); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	gen := "// Code generated by tool. DO NOT EDIT.\n\npackage sample\n\nfunc OldName() {}\n"
	if err := os.WriteFile(filepath.Join(dir, "gen.go"), []byte(gen), 0o644); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	raw := runContractCmd(t, newRefactorCmd(), []string{"--json", "function_definition[name=/^OldName$/]", "NewName", dir})
	if strings.Contains(raw, "gen.go") {
		t.Fatalf("refactor must not plan edits in generated files, got: %s", raw)
	}
	if !strings.Contains(raw, "main.go") {
		t.Fatalf("refactor should still plan edits in hand-written files, got: %s", raw)
	}
}

func TestJSONContractIndexWatchRegistered(t *testing.T) {
	root := newRootCmd()
	indexCmd, _, err := root.Find([]string{"index", "watch"})
	if err != nil || indexCmd == nil || indexCmd.Name() != "watch" {
		t.Fatalf("index watch command not registered: command=%v err=%v", indexCmd, err)
	}
	if root.PersistentFlags().Lookup("no-generated") == nil {
		t.Fatal("root command is missing --no-generated")
	}
}

func TestLintRejectsUnknownFormat(t *testing.T) {
	dir := writeContractProject(t)
	err := runLint([]string{"--no-defaults", "--format", "xml", dir})
	if err == nil || !strings.Contains(err.Error(), "unknown --format") {
		t.Fatalf("lint --format xml: err = %v, want unknown --format error", err)
	}
}
