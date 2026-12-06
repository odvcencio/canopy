package mcp

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	"m31labs.dev/canopy/pkg/vectorindex"
)

func TestSemanticMCPTool(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "cache.go"), []byte("package p\nfunc WriteCacheEntry() {}\nfunc EncodeImage() {}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	service := NewService(root, "")
	const name = "canopy_semantic_search"
	tools := service.Tools()
	pos := slices.IndexFunc(tools, func(tool Tool) bool { return tool.Name == name })
	if pos == -1 {
		t.Fatalf("%s is absent from the tool list", name)
	}
	required, _ := tools[pos].InputSchema["required"].([]string)
	if !slices.Equal(required, []string{"query"}) {
		t.Fatalf("required properties = %v", required)
	}
	if _, err := service.Call(name, map[string]any{"query": "  "}); err == nil {
		t.Fatal("accepted blank query")
	}
	args := map[string]any{
		"query": "write cache entry", "top": float64(1), "lang": "go", "kind": "function_definition",
		"file": "cache.go", "fastscan": true,
	}
	got, err := service.Call(name, args)
	if err != nil {
		t.Fatal(err)
	}
	result := got.(semanticResult)
	if result.Count != 1 || len(result.Hits) != 1 || result.Hits[0].Name != "WriteCacheEntry" || result.Hits[0].StartLine != 2 {
		t.Fatalf("semantic search = %+v", result)
	}

	snapshot, err := service.loadOrBuild("", root)
	if err != nil {
		t.Fatal(err)
	}
	idx, err := vectorindex.BuildFromIndex(snapshot, "", vectorindex.BuildOptions{})
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "search.ctqv")
	if err := idx.Save(path); err != nil {
		t.Fatal(err)
	}
	args["vector_index"] = path
	got, err = NewService(filepath.Join(root, "missing"), "").Call(name, args)
	if err != nil || !slices.Equal(got.(semanticResult).Hits, result.Hits) {
		t.Fatalf("saved semantic search = %+v, %v", got, err)
	}
}
