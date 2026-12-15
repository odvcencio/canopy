package deps

import (
	"reflect"
	"testing"
)

func TestDetectCycles_NoCycles(t *testing.T) {
	graph := map[string][]string{
		"a": {"b"},
		"b": {"c"},
		"c": {},
	}
	cycles := DetectCycles(graph)
	if len(cycles) != 0 {
		t.Errorf("expected 0 cycles, got %d", len(cycles))
	}
}

func TestDetectCycles_SimpleCycle(t *testing.T) {
	graph := map[string][]string{
		"a": {"b"},
		"b": {"a"},
	}
	cycles := DetectCycles(graph)
	if len(cycles) != 1 {
		t.Fatalf("expected 1 cycle, got %d", len(cycles))
	}
	if len(cycles[0].Path) < 3 { // a -> b -> a
		t.Errorf("cycle too short: %v", cycles[0].Path)
	}
}

func TestDetectCycles_TriangleCycle(t *testing.T) {
	graph := map[string][]string{
		"a": {"b"},
		"b": {"c"},
		"c": {"a"},
	}
	cycles := DetectCycles(graph)
	if len(cycles) != 1 {
		t.Fatalf("expected 1 cycle, got %d", len(cycles))
	}
	if len(cycles[0].Path) != 4 { // a -> b -> c -> a
		t.Errorf("expected path length 4, got %d: %v", len(cycles[0].Path), cycles[0].Path)
	}
}

func TestDetectCycles_MultipleCycles(t *testing.T) {
	graph := map[string][]string{
		"a": {"b"},
		"b": {"a"},
		"x": {"y"},
		"y": {"x"},
	}
	cycles := DetectCycles(graph)
	if len(cycles) != 2 {
		t.Fatalf("expected 2 cycles, got %d: %v", len(cycles), cycles)
	}
}

func TestDetectCycles_SelfLoop(t *testing.T) {
	graph := map[string][]string{
		"a": {"a"},
	}
	cycles := DetectCycles(graph)
	if len(cycles) != 1 {
		t.Fatalf("expected 1 cycle, got %d", len(cycles))
	}
	if len(cycles[0].Path) != 2 { // a -> a
		t.Errorf("expected path length 2, got %d: %v", len(cycles[0].Path), cycles[0].Path)
	}
}

func TestDetectCycles_DisjointGraphs(t *testing.T) {
	graph := map[string][]string{
		"a": {"b"},
		"b": {},
		"c": {"d"},
		"d": {"e"},
		"e": {"c"},
	}
	cycles := DetectCycles(graph)
	if len(cycles) != 1 {
		t.Fatalf("expected 1 cycle, got %d: %v", len(cycles), cycles)
	}
}

func TestGraphFromEdges(t *testing.T) {
	edges := []Edge{
		{From: "a", To: "b", Internal: true},
		{From: "b", To: "c", Internal: true},
		{From: "c", To: "ext/lib", Internal: false},
	}
	graph := GraphFromEdges(edges)
	if len(graph) != 2 {
		t.Errorf("expected 2 entries, got %d", len(graph))
	}
	if len(graph["a"]) != 1 || graph["a"][0] != "b" {
		t.Errorf("unexpected adjacency for a: %v", graph["a"])
	}
}

func TestDeduplicateCycles_Rotations(t *testing.T) {
	// A->B->C->A and B->C->A->B are the same cycle
	cycles := []Cycle{
		{Path: []string{"a", "b", "c", "a"}},
		{Path: []string{"b", "c", "a", "b"}},
		{Path: []string{"c", "a", "b", "c"}},
	}
	result := deduplicateCycles(cycles)
	if len(result) != 1 {
		t.Errorf("expected 1 unique cycle, got %d: %v", len(result), result)
	}
}

// Regression: sibling DFS branches sharing the stack slice must not
// overwrite each other's backing array (append(stack, node) aliasing).
// Both branches below lead back to "a" through different nodes; each
// reported cycle must contain its own branch's nodes, in order.
func TestDetectCycles_SiblingBranchesSharedPrefix(t *testing.T) {
	graph := map[string][]string{
		"a": {"b"},
		"b": {"c"},
		"c": {"d"},
		"d": {"e", "f"},
		"e": {"a"},
		"f": {"g"},
		"g": {"a"},
	}
	cycles := DetectCycles(graph)
	want := []Cycle{
		{Path: []string{"a", "b", "c", "d", "e", "a"}},
		{Path: []string{"a", "b", "c", "d", "f", "g", "a"}},
	}
	if !reflect.DeepEqual(cycles, want) {
		t.Fatalf("expected cycles %v, got %v", want, cycles)
	}
}

func TestDetectCycles_SiblingBranchesAtRoot(t *testing.T) {
	graph := map[string][]string{
		"a": {"b", "c"},
		"b": {"d"},
		"c": {"f"},
		"d": {"e"},
		"e": {"a"},
		"f": {"g"},
		"g": {"a"},
	}
	cycles := DetectCycles(graph)
	want := []Cycle{
		{Path: []string{"a", "b", "d", "e", "a"}},
		{Path: []string{"a", "c", "f", "g", "a"}},
	}
	if !reflect.DeepEqual(cycles, want) {
		t.Fatalf("expected cycles %v, got %v", want, cycles)
	}
}

// Regression: when the lexicographically smallest element repeats in
// the cycle body, canonicalKey must compare full rotated sequences.
// Rotations "a->b->a->c" and "a->c->a->b" both start with the smallest
// element "a"; picking only the first "a" gives them different keys.
func TestCanonicalKey_RepeatedSmallestElement(t *testing.T) {
	rotations := [][]string{
		{"a", "b", "a", "c", "a"},
		{"a", "c", "a", "b", "a"},
		{"b", "a", "c", "a", "b"},
		{"c", "a", "b", "a", "c"},
	}
	for _, path := range rotations {
		if got, want := canonicalKey(path), "a -> b -> a -> c"; got != want {
			t.Errorf("canonicalKey(%v) = %q, want %q", path, got, want)
		}
	}
}

func TestCanonicalKey_RepeatedSmallestDistinctCycles(t *testing.T) {
	base := canonicalKey([]string{"a", "b", "a", "c", "a"})
	for _, path := range [][]string{
		{"a", "b", "a", "d", "a"},
		{"a", "c", "a", "c", "a"},
		{"a", "c", "a", "d", "a"},
	} {
		if got := canonicalKey(path); got == base {
			t.Errorf("canonicalKey(%v) = %q, must differ from %q", path, got, base)
		}
	}
}

func TestDeduplicateCycles_RepeatedSmallestElement(t *testing.T) {
	cycles := []Cycle{
		{Path: []string{"a", "c", "a", "b", "a"}},
		{Path: []string{"a", "b", "a", "c", "a"}},
		{Path: []string{"b", "a", "c", "a", "b"}},
		{Path: []string{"a", "b", "a", "d", "a"}},
	}
	result := deduplicateCycles(cycles)
	if len(result) != 2 {
		t.Fatalf("expected 2 unique cycles, got %d: %v", len(result), result)
	}
}
