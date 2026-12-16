package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"m31labs.dev/canopy/pkg/vectorindex"
)

func TestSemanticCommand(t *testing.T) {
	root := t.TempDir()
	for name, source := range map[string]string{
		"cache.go": "package p\nfunc ReadCacheEntry() {}\nfunc EncodeImage() {}\n",
		"cache.py": "def read_cache_entry():\n    pass\n",
	} {
		if err := os.WriteFile(filepath.Join(root, name), []byte(source), 0600); err != nil {
			t.Fatal(err)
		}
	}
	saved := filepath.Join(t.TempDir(), "index.ctqv")
	run := func(args ...string) string {
		t.Helper()
		var out bytes.Buffer
		cmd := newRootCmd()
		cmd.SetOut(&out)
		cmd.SetArgs(append([]string{"search", "semantic"}, args...))
		if err := cmd.ExecuteContext(t.Context()); err != nil {
			t.Fatal(err)
		}
		return out.String()
	}

	raw := run("read", "cache", "entry", "--root", root, "--top", "1", "--lang", "go", "--json", "--save-vector-index", saved)
	var result struct {
		Hits  []vectorindex.SearchHit
		Count int
	}
	if err := json.Unmarshal([]byte(raw), &result); err != nil {
		t.Fatal(err)
	}
	if result.Count != 1 || len(result.Hits) != 1 || result.Hits[0].Name != "ReadCacheEntry" || result.Hits[0].File != "cache.go" {
		t.Fatalf("semantic search = %+v", result)
	}

	got := run("read cache entry", "--top", "1", "--lang", "python", "--fastscan", "--vector-index", saved)
	if !strings.HasPrefix(got, "cache.py:1 ") || !strings.Contains(got, "read_cache_entry") {
		t.Fatalf("saved semantic search = %q", got)
	}
	var optedOut struct{ Hits []vectorindex.SearchHit }
	raw = run("read", "cache", "entry", "--vector-index", saved, "--top", "1", "--lang", "go", "--json", "--hybrid=false")
	if err := json.Unmarshal([]byte(raw), &optedOut); err != nil {
		t.Fatal(err)
	}
	idx, err := vectorindex.Open(saved)
	if err != nil {
		t.Fatal(err)
	}
	pure, err := idx.Search(t.Context(), "read cache entry", vectorindex.SearchOptions{Top: 1, Language: "go"})
	if err != nil || !slices.Equal(optedOut.Hits, pure) || slices.Equal(pure, result.Hits) {
		t.Fatalf("hybrid opt-out = %+v; direct semantic search = %+v, %v", optedOut.Hits, pure, err)
	}
}
