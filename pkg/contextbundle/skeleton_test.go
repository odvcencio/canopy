package contextbundle

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestBuild_NoDoubleParseForIndexedSkeleton verifies decision #4: indexed
// code is never reparsed merely to produce a skeleton/signature/map
// projection. It builds an index, then deletes the source file from disk
// before requesting a signature-mode bundle for it. Signature/skeleton/map
// content comes entirely from model.Symbol fields already captured at index
// time (skeleton.go never calls os.ReadFile for those modes), so the build
// must still succeed even though the file no longer exists to reparse.
func TestBuild_NoDoubleParseForIndexedSkeleton(t *testing.T) {
	dir := t.TempDir()
	writeFixtureFiles(t, dir, map[string]string{
		"main.go": `package sample

func Greet(name string) string {
	return formatGreeting(name)
}

func formatGreeting(name string) string {
	return "Hello, " + name + "!"
}
`,
	})
	idx := buildFixtureIndex(t, dir)

	// Remove the source file so any attempt to reparse or re-read it fails.
	if err := os.Remove(filepath.Join(dir, "main.go")); err != nil {
		t.Fatalf("remove fixture: %v", err)
	}

	snap := Snapshot{Kind: "imported", ID: "snap_noparse", Root: dir}
	svc := newTestService(idx, snap, PlainRenderer{})

	// Explore mode over changed entities starts every candidate's downgrade
	// chain at signature/map (spec 10.10: "signatures/types for
	// high-density and task-matching files... no full bodies unless
	// explicitly focused"), which must render from already-indexed
	// Symbol.Signature fields alone, with no explicit focus selector to
	// force a full-body read.
	req := Request{
		Root: dir,
		Intent: TaskIntent{
			Kind:         TaskExplore,
			ChangedPaths: []string{"main.go"},
		},
		Budget: Budget{TotalTokens: 500},
	}

	result, err := svc.Build(context.Background(), req)
	if err != nil {
		t.Fatalf("Build failed even though signature mode should not touch the deleted source file: %v", err)
	}
	if len(result.Receipt.Items) == 0 {
		t.Fatal("expected at least one receipt item")
	}
	found := false
	for _, item := range result.Receipt.Items {
		if item.Mode == ProjectionSignature || item.Mode == ProjectionSkeleton {
			found = true
		}
		if item.Mode == ProjectionFull || item.Mode == ProjectionBody {
			t.Fatalf("did not expect a source-reading mode after the file was deleted, got %s for %s", item.Mode, item.Path)
		}
	}
	if !found {
		t.Fatalf("expected a signature or skeleton mode item, got modes: %+v", result.Receipt.Items)
	}
}

// TestProjectSymbol_SkeletonModesDoNotReadSource verifies at the unit level
// that skeleton/signature/map projections never call os.ReadFile: they are
// built entirely from the candidate's already-indexed Signature field.
func TestProjectSymbol_SkeletonModesDoNotReadSource(t *testing.T) {
	c := &candidateItem{
		Path:      "does/not/exist.go",
		Kind:      "function_definition",
		Name:      "Example",
		Signature: "func Example() error",
		StartLine: 10,
		EndLine:   12,
	}
	for _, mode := range []ProjectionMode{ProjectionSkeleton, ProjectionSignature, ProjectionMap, ProjectionMetadata} {
		content, _, err := projectSymbol("/nonexistent/root", c, mode, false)
		if err != nil {
			t.Fatalf("mode %s unexpectedly touched disk and failed: %v", mode, err)
		}
		if len(content) == 0 {
			t.Fatalf("mode %s produced empty content", mode)
		}
	}
}

// TestReadHeadTail_SpanSlicing verifies head/tail rendering slices the
// candidate's own span (not the whole file), omits the span interior
// correctly, falls back to the whole file for unset spans, and clamps an
// over-long end to EOF.
func TestReadHeadTail_SpanSlicing(t *testing.T) {
	dir := t.TempDir()
	var sb strings.Builder
	for i := 1; i <= 20; i++ {
		sb.WriteString("line" + itoa(i) + "\n")
	}
	if err := os.WriteFile(filepath.Join(dir, "span.go"), []byte(sb.String()), 0o644); err != nil {
		t.Fatal(err)
	}
	cache := newSourceCache(dir)

	// Span lines 5-16 (12 lines): head 5-9, 2 omitted, tail 12-16.
	content, _, err := readHeadTailWithCache(cache, "span.go", 5, 16, false)
	if err != nil {
		t.Fatalf("readHeadTailWithCache: %v", err)
	}
	got := string(content)
	for _, want := range []string{"line5\n", "line9\n", "... (2 lines omitted)\n", "line12\n", "line16\n"} {
		if !strings.Contains(got, want) {
			t.Errorf("span render missing %q:\n%s", want, got)
		}
	}
	for _, unwanted := range []string{"line1\n", "line4\n", "line10\n", "line11\n", "line17\n", "line20\n"} {
		if strings.Contains(got, unwanted) {
			t.Errorf("span render leaked %q outside span 5-16:\n%s", unwanted, got)
		}
	}

	// Small span renders whole, with absolute line numbers when requested.
	content, _, err = readHeadTailWithCache(cache, "span.go", 3, 6, true)
	if err != nil {
		t.Fatalf("readHeadTailWithCache small span: %v", err)
	}
	if got := string(content); !strings.Contains(got, "3| line3\n") || !strings.Contains(got, "6| line6\n") || strings.Contains(got, "omitted") {
		t.Fatalf("small span render = %q, want numbered lines 3-6 and no omission marker", got)
	}

	// Unset span falls back to the whole file's head/tail.
	content, _, err = readHeadTailWithCache(cache, "span.go", 0, 0, false)
	if err != nil {
		t.Fatalf("readHeadTailWithCache unset span: %v", err)
	}
	if got := string(content); !strings.Contains(got, "line1\n") || !strings.Contains(got, "line20\n") {
		t.Fatalf("unset span render = %q, want whole-file head and tail", got)
	}

	// End past EOF clamps to the last line of the file.
	content, _, err = readHeadTailWithCache(cache, "span.go", 18, 999, false)
	if err != nil {
		t.Fatalf("readHeadTailWithCache clamped span: %v", err)
	}
	if got := string(content); !strings.Contains(got, "line18\n") || !strings.Contains(got, "line20\n") || strings.Contains(got, "line17\n") {
		t.Fatalf("clamped span render = %q, want lines 18-20 only", got)
	}
}

// TestSourceCache_ReuseAcrossStages verifies one cache serves doc-comment
// population, semantic scoring, and variant construction with a single
// disk read per file, and that missing-file errors are cached too.
func TestSourceCache_ReuseAcrossStages(t *testing.T) {
	dir := t.TempDir()
	src := "package sample\n\n// Validates JWT credentials thoroughly.\nfunc Process() {\n\tvalidateJwtCredentials()\n}\n"
	if err := os.WriteFile(filepath.Join(dir, "process.go"), []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}
	cache := newSourceCache(dir)
	candidates := []*candidateItem{
		{ID: "c1", Path: "process.go", Kind: "function", Name: "Process", Signature: "func Process()", StartLine: 4, EndLine: 6},
	}

	populateCandidateDocCommentsWithCache(cache, candidates)
	if candidates[0].DocComment == "" {
		t.Fatal("expected doc comment populated through the shared cache")
	}
	if cache.reads != 1 {
		t.Fatalf("reads after doc comments = %d, want 1", cache.reads)
	}

	points := semanticTaskPointsWithCache("validate jwt credentials", cache, candidates)
	if len(points) != 1 || points[0] <= 0 {
		t.Fatalf("semantic points through cache = %v, want one positive score", points)
	}
	if cache.reads != 1 {
		t.Fatalf("reads after semantic scoring = %d, want 1 (cache reuse)", cache.reads)
	}

	groups := buildVariantsWithCache(nil, dir, candidates, Request{}, cache)
	if len(groups) != 1 || len(groups[0].Variants) == 0 {
		t.Fatalf("buildVariantsWithCache = %+v, want one candidate with variants", groups)
	}
	if cache.reads != 1 {
		t.Fatalf("reads after variant construction = %d, want 1 (cache reuse)", cache.reads)
	}

	// A missing file is read (and fails) once; the error is cached.
	for i := 0; i < 2; i++ {
		if _, err := cache.lines("missing.go"); err == nil {
			t.Fatal("expected error loading missing.go")
		}
	}
	if cache.reads != 2 {
		t.Fatalf("reads after two missing loads = %d, want 2 (one per distinct path)", cache.reads)
	}
}
