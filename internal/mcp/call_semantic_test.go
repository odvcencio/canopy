package mcp

import (
	"maps"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"m31labs.dev/canopy/pkg/index"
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
	hybrid := tools[pos].InputSchema["properties"].(map[string]any)["hybrid"].(map[string]any)
	if hybrid["type"] != "boolean" || hybrid["default"] != true {
		t.Fatalf("hybrid schema = %v", hybrid)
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
	args["hybrid"] = false
	got, err = service.Call(name, args)
	pure, searchErr := idx.Search(t.Context(), "write cache entry", vectorindex.SearchOptions{
		Top: 1, Language: "go", Kind: "function_definition", Path: "cache.go", FastScan: true,
	})
	if err != nil || searchErr != nil || !slices.Equal(got.(semanticResult).Hits, pure) || slices.Equal(pure, result.Hits) {
		t.Fatalf("hybrid opt-out = %+v, %v; semantic result = %+v, %v", got, err, pure, searchErr)
	}
}

func TestSemanticMCPWorkspaceCacheInvalidatesOnRefactor(t *testing.T) {
	root := t.TempDir()
	writeMCPFreshnessSource(t, root, "main.go", "package p\nfunc OldName() {}\n")
	svc := NewServiceWithOptions(root, "", ServiceOptions{AllowWrites: true})
	args := map[string]any{"query": "OldName", "kind": "function_definition"}
	search := func(want string) {
		t.Helper()
		result, err := svc.Call("canopy_semantic_search", args)
		if err != nil {
			t.Fatal(err)
		}
		hits := result.(semanticResult).Hits
		if len(hits) != 1 || hits[0].Name != want {
			t.Fatalf("semantic hits = %+v, want %s", hits, want)
		}
	}

	search("OldName")
	manager := svc.workspaceManager()
	key := semanticWorkspaceKey{target: root}
	before := manager.semantic[key].index
	search("OldName")
	if manager.semantic[key].index != before {
		t.Fatal("unchanged workspace did not reuse the vector index")
	}

	if _, err := svc.Call("gts_refactor", map[string]any{
		"selector": "function_definition[name=/^OldName$/]",
		"new_name": "NewName",
		"write":    true,
	}); err != nil {
		t.Fatal(err)
	}
	if _, exists := manager.semantic[key]; exists {
		t.Fatal("refactor left the semantic workspace cached")
	}
	args["query"] = "NewName"
	search("NewName")
	if manager.semantic[key].index == before {
		t.Fatal("refactor reused the invalidated index")
	}
}

func TestSemanticMCPUsesWorkspaceRootWithSnapshot(t *testing.T) {
	original, relocated := t.TempDir(), t.TempDir()
	const source = "package p\nfunc Alpha() {}\nfunc Beta() { /* planetary orbit */ }\n"
	writeMCPFreshnessSource(t, original, "main.go", source)
	writeMCPFreshnessSource(t, relocated, "main.go", source)
	cache := filepath.Join(t.TempDir(), ".canopyindex")
	saveMCPFreshnessCache(t, original, cache)
	snapshot, err := index.Load(cache)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(original, "main.go")); err != nil {
		t.Fatal(err)
	}

	svc := NewService(relocated, cache)
	args := map[string]any{
		"query": "planetary orbit", "kind": "function_definition", "top": 1, "hybrid": false,
	}
	got, err := svc.Call("canopy_semantic_search", args)
	if err != nil {
		t.Fatal(err)
	}
	hits := got.(semanticResult).Hits
	if len(hits) != 1 || hits[0].Name != "Beta" {
		t.Fatalf("search for function body = %+v", hits)
	}
	baseline, err := vectorindex.BuildFromIndex(snapshot, original, vectorindex.BuildOptions{})
	if err != nil {
		t.Fatal(err)
	}
	pure, err := baseline.Search(t.Context(), "planetary orbit", vectorindex.SearchOptions{Top: 1, Kind: "function_definition"})
	if err != nil || slices.Equal(pure, hits) {
		t.Fatalf("missing source search = %+v, %v; relocated workspace hits = %+v", pure, err, hits)
	}
	saved := maps.Clone(args)
	saved["vector_index"] = vectorindex.DefaultVectorCachePath(cache)
	reopened, err := svc.Call("canopy_semantic_search", saved)
	if err != nil || !slices.Equal(reopened.(semanticResult).Hits, hits) {
		t.Fatalf("companion search = %+v, %v", reopened, err)
	}
}
