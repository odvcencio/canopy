package index

import (
	"context"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"m31labs.dev/canopy/pkg/ignore"
	"m31labs.dev/canopy/pkg/model"
)

// Regression: DefaultSkipDirs must hand out a copy so a caller mutating the
// returned map cannot corrupt the shared defaults for later indexing runs.
func TestDefaultSkipDirsReturnsDefensiveCopy(t *testing.T) {
	dirs := DefaultSkipDirs()
	dirs["node_modules"] = false
	delete(dirs, "vendor")
	dirs["evil-cache"] = true

	fresh := DefaultSkipDirs()
	if !fresh["node_modules"] {
		t.Fatal("mutating the returned map leaked into the defaults (node_modules)")
	}
	if !fresh["vendor"] {
		t.Fatal("mutating the returned map leaked into the defaults (vendor)")
	}
	if fresh["evil-cache"] {
		t.Fatal("mutating the returned map leaked into the defaults (evil-cache)")
	}
}

// Regression: shouldSkipIndexPath skipped dot-prefixed entries
// unconditionally, ignoring matcher negations such as "!.cache/". A
// negation must re-include the path, while unrelated matchers keep the
// historical dot-prefix skip.
func TestShouldSkipIndexPathHonorsIgnoreNegationsForDotDirs(t *testing.T) {
	root := filepath.Clean("/repo")
	dotDir := filepath.Join(root, ".cache")
	dotFile := filepath.Join(root, ".cache", "keep.go")

	cases := []struct {
		name     string
		patterns []string // nil means no matcher
		path     string
		isDir    bool
		want     bool
	}{
		{name: "negated dot dir is not skipped", patterns: []string{"!.cache/"}, path: dotDir, isDir: true, want: false},
		{name: "file under negated dot dir is not skipped", patterns: []string{"!.cache/"}, path: dotFile, isDir: false, want: false},
		{name: "negated dot dir glob is not skipped", patterns: []string{"!.cache/**"}, path: dotFile, isDir: false, want: false},
		{name: "negation after positive match wins", patterns: []string{".cache/", "!.cache/"}, path: dotDir, isDir: true, want: false},
		{name: "positive after negation wins", patterns: []string{"!.cache/", ".cache/"}, path: dotDir, isDir: true, want: true},
		{name: "unrelated matcher keeps dot skip", patterns: []string{"generated/**"}, path: dotDir, isDir: true, want: true},
		{name: "unrelated matcher keeps dot file skip", patterns: []string{"generated/**"}, path: dotFile, isDir: false, want: true},
		{name: "negated dot file at root", patterns: []string{"!.hidden.go"}, path: filepath.Join(root, ".hidden.go"), isDir: false, want: false},
		{name: "no matcher keeps dot skip", patterns: nil, path: dotDir, isDir: true, want: true},
		{name: "negation for other dir does not unskip dot dir", patterns: []string{"!.other/"}, path: dotDir, isDir: true, want: true},
		{name: "ordinary dir not skipped", patterns: []string{"generated/**"}, path: filepath.Join(root, "internal"), isDir: true, want: false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var matcher *ignore.Matcher
			if tc.patterns != nil {
				matcher = ignore.ParsePatterns(tc.patterns)
			}
			if got := shouldSkipIndexPath(root, tc.path, tc.isDir, matcher); got != tc.want {
				t.Fatalf("shouldSkipIndexPath(%q, isDir=%v, patterns=%v) = %v, want %v", tc.path, tc.isDir, tc.patterns, got, tc.want)
			}
		})
	}
}

// Regression: collectReusableFiles rewrote Symbol/Reference File fields
// through the reused summary's slices, which alias the caller's previous
// Index. The previous index must be left untouched by an incremental build.
func TestIncrementalReuseDoesNotMutatePreviousIndex(t *testing.T) {
	tmpDir := t.TempDir()
	write := func(name, body string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(tmpDir, name), []byte(body), 0o644); err != nil {
			t.Fatalf("WriteFile %s failed: %v", name, err)
		}
	}
	write("a.go", "package sample\n\nfunc A() {}\n")
	write("b.go", "package sample\n\nfunc B() {}\n")

	builder := NewBuilder()
	first, _, err := builder.BuildPathIncremental(context.Background(), tmpDir, nil)
	if err != nil {
		t.Fatalf("first BuildPathIncremental returned error: %v", err)
	}
	if first.FileCount() != 2 {
		t.Fatalf("expected 2 files in first index, got %d", first.FileCount())
	}

	// Poison the previous index's per-symbol File fields. A correct reuse
	// path rewrites them only on its own clones.
	for i := range first.Files {
		for j := range first.Files[i].Symbols {
			first.Files[i].Symbols[j].File = "stale.go"
		}
		for j := range first.Files[i].References {
			first.Files[i].References[j].File = "stale.go"
		}
	}

	second, stats, err := builder.BuildPathIncremental(context.Background(), tmpDir, first)
	if err != nil {
		t.Fatalf("second BuildPathIncremental returned error: %v", err)
	}
	if stats.ReusedFiles != 2 {
		t.Fatalf("expected both files reused, stats=%+v", stats)
	}
	for _, file := range second.Files {
		for _, sym := range file.Symbols {
			if sym.File != file.Path {
				t.Fatalf("reused summary %s has symbol File=%q, want %q", file.Path, sym.File, file.Path)
			}
		}
	}
	for _, file := range first.Files {
		for _, sym := range file.Symbols {
			if sym.File != "stale.go" {
				t.Fatalf("previous index mutated: file %s symbol File=%q, want stale.go", file.Path, sym.File)
			}
		}
		for _, ref := range file.References {
			if ref.File != "stale.go" {
				t.Fatalf("previous index mutated: file %s reference File=%q, want stale.go", file.Path, ref.File)
			}
		}
	}
}

// The single-file incremental path shared the same cloning bug.
func TestSingleFileReuseDoesNotMutatePreviousIndex(t *testing.T) {
	tmpDir := t.TempDir()
	target := filepath.Join(tmpDir, "a.go")
	if err := os.WriteFile(target, []byte("package sample\n\nfunc A() {}\n"), 0o644); err != nil {
		t.Fatalf("WriteFile failed: %v", err)
	}

	builder := NewBuilder()
	first, _, err := builder.BuildPathIncremental(context.Background(), target, nil)
	if err != nil {
		t.Fatalf("first BuildPathIncremental returned error: %v", err)
	}
	if len(first.Files) != 1 || len(first.Files[0].Symbols) == 0 {
		t.Fatalf("expected 1 file with symbols, got %+v", first.Files)
	}
	for j := range first.Files[0].Symbols {
		first.Files[0].Symbols[j].File = "stale.go"
	}

	second, stats, err := builder.BuildPathIncremental(context.Background(), target, first)
	if err != nil {
		t.Fatalf("second BuildPathIncremental returned error: %v", err)
	}
	if stats.ReusedFiles != 1 {
		t.Fatalf("expected single file reused, stats=%+v", stats)
	}
	if got := second.Files[0].Symbols[0].File; got != "a.go" {
		t.Fatalf("reused symbol File=%q, want a.go", got)
	}
	if got := first.Files[0].Symbols[0].File; got != "stale.go" {
		t.Fatalf("previous index mutated: symbol File=%q, want stale.go", got)
	}
}

// Regression: the readyByLang cache map was mutated without synchronization
// while the gateway walker could invoke ShouldParse concurrently. Sharing
// one cache across goroutines must be race-free (run with -race).
func TestParserForIndexPathConcurrentSharedCache(t *testing.T) {
	tmpDir := t.TempDir()
	path := filepath.Join(tmpDir, "a.go")
	if err := os.WriteFile(path, []byte("package sample\n\nfunc A() {}\n"), 0o644); err != nil {
		t.Fatalf("WriteFile failed: %v", err)
	}

	builder := NewBuilder()
	shared := map[string]bool{}
	if _, ok := builder.parserForIndexPath(path, shared); !ok {
		t.Skip("go parser not ready in this environment")
	}

	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 25; j++ {
				_, _ = builder.parserForIndexPath(path, shared)
			}
		}()
	}
	wg.Wait()
}

func TestBuildWalkPolicyShouldParseConcurrent(t *testing.T) {
	root := t.TempDir()
	var paths []string
	for _, name := range []string{"a.go", "b.go", "c.go"} {
		p := filepath.Join(root, name)
		if err := os.WriteFile(p, []byte("package sample\n\nfunc X() {}\n"), 0o644); err != nil {
			t.Fatalf("WriteFile %s failed: %v", name, err)
		}
		paths = append(paths, p)
	}

	builder := NewBuilder()
	policy := builder.buildWalkPolicy(root, map[string]model.FileSummary{})
	if policy.ShouldParse == nil {
		t.Fatal("policy.ShouldParse is nil")
	}

	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for _, p := range paths {
				fi, err := os.Stat(p)
				if err != nil {
					return
				}
				_ = policy.ShouldParse(p, fi.Size(), fi.ModTime())
			}
		}()
	}
	wg.Wait()
}

// Regression: cache writes must be synced before close/rename. The sync
// itself is not observable, but the durable-write path must still produce a
// complete, loadable cache and leave no temp files behind.
func TestSaveSyncsAndLoadRoundTrips(t *testing.T) {
	tmpDir := t.TempDir()
	path := filepath.Join(tmpDir, "sub", "cache.json")
	idx := &model.Index{
		Version: schemaVersion,
		Root:    tmpDir,
		Files: []model.FileSummary{
			{
				Path:     "a.go",
				Language: "go",
				Symbols:  []model.Symbol{{File: "a.go", Kind: "function_definition", Name: "A", StartLine: 1, EndLine: 2}},
			},
		},
	}

	if err := Save(path, idx); err != nil {
		t.Fatalf("Save returned error: %v", err)
	}
	loaded, err := Load(path)
	if err != nil {
		t.Fatalf("Load returned error: %v", err)
	}
	if len(loaded.Files) != 1 || len(loaded.Files[0].Symbols) != 1 || loaded.Files[0].Symbols[0].Name != "A" {
		t.Fatalf("round-tripped index mismatch: %+v", loaded.Files)
	}

	entries, err := os.ReadDir(filepath.Dir(path))
	if err != nil {
		t.Fatalf("ReadDir failed: %v", err)
	}
	for _, e := range entries {
		if filepath.Ext(e.Name()) != ".json" {
			t.Fatalf("leftover temp file after Save: %s", e.Name())
		}
	}
}
