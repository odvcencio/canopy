package mcp

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func writeLimitTestProject(t *testing.T) string {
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

func TestValidateToolArgsRejectsUnknownAndAcceptsDeclaredLimit(t *testing.T) {
	svc := NewService(".", "")

	if err := svc.validateToolArgs("gts_refs", map[string]any{"name": "A", "bogus": 1}); err == nil {
		t.Fatal("validateToolArgs accepted unknown gts_refs argument")
	} else if !strings.Contains(err.Error(), `"bogus"`) {
		t.Fatalf("error should name the unknown argument, got %v", err)
	}
	if err := svc.validateToolArgs("gts_refs", map[string]any{"name": "A", "limit": float64(2)}); err != nil {
		t.Fatalf("validateToolArgs rejected declared gts_refs limit: %v", err)
	}
	if err := svc.validateToolArgs("gts_dead", map[string]any{"limit": 2}); err != nil {
		t.Fatalf("validateToolArgs rejected declared gts_dead limit: %v", err)
	}
	if err := svc.validateToolArgs("gts_dead", map[string]any{"nope": true}); err == nil {
		t.Fatal("validateToolArgs accepted unknown gts_dead argument")
	}
	if err := svc.validateToolArgs("gts_refs", nil); err != nil {
		t.Fatalf("empty args must validate, got %v", err)
	}

	// Through Call the rejection happens before any index load: the
	// root does not exist, so an unknown-argument error proves
	// validation ran first.
	missing := NewService(filepath.Join(t.TempDir(), "does-not-exist"), "")
	if _, err := missing.Call("gts_refs", map[string]any{"name": "A", "bogus": 1}); err == nil || !strings.Contains(err.Error(), "unknown argument") {
		t.Fatalf("Call must surface the unknown-argument error, got %v", err)
	}
}

func TestSemanticSearchAliasMatchesCanopyTool(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "cache.go"), []byte("package p\nfunc WriteCacheEntry() {}\nfunc EncodeImage() {}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	svc := NewService(dir, "")

	tools := svc.Tools()
	byName := make(map[string]Tool, len(tools))
	for _, tool := range tools {
		byName[tool.Name] = tool
	}
	alias, ok := byName["gts_semantic_search"]
	if !ok {
		t.Fatal("gts_semantic_search alias missing from Tools()")
	}
	canopy, ok := byName["canopy_semantic_search"]
	if !ok {
		t.Fatal("canopy_semantic_search missing from Tools()")
	}
	if alias.Description != canopy.Description {
		t.Fatalf("alias description drifted: %q vs %q", alias.Description, canopy.Description)
	}
	for _, key := range []string{"query", "top", "hybrid"} {
		props := alias.InputSchema["properties"].(map[string]any)
		if _, exists := props[key]; !exists {
			t.Fatalf("alias schema missing property %q", key)
		}
	}

	// The alias must dispatch to the same handler, not just be listed.
	got, err := svc.Call("gts_semantic_search", map[string]any{
		"query": "write cache entry", "top": float64(1), "lang": "go", "kind": "function_definition", "file": "cache.go", "fastscan": true,
	})
	if err != nil {
		t.Fatalf("gts_semantic_search call: %v", err)
	}
	result, ok := got.(semanticResult)
	if !ok {
		t.Fatalf("expected semanticResult, got %T", got)
	}
	if result.Count != 1 || len(result.Hits) != 1 || result.Hits[0].Name != "WriteCacheEntry" {
		t.Fatalf("alias search hits = %+v, want single WriteCacheEntry hit", result)
	}
}

func TestToolAnnotationsArePresentAndTyped(t *testing.T) {
	svc := NewService(".", "")
	tools := svc.Tools()
	if len(tools) == 0 {
		t.Fatal("no tools")
	}
	for _, tool := range tools {
		if tool.Annotations == nil {
			t.Fatalf("tool %q has no annotations", tool.Name)
			continue
		}
		if tool.Annotations.ReadOnlyHint == nil || tool.Annotations.DestructiveHint == nil {
			t.Fatalf("tool %q annotations must set both hints: %+v", tool.Name, tool.Annotations)
		}
		wantReadOnly := tool.Name != "gts_refactor"
		if *tool.Annotations.ReadOnlyHint != wantReadOnly {
			t.Fatalf("tool %q readOnlyHint=%v, want %v", tool.Name, *tool.Annotations.ReadOnlyHint, wantReadOnly)
		}
		if *tool.Annotations.DestructiveHint == wantReadOnly && tool.Name != "gts_refactor" {
			t.Fatalf("tool %q destructiveHint=%v, want false", tool.Name, *tool.Annotations.DestructiveHint)
		}
		if tool.Name == "gts_refactor" && !*tool.Annotations.DestructiveHint {
			t.Fatal("gts_refactor must be marked destructive")
		}
	}

	// Wire shape: pointer fields marshal under their camelCase MCP
	// names, and unspecified hints are omitted entirely.
	raw, err := json.Marshal(ToolAnnotations{ReadOnlyHint: boolPtr(true), DestructiveHint: boolPtr(false)})
	if err != nil {
		t.Fatal(err)
	}
	if string(raw) != `{"readOnlyHint":true,"destructiveHint":false}` {
		t.Fatalf("annotations JSON = %s", raw)
	}
	raw, err = json.Marshal(ToolAnnotations{})
	if err != nil {
		t.Fatal(err)
	}
	if string(raw) != `{}` {
		t.Fatalf("unspecified annotations must omit both hints, got %s", raw)
	}
}

func refsMatches(t *testing.T, result any) []any {
	t.Helper()
	m, ok := result.(map[string]any)
	if !ok {
		t.Fatalf("expected map result, got %T", result)
	}
	// matches is a concrete slice type; re-decode through JSON for a
	// uniform view without depending on the element type name.
	raw, err := json.Marshal(m["matches"])
	if err != nil {
		t.Fatal(err)
	}
	var decoded []any
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatal(err)
	}
	return decoded
}

func TestGTSRefsLimitAndTruncated(t *testing.T) {
	dir := writeLimitTestProject(t)
	svc := NewService(dir, "")

	call := func(args map[string]any) map[string]any {
		t.Helper()
		raw, err := svc.Call("gts_refs", args)
		if err != nil {
			t.Fatalf("gts_refs %v: %v", args, err)
		}
		m, ok := raw.(map[string]any)
		if !ok {
			t.Fatalf("expected map, got %T", raw)
		}
		return m
	}

	// Unlimited (absent, 0, and negative limits all preserve the
	// pre-existing {matches, count} shape with no truncated flag).
	for _, limitArg := range []map[string]any{
		{"name": "A"},
		{"name": "A", "limit": 0},
		{"name": "A", "limit": -1},
	} {
		result := call(limitArg)
		if got := refsMatches(t, result); len(got) != 3 {
			t.Fatalf("unlimited refs %v: got %d matches, want 3", limitArg, len(got))
		}
		if result["count"] != 3 {
			t.Fatalf("unlimited refs %v: count=%v, want 3", limitArg, result["count"])
		}
		if _, present := result["truncated"]; present {
			t.Fatalf("unlimited refs %v: truncated must be absent, got %v", limitArg, result["truncated"])
		}
	}

	// Limited: deterministic first page in sorted order, truncated
	// flagged, count mirrors the returned page (CLI parity).
	limited := call(map[string]any{"name": "A", "limit": 2})
	matches := refsMatches(t, limited)
	if len(matches) != 2 {
		t.Fatalf("limit=2: got %d matches, want 2 (%v)", len(matches), matches)
	}
	if limited["truncated"] != true {
		t.Fatalf("limit=2 must set truncated=true, got %v", limited["truncated"])
	}
	if limited["count"] != 2 {
		t.Fatalf("limit=2 count=%v, want returned page size 2", limited["count"])
	}
	first := matches[0].(map[string]any)
	second := matches[1].(map[string]any)
	if first["start_line"] != float64(8) || second["start_line"] != float64(9) {
		t.Fatalf("limit=2 must keep sorted order (lines 8,9), got %v, %v", first["start_line"], second["start_line"])
	}

	// float64 limits (as decoded from JSON-RPC) behave identically.
	limitedFloat := call(map[string]any{"name": "A", "limit": float64(1)})
	if got := refsMatches(t, limitedFloat); len(got) != 1 {
		t.Fatalf("limit=1.0: got %d matches, want 1", len(got))
	}
	if limitedFloat["truncated"] != true {
		t.Fatalf("limit=1.0 must truncate, got %v", limitedFloat)
	}

	// A limit larger than the result set does not truncate.
	roomy := call(map[string]any{"name": "A", "limit": 100})
	if _, present := roomy["truncated"]; present {
		t.Fatalf("limit=100 over 3 matches must not truncate, got %+v", roomy)
	}

	// Schema advertises the limit argument validateToolArgs accepts.
	var refsTool *Tool
	for i := range svc.Tools() {
		if svc.Tools()[i].Name == "gts_refs" {
			refsTool = &svc.Tools()[i]
			break
		}
	}
	if refsTool == nil {
		t.Fatal("gts_refs tool missing")
	}
	props := refsTool.InputSchema["properties"].(map[string]any)
	limitProp, ok := props["limit"].(map[string]any)
	if !ok || limitProp["type"] != "integer" {
		t.Fatalf("gts_refs schema limit property = %v", props["limit"])
	}
	if !slices.Contains(refsTool.InputSchema["required"].([]string), "name") {
		t.Fatal("gts_refs required must contain name")
	}
}

func TestGTSDeadLimitAndTruncated(t *testing.T) {
	dir := writeLimitTestProject(t)
	svc := NewService(dir, "")

	call := func(args map[string]any) map[string]any {
		t.Helper()
		raw, err := svc.Call("gts_dead", args)
		if err != nil {
			t.Fatalf("gts_dead %v: %v", args, err)
		}
		m, ok := raw.(map[string]any)
		if !ok {
			t.Fatalf("expected map, got %T", raw)
		}
		return m
	}
	deadNames := func(result map[string]any) []string {
		matches := refsMatches(t, result)
		names := make([]string, 0, len(matches))
		for _, m := range matches {
			names = append(names, m.(map[string]any)["name"].(string))
		}
		return names
	}

	// Unlimited: Dead1, Dead2 and C are dead functions; no truncated key.
	for _, limitArg := range []map[string]any{
		{"kind": "function"},
		{"kind": "function", "limit": 0},
		{"kind": "function", "limit": -5},
	} {
		result := call(limitArg)
		if result["count"] != 3 {
			t.Fatalf("unlimited dead %v: count=%v, want 3", limitArg, result["count"])
		}
		if _, present := result["truncated"]; present {
			t.Fatalf("unlimited dead %v: truncated must be absent, got %v", limitArg, result["truncated"])
		}
		if names := deadNames(result); !slices.Equal(names, []string{"Dead1", "Dead2", "C"}) {
			t.Fatalf("unlimited dead names = %v, want [Dead1 Dead2 C]", names)
		}
		if result["kind"] != "function" {
			t.Fatalf("kind=%v, want function", result["kind"])
		}
	}

	limited := call(map[string]any{"kind": "function", "limit": 2})
	if limited["truncated"] != true {
		t.Fatalf("limit=2 must set truncated=true, got %v", limited["truncated"])
	}
	if limited["count"] != 2 {
		t.Fatalf("limit=2 count=%v, want returned page size 2", limited["count"])
	}
	if names := deadNames(limited); !slices.Equal(names, []string{"Dead1", "Dead2"}) {
		t.Fatalf("limit=2 names = %v, want first page [Dead1 Dead2]", names)
	}
	if limited["scanned"] == 0 {
		t.Fatal("scanned must still report the full scanned count when limited")
	}

	roomy := call(map[string]any{"kind": "function", "limit": 99})
	if _, present := roomy["truncated"]; present {
		t.Fatalf("limit=99 over 3 matches must not truncate, got %+v", roomy)
	}
}
