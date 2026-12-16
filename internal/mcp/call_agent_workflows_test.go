package mcp

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"m31labs.dev/canopy/internal/chunk"
	"m31labs.dev/canopy/pkg/policy"
)

func TestServiceAgentWorkflows(t *testing.T) {
	tmpDir := t.TempDir()
	src := `package sample

func Entry() int {
	return helper()
}

func helper() int {
	return leaf()
}

func leaf() int {
	return 42
}
`
	if err := os.WriteFile(filepath.Join(tmpDir, "app.go"), []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}

	svc := NewService(tmpDir, "")

	// 1. gts_batch_symbols
	batchRaw, err := svc.Call("gts_batch_symbols", map[string]any{
		"names": []any{"Entry", "leaf", "MissingSymbol"},
	})
	if err != nil {
		t.Fatalf("gts_batch_symbols: %v", err)
	}
	batch := batchRaw.(map[string]any)
	if batch["count"].(int) != 2 {
		t.Fatalf("batch count = %v, want 2", batch["count"])
	}
	missing := batch["missing"].([]string)
	if len(missing) != 1 || missing[0] != "MissingSymbol" {
		t.Fatalf("missing = %v, want [MissingSymbol]", missing)
	}

	bodyRaw, err := svc.Call("gts_batch_symbols", map[string]any{
		"names": []any{"Entry"}, "include_body": true, "max_body_lines": 2,
	})
	if err != nil {
		t.Fatalf("gts_batch_symbols with body: %v", err)
	}
	bodyMatches := bodyRaw.(map[string]any)["matches"].(map[string][]batchSymbolMatch)["Entry"]
	if len(bodyMatches) != 1 || !strings.Contains(bodyMatches[0].Body, "func Entry() int") || !strings.HasSuffix(bodyMatches[0].Body, "...") {
		t.Fatalf("expected capped Entry source body, got %+v", bodyMatches)
	}

	// 2. gts_explain_path
	pathRaw, err := svc.Call("gts_explain_path", map[string]any{
		"from": "Entry",
		"to":   "leaf",
	})
	if err != nil {
		t.Fatalf("gts_explain_path: %v", err)
	}
	explained := pathRaw.(map[string]any)
	if found, _ := explained["found"].(bool); !found {
		t.Fatalf("expected path from Entry to leaf, got %+v", explained)
	}
	if explained["hops"].(int) != 2 {
		t.Fatalf("hops = %v, want 2", explained["hops"])
	}

	// 3. gts_context_for_change
	ctxRaw, err := svc.Call("gts_context_for_change", map[string]any{
		"changed_paths": []any{"app.go"},
		"tokens":        1200,
	})
	if err != nil {
		t.Fatalf("gts_context_for_change: %v", err)
	}
	resp, ok := ctxRaw.(bundleResponse)
	if !ok || resp.Content == "" || resp.Receipt.ID == "" {
		t.Fatalf("unexpected bundleResponse: %#v", ctxRaw)
	}

	// 4. gts_context with changed_paths wired
	ctx2Raw, err := svc.Call("gts_context", map[string]any{
		"changed_paths": []any{"app.go"},
		"tokens":        1200,
	})
	if err != nil {
		t.Fatalf("gts_context(changed_paths): %v", err)
	}
	resp2, ok := ctx2Raw.(bundleResponse)
	if !ok || resp2.Content == "" {
		t.Fatalf("unexpected gts_context changed_paths response: %#v", ctx2Raw)
	}
}

func TestServiceWave4ChunkPagingTestSelectionAndPolicy(t *testing.T) {
	tmpDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(tmpDir, "go.mod"), []byte("module example.com/wave4mcp\n\ngo 1.24\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(tmpDir, "calc.go"), []byte(`package sample

func Target() int {
	return 42
}

func Untested() int {
	return 99
}
`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(tmpDir, "calc_test.go"), []byte(`package sample

import "testing"

func TestTarget(t *testing.T) {
	if Target() != 42 { t.Fatal("unexpected result") }
}
`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(tmpDir, "broken.go"), []byte("package sample\nfunc Broken( {\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	svc := NewService(tmpDir, "")

	// 1. gts_chunk pagination
	page1Raw, err := svc.Call("gts_chunk", map[string]any{
		"tokens": 1200,
		"limit":  1,
		"offset": 0,
	})
	if err != nil {
		t.Fatalf("gts_chunk page 1: %v", err)
	}
	page1, ok := page1Raw.(chunk.Report)
	if !ok {
		t.Fatalf("unexpected chunk response type %T", page1Raw)
	}
	if page1.TotalChunks < 2 || page1.ChunkCount != 1 || page1.NextOffset != 1 {
		t.Fatalf("unexpected paged chunk report: %+v", page1)
	}
	page2Raw, err := svc.Call("gts_chunk", map[string]any{
		"tokens": 1200,
		"limit":  1,
		"offset": page1.NextOffset,
	})
	if err != nil {
		t.Fatalf("gts_chunk page 2: %v", err)
	}
	page2 := page2Raw.(chunk.Report)
	if page2.ChunkCount != 1 || page2.Chunks[0].Name == page1.Chunks[0].Name {
		t.Fatalf("expected distinct second chunk page, page1=%+v page2=%+v", page1.Chunks, page2.Chunks)
	}

	// 2. gts_test_selection
	selRaw, err := svc.Call("gts_test_selection", map[string]any{
		"changed_paths": []any{"calc.go"},
	})
	if err != nil {
		t.Fatalf("gts_test_selection: %v", err)
	}
	sel := selRaw.(map[string]any)
	matched := sel["matched_symbols"].([]string)
	if len(matched) == 0 {
		t.Fatalf("expected matched_symbols for calc.go, got %+v", sel)
	}
	rawTests := sel["tests"]
	if rawTests == nil {
		t.Fatalf("expected tests slice in gts_test_selection result: %+v", sel)
	}

	// 3. gts_policy_check pass & fail (min_coverage)
	passRaw, err := svc.Call("gts_policy_check", map[string]any{
		"min_coverage": 0.1,
	})
	if err != nil {
		t.Fatalf("gts_policy_check pass: %v", err)
	}
	passMap := passRaw.(map[string]any)
	if passed, _ := passMap["passed"].(bool); !passed {
		t.Fatalf("expected policy pass at min_coverage=0.1, got %+v", passMap)
	}

	failRaw, err := svc.Call("gts_policy_check", map[string]any{
		"min_coverage": 0.99,
	})
	if err != nil {
		t.Fatalf("gts_policy_check fail: %v", err)
	}
	failMap := failRaw.(map[string]any)
	if passed, _ := failMap["passed"].(bool); passed {
		t.Fatalf("expected policy failure at min_coverage=0.99, got %+v", failMap)
	}
	findings := failMap["findings"].([]policy.Finding)
	if len(findings) == 0 {
		t.Fatalf("expected policy findings on failure, got %+v", failMap)
	}
	// fail_on_parse_errors and max_untrusted_files are exposed and wired as policy gates.
	parseRaw, err := svc.Call("gts_policy_check", map[string]any{"fail_on_parse_errors": true})
	if err != nil {
		t.Fatalf("gts_policy_check fail_on_parse_errors: %v", err)
	}
	if _, ok := parseRaw.(map[string]any)["passed"].(bool); !ok {
		t.Fatalf("expected parse-health gate result, got %+v", parseRaw)
	}
	untrustedRaw, err := svc.Call("gts_policy_check", map[string]any{"max_untrusted_files": -1})
	if err != nil {
		t.Fatalf("gts_policy_check max_untrusted_files: %v", err)
	}
	if passed, _ := untrustedRaw.(map[string]any)["passed"].(bool); passed {
		t.Fatalf("expected max_untrusted_files gate failure, got %+v", untrustedRaw)
	}
}
