package mcp

import (
	"os"
	"path/filepath"
	"testing"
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
