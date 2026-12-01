package mcp

import (
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

func TestWorkspaceCacheReusesIndexAndGraphAcrossTools(t *testing.T) {
	root := t.TempDir()
	mainSrc := `package sample

type Engine struct {
	Name string
}

func (e *Engine) Run() {
	helper()
}

func helper() {}
`
	testSrc := `package sample

import "testing"

func TestEngineRun(t *testing.T) {
	var e Engine
	e.Run()
}
`
	if err := os.WriteFile(filepath.Join(root, "go.mod"), []byte("module sample\n\ngo 1.24\n"), 0o644); err != nil {
		t.Fatalf("write go.mod: %v", err)
	}
	if err := os.WriteFile(filepath.Join(root, "engine.go"), []byte(mainSrc), 0o644); err != nil {
		t.Fatalf("write engine.go: %v", err)
	}
	if err := os.WriteFile(filepath.Join(root, "engine_test.go"), []byte(testSrc), 0o644); err != nil {
		t.Fatalf("write engine_test.go: %v", err)
	}

	svc := NewService(root, "")
	wm := svc.workspaceManager()

	// Index-only tools should build the index once and not build xref at all.
	if _, err := svc.Call("gts_grep", map[string]any{"selector": "function_definition"}); err != nil {
		t.Fatalf("gts_grep: %v", err)
	}
	if _, err := svc.Call("gts_map", map[string]any{}); err != nil {
		t.Fatalf("gts_map: %v", err)
	}
	if _, err := svc.Call("gts_refs", map[string]any{"name": "helper"}); err != nil {
		t.Fatalf("gts_refs: %v", err)
	}
	if got := wm.IndexBuildCount(); got != 1 {
		t.Fatalf("expected IndexBuildCount=1 after index-only calls, got %d", got)
	}
	if got := wm.GraphBuildCount(); got != 0 {
		t.Fatalf("expected GraphBuildCount=0 before graph tools, got %d", got)
	}

	// Graph-using tools (including gts_context bundle + legacy semantic) must build xref once and reuse it.
	calls := []struct {
		tool string
		args map[string]any
	}{
		{"gts_callgraph", map[string]any{"name": "Run", "depth": 2}},
		{"gts_dead", map[string]any{}},
		{"gts_context", map[string]any{
			"task": "debug Engine Run",
			"mode": "debug",
			"selectors": []any{
				map[string]any{"file": "engine.go", "symbol": "Run", "required": true},
			},
			"tokens": 1500,
		}},
		{"gts_context", map[string]any{
			"file":           "engine.go",
			"line":           7,
			"semantic":       true,
			"semantic_depth": 2,
		}},
		{"gts_types", map[string]any{}},
		{"gts_coupling", map[string]any{}},
		{"gts_complexity", map[string]any{}},
		{"gts_risk", map[string]any{}},
	}
	for _, tc := range calls {
		if _, err := svc.Call(tc.tool, tc.args); err != nil {
			t.Fatalf("%s failed: %v", tc.tool, err)
		}
	}

	if got := wm.IndexBuildCount(); got != 1 {
		t.Fatalf("expected IndexBuildCount=1 across repeated unchanged calls, got %d", got)
	}
	if got := wm.GraphBuildCount(); got != 1 {
		t.Fatalf("expected GraphBuildCount=1 across all graph/context calls, got %d", got)
	}
}

func TestWorkspaceCacheRefreshesOnFileEditAndAdd(t *testing.T) {
	root := t.TempDir()
	srcPath := filepath.Join(root, "main.go")
	if err := os.WriteFile(srcPath, []byte("package sample\n\nfunc BeforeEdit() {}\n"), 0o644); err != nil {
		t.Fatalf("write main.go: %v", err)
	}

	svc := NewService(root, "")
	wm := svc.workspaceManager()

	res1, err := svc.Call("gts_grep", map[string]any{"selector": "function_definition[name=/^BeforeEdit$/]"})
	if err != nil {
		t.Fatalf("first gts_grep: %v", err)
	}
	if res1.(map[string]any)["count"].(int) != 1 {
		t.Fatalf("expected BeforeEdit count=1, got %v", res1)
	}
	if wm.IndexBuildCount() != 1 {
		t.Fatalf("expected IndexBuildCount=1, got %d", wm.IndexBuildCount())
	}

	// Edit file and advance modtime explicitly to avoid coarse filesystem tick ambiguity.
	edited := "package sample\n\nfunc AfterEditRenamedSymbol() {}\n"
	if err := os.WriteFile(srcPath, []byte(edited), 0o644); err != nil {
		t.Fatalf("rewrite main.go: %v", err)
	}
	future := time.Now().Add(2 * time.Second)
	_ = os.Chtimes(srcPath, future, future)

	res2, err := svc.Call("gts_grep", map[string]any{"selector": "function_definition[name=/^AfterEditRenamedSymbol$/]"})
	if err != nil {
		t.Fatalf("second gts_grep: %v", err)
	}
	if res2.(map[string]any)["count"].(int) != 1 {
		t.Fatalf("expected AfterEditRenamedSymbol count=1 after edit, got %v", res2)
	}
	resOld, err := svc.Call("gts_grep", map[string]any{"selector": "function_definition[name=/^BeforeEdit$/]"})
	if err != nil {
		t.Fatalf("old check gts_grep: %v", err)
	}
	if resOld.(map[string]any)["count"].(int) != 0 {
		t.Fatalf("expected BeforeEdit count=0 after edit, got %v", resOld)
	}
	if wm.IndexBuildCount() != 2 {
		t.Fatalf("expected IndexBuildCount=2 after one edit + reuse, got %d", wm.IndexBuildCount())
	}

	// Add a new file and verify cache refreshes again.
	if err := os.WriteFile(filepath.Join(root, "extra.go"), []byte("package sample\n\nfunc NewlyAdded() {}\n"), 0o644); err != nil {
		t.Fatalf("write extra.go: %v", err)
	}
	res3, err := svc.Call("gts_grep", map[string]any{"selector": "function_definition[name=/^NewlyAdded$/]"})
	if err != nil {
		t.Fatalf("third gts_grep: %v", err)
	}
	if res3.(map[string]any)["count"].(int) != 1 {
		t.Fatalf("expected NewlyAdded count=1 after adding file, got %v", res3)
	}
	if wm.IndexBuildCount() != 3 {
		t.Fatalf("expected IndexBuildCount=3 after file add, got %d", wm.IndexBuildCount())
	}
}

func TestWorkspaceCacheExplicitCacheKeyedAndReusable(t *testing.T) {
	testDir := t.TempDir()
	root := filepath.Join(testDir, "repo")
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatalf("mkdir repo: %v", err)
	}
	writeMCPFreshnessSource(t, root, "main.go", "package sample\n\nfunc SnapFunc() {}\n")
	cachePath := filepath.Join(testDir, "snap.json")
	saveMCPFreshnessCache(t, root, cachePath)

	svc := NewService(root, cachePath)
	wm := svc.workspaceManager()

	for range 3 {
		if _, err := svc.Call("gts_callgraph", map[string]any{"name": "SnapFunc"}); err != nil {
			t.Fatalf("gts_callgraph: %v", err)
		}
	}
	if wm.IndexBuildCount() != 1 || wm.GraphBuildCount() != 1 {
		t.Fatalf("expected 1 index load and 1 graph build for explicit cache, got index=%d graph=%d", wm.IndexBuildCount(), wm.GraphBuildCount())
	}

	// Updating the cache file on disk invalidates the cached snapshot entry.
	writeMCPFreshnessSource(t, root, "main.go", "package sample\n\nfunc UpdatedSnapFunc() {}\n")
	saveMCPFreshnessCache(t, root, cachePath)
	future := time.Now().Add(2 * time.Second)
	_ = os.Chtimes(cachePath, future, future)

	res, err := svc.Call("gts_grep", map[string]any{"selector": "function_definition[name=/^UpdatedSnapFunc$/]"})
	if err != nil {
		t.Fatalf("gts_grep after cache update: %v", err)
	}
	if res.(map[string]any)["count"].(int) != 1 {
		t.Fatalf("expected UpdatedSnapFunc=1 after explicit cache rewrite, got %v", res)
	}
	if wm.IndexBuildCount() != 2 {
		t.Fatalf("expected IndexBuildCount=2 after cache file rewrite, got %d", wm.IndexBuildCount())
	}
}

func TestWorkspaceCacheConcurrentAccessRace(t *testing.T) {
	root := t.TempDir()
	src := `package sample

func Alpha() { Beta() }
func Beta()  { Gamma() }
func Gamma() {}
`
	if err := os.WriteFile(filepath.Join(root, "main.go"), []byte(src), 0o644); err != nil {
		t.Fatalf("write main.go: %v", err)
	}

	svc := NewService(root, "")
	wm := svc.workspaceManager()

	const workers = 16
	var wg sync.WaitGroup
	errCh := make(chan error, workers)
	wg.Add(workers)
	for i := range workers {
		go func(id int) {
			defer wg.Done()
			var err error
			switch id % 4 {
			case 0:
				_, err = svc.Call("gts_grep", map[string]any{"selector": "function_definition"})
			case 1:
				_, err = svc.Call("gts_callgraph", map[string]any{"name": "Alpha", "depth": 2})
			case 2:
				_, err = svc.Call("gts_dead", map[string]any{})
			case 3:
				_, err = svc.Call("gts_context", map[string]any{
					"task": "trace Alpha",
					"mode": "debug",
					"selectors": []any{
						map[string]any{"file": "main.go", "symbol": "Alpha", "required": true},
					},
					"tokens": 1200,
				})
			}
			if err != nil {
				errCh <- err
			}
		}(i)
	}
	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatalf("concurrent MCP call failed: %v", err)
	}

	if got := wm.IndexBuildCount(); got != 1 {
		t.Fatalf("expected singleflight IndexBuildCount=1 under concurrency, got %d", got)
	}
	if got := wm.GraphBuildCount(); got != 1 {
		t.Fatalf("expected singleflight GraphBuildCount=1 under concurrency, got %d", got)
	}
}
