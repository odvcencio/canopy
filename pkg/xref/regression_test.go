package xref

import (
	"fmt"
	"testing"

	"m31labs.dev/canopy/pkg/model"
)

// Regression: FindDefinitions must resolve through callableByName instead
// of scanning every definition, while preserving exact/regex/file/kind
// filtering and excluding non-callable definitions.
func TestRegressionFindDefinitionsViaCallableByName(t *testing.T) {
	files := []model.FileSummary{
		{
			Path: "a.go",
			Symbols: []model.Symbol{
				{File: "a.go", Kind: "function_definition", Name: "Foo", StartLine: 1, EndLine: 3},
				{File: "a.go", Kind: "function_definition", Name: "Bar", StartLine: 5, EndLine: 7},
				{File: "a.go", Kind: "class_definition", Name: "Baz", StartLine: 9, EndLine: 12},
			},
		},
		{
			Path: "b.go",
			Symbols: []model.Symbol{
				{File: "b.go", Kind: "function_definition", Name: "Foo", StartLine: 1, EndLine: 3},
			},
		},
	}
	// Filler definitions: an indexed lookup must not be confused by them.
	var fillerSymbols []model.Symbol
	for i := 0; i < 50; i++ {
		name := fmt.Sprintf("Filler%d", i)
		fillerSymbols = append(fillerSymbols, model.Symbol{
			File: "filler.go", Kind: "function_definition", Name: name,
			StartLine: 1 + i*2, EndLine: 2 + i*2,
		})
	}
	files = append(files, model.FileSummary{Path: "filler.go", Symbols: fillerSymbols})

	graph, err := Build(&model.Index{Root: "/tmp/findindex", Files: files})
	if err != nil {
		t.Fatalf("Build returned error: %v", err)
	}

	// callableByName indices must point at the matching definitions in
	// the final (sorted) Definitions slice.
	for _, idx := range graph.callableByName["Foo"] {
		if graph.Definitions[idx].Name != "Foo" {
			t.Fatalf("callableByName[Foo] index %d points at %q", idx, graph.Definitions[idx].Name)
		}
	}
	if len(graph.callableByName["Baz"]) != 0 {
		t.Fatalf("non-callable Baz must not be in callableByName, got %v", graph.callableByName["Baz"])
	}

	matches, err := graph.FindDefinitions("Foo", false)
	if err != nil {
		t.Fatalf("FindDefinitions returned error: %v", err)
	}
	if len(matches) != 2 {
		t.Fatalf("expected 2 Foo matches (a.go and b.go), got %d: %+v", len(matches), matches)
	}

	matches, err = graph.FindDefinitions("Baz", false)
	if err != nil {
		t.Fatalf("FindDefinitions returned error: %v", err)
	}
	if len(matches) != 0 {
		t.Fatalf("expected 0 matches for non-callable Baz, got %d", len(matches))
	}

	// Regex mode resolves via the distinct names in callableByName.
	matches, err = graph.FindDefinitions("^Foo$", true)
	if err != nil {
		t.Fatalf("FindDefinitions regex returned error: %v", err)
	}
	if len(matches) != 2 {
		t.Fatalf("expected 2 regex Foo matches, got %d", len(matches))
	}
	matches, err = graph.FindDefinitions("^Filler1[0-9]?$", true)
	if err != nil {
		t.Fatalf("FindDefinitions regex returned error: %v", err)
	}
	// "^Filler1[0-9]?$" matches Filler1 and Filler10-Filler19 = 11 names.
	if len(matches) != 11 {
		t.Fatalf("expected 11 regex Filler matches, got %d", len(matches))
	}

	// File filter still applies on the indexed path.
	matches, err = graph.FindDefinitionsWithOptions("Foo", FindDefinitionOptions{File: "b.go"})
	if err != nil {
		t.Fatalf("FindDefinitionsWithOptions returned error: %v", err)
	}
	if len(matches) != 1 || matches[0].File != "b.go" {
		t.Fatalf("expected only the b.go Foo, got %+v", matches)
	}
}

// Graphs built by hand (no index maps) must keep working via the scan
// fallback.
func TestRegressionFindDefinitionsWithoutIndexMaps(t *testing.T) {
	graph := &Graph{Definitions: []Definition{
		{ID: "a.go:function_definition:Foo:1", File: "a.go", Kind: "function_definition", Name: "Foo", StartLine: 1, EndLine: 2, Callable: true},
		{ID: "a.go:class_definition:Foo:5", File: "a.go", Kind: "class_definition", Name: "Foo", StartLine: 5, EndLine: 8, Callable: false},
		{ID: "a.go:function_definition:Bar:10", File: "a.go", Kind: "function_definition", Name: "Bar", StartLine: 10, EndLine: 11, Callable: true},
	}}

	matches, err := graph.FindDefinitions("Foo", false)
	if err != nil {
		t.Fatalf("FindDefinitions returned error: %v", err)
	}
	if len(matches) != 1 || !matches[0].Callable {
		t.Fatalf("expected the single callable Foo, got %+v", matches)
	}
}

// Regression: WalkWithDepth records BFS depths (roots at 0) and otherwise
// matches Walk, including depth clamping and reverse traversal.
func TestRegressionWalkWithDepthRecordsDepths(t *testing.T) {
	idx := &model.Index{
		Root: "/tmp/walkdepth2",
		Files: []model.FileSummary{
			{
				Path: "deep.go",
				Symbols: []model.Symbol{
					{File: "deep.go", Kind: "function_definition", Name: "A", StartLine: 1, EndLine: 5},
					{File: "deep.go", Kind: "function_definition", Name: "B", StartLine: 7, EndLine: 11},
					{File: "deep.go", Kind: "function_definition", Name: "C", StartLine: 13, EndLine: 17},
					{File: "deep.go", Kind: "function_definition", Name: "D", StartLine: 19, EndLine: 21},
				},
				References: []model.Reference{
					{File: "deep.go", Kind: "reference.call", Name: "B", StartLine: 3, EndLine: 3, StartColumn: 2, EndColumn: 3},
					{File: "deep.go", Kind: "reference.call", Name: "C", StartLine: 9, EndLine: 9, StartColumn: 2, EndColumn: 3},
					{File: "deep.go", Kind: "reference.call", Name: "D", StartLine: 15, EndLine: 15, StartColumn: 2, EndColumn: 3},
				},
			},
		},
	}

	graph, err := Build(idx)
	if err != nil {
		t.Fatalf("Build returned error: %v", err)
	}
	byName := map[string]string{}
	for _, name := range []string{"A", "B", "C", "D"} {
		m, err := graph.FindDefinitions(name, false)
		if err != nil || len(m) != 1 {
			t.Fatalf("could not find definition %s", name)
		}
		byName[name] = m[0].ID
	}

	// depth=2 forward: A(0) -> B(1) -> C(2); D not reached.
	walk := graph.WalkWithDepth([]string{byName["A"]}, 2, false)
	if walk.Depth != 2 || len(walk.Nodes) != 3 || len(walk.Edges) != 2 {
		t.Fatalf("unexpected WalkWithDepth result: depth=%d nodes=%d edges=%d", walk.Depth, len(walk.Nodes), len(walk.Edges))
	}
	for name, want := range map[string]int{"A": 0, "B": 1, "C": 2} {
		got, ok := walk.DepthOf(byName[name])
		if !ok || got != want {
			t.Fatalf("DepthOf(%s) = %d, %v; want %d, true", name, got, ok, want)
		}
	}
	if _, ok := walk.DepthOf(byName["D"]); ok {
		t.Fatal("D must not be visited at depth=2")
	}
	depths := walk.NodeDepths()
	if len(depths) != 3 || depths[byName["A"]] != 0 || depths[byName["C"]] != 2 {
		t.Fatalf("unexpected NodeDepths: %v", depths)
	}
	// NodeDepths must be a copy, not an alias of the walk's internals.
	depths[byName["A"]] = 99
	if got, _ := walk.DepthOf(byName["A"]); got != 0 {
		t.Fatalf("NodeDepths aliased internal state: DepthOf(A)=%d after mutating copy", got)
	}

	// Plain Walk delegates and carries the same depth information.
	plain := graph.Walk([]string{byName["A"]}, 3, false)
	if len(plain.Nodes) != 4 || len(plain.Edges) != 3 {
		t.Fatalf("unexpected Walk result: nodes=%d edges=%d", len(plain.Nodes), len(plain.Edges))
	}
	if got, ok := plain.DepthOf(byName["D"]); !ok || got != 3 {
		t.Fatalf("Walk DepthOf(D) = %d, %v; want 3, true", got, ok)
	}

	// Reverse: D(0) -> C(1) -> B(2); A not reached.
	rev := graph.WalkWithDepth([]string{byName["D"]}, 2, true)
	if !rev.Reverse || len(rev.Nodes) != 3 {
		t.Fatalf("unexpected reverse walk: reverse=%v nodes=%d", rev.Reverse, len(rev.Nodes))
	}
	if got, ok := rev.DepthOf(byName["B"]); !ok || got != 2 {
		t.Fatalf("reverse DepthOf(B) = %d, %v; want 2, true", got, ok)
	}
	if _, ok := rev.DepthOf(byName["A"]); ok {
		t.Fatal("A must not be visited by the reverse depth=2 walk")
	}

	// depth <= 0 clamps to 1, matching Walk.
	clamped := graph.WalkWithDepth([]string{byName["A"]}, 0, false)
	if clamped.Depth != 1 || len(clamped.Nodes) != 2 {
		t.Fatalf("depth=0 must clamp to 1: depth=%d nodes=%d", clamped.Depth, len(clamped.Nodes))
	}
	if got, ok := clamped.DepthOf(byName["B"]); !ok || got != 1 {
		t.Fatalf("clamped DepthOf(B) = %d, %v; want 1, true", got, ok)
	}
}
