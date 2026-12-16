package smells

import (
	"fmt"
	"testing"

	"m31labs.dev/canopy/pkg/coupling"
	"m31labs.dev/canopy/pkg/model"
	"m31labs.dev/canopy/pkg/xref"
)

// TestUnstableDepMalformedGraphNoPanic verifies that out-of-range edge
// indices are skipped instead of panicking, while a valid edge in the same
// graph is still reported.
func TestUnstableDepMalformedGraphNoPanic(t *testing.T) {
	graph := xref.Graph{
		Definitions: []xref.Definition{
			{ID: "stable-1", File: "stable/s.go", Package: "stable", Name: "StableFn", Callable: true},
			{ID: "unstable-1", File: "unstable/u.go", Package: "unstable", Name: "UnstableFn", Callable: true},
		},
		Edges: []xref.Edge{
			{CallerIdx: -1, CalleeIdx: 1, Count: 1},
			{CallerIdx: 0, CalleeIdx: 99, Count: 1},
			{CallerIdx: 99, CalleeIdx: -5, Count: 1},
			{CallerIdx: -100, CalleeIdx: -100, Count: 1},
			{CallerIdx: 0, CalleeIdx: 1, Count: 1}, // valid stable -> unstable
			{CallerIdx: 1, CalleeIdx: 0, Count: 1}, // reverse direction, must not also fire
		},
	}
	cr := makeCouplingReport(
		coupling.PackageMetrics{Package: "stable", Instability: 0.1},
		coupling.PackageMetrics{Package: "unstable", Instability: 0.8},
	)

	// Must not panic.
	report := Detect(Input{XrefGraph: graph, Coupling: cr})

	found := 0
	for _, s := range report.Smells {
		if s.ID == "unstable_dep" {
			found++
			if s.Signals["stable_package"] != "stable" || s.Signals["unstable_package"] != "unstable" {
				t.Errorf("unexpected unstable_dep signals: %v", s.Signals)
			}
		}
	}
	if found != 1 {
		t.Errorf("expected exactly 1 unstable_dep smell from the valid edge, got %d", found)
	}
}

// TestPackageFromPathWindowsSeparators verifies that backslashes are
// normalized to forward slashes before extracting the package directory.
func TestPackageFromPathWindowsSeparators(t *testing.T) {
	tests := []struct {
		path string
		want string
	}{
		{`a\b\c.go`, "a/b"},
		{`a\b.go`, "a"},
		{`pkg\sub\file.go`, "pkg/sub"},
		{`a/b/c.go`, "a/b"},
		{`a\b/c.go`, "a/b"},
		{`a/b\c.go`, "a/b"},
		{"file.go", "."},
		{`C:\src\main.go`, "C:/src"},
	}
	for _, tt := range tests {
		if got := packageFromPath(tt.path); got != tt.want {
			t.Errorf("packageFromPath(%q) = %q, want %q", tt.path, got, tt.want)
		}
	}
}

// TestShotgunSurgeryOnlyCallable verifies that non-callable definitions are
// never reported as shotgun surgery, even with a high incoming count.
func TestShotgunSurgeryOnlyCallable(t *testing.T) {
	// Build a graph where Target has 31 incoming callers (like
	// TestShotgunSurgery), then flip Target to non-callable. Its incoming
	// count is unchanged in the graph, but it must no longer be reported.
	files := []model.FileSummary{
		{
			Path:     "pkg/core/target.go",
			Language: "go",
			Symbols: []model.Symbol{
				{File: "pkg/core/target.go", Kind: "function_definition", Name: "Target", Signature: "func Target()", StartLine: 1, EndLine: 5},
			},
		},
	}
	for i := 0; i < 31; i++ {
		path := fmt.Sprintf("pkg/callers/caller%d.go", i)
		callerName := fmt.Sprintf("Caller%d", i)
		files = append(files, model.FileSummary{
			Path:     path,
			Language: "go",
			Symbols: []model.Symbol{
				{File: path, Kind: "function_definition", Name: callerName, Signature: fmt.Sprintf("func %s()", callerName), StartLine: 1, EndLine: 10},
			},
			References: []model.Reference{
				{File: path, Kind: "reference.call", Name: "Target", StartLine: 5, EndLine: 5},
			},
		})
	}

	idx := &model.Index{Files: files}
	graph := buildXrefGraph(idx)

	// Control: callable Target is reported.
	control := Detect(Input{XrefGraph: graph})
	controlFound := false
	for _, s := range control.Smells {
		if s.ID == "shotgun_surgery" && s.Name == "Target" {
			controlFound = true
		}
	}
	if !controlFound {
		t.Fatal("control: shotgun_surgery not detected for callable Target with 31 callers")
	}

	// Flip Target to non-callable; the smell must disappear.
	for i := range graph.Definitions {
		if graph.Definitions[i].Name == "Target" {
			graph.Definitions[i].Callable = false
		}
	}
	report := Detect(Input{XrefGraph: graph})
	for _, s := range report.Smells {
		if s.ID == "shotgun_surgery" && s.Name == "Target" {
			t.Error("shotgun_surgery reported for non-callable Target")
		}
	}
}

// TestFeatureEnvyDeterministicOrder verifies that a function envying two
// packages produces smells in a deterministic (sorted) order on every run,
// instead of inheriting random map iteration order.
func TestFeatureEnvyDeterministicOrder(t *testing.T) {
	idx := &model.Index{
		Files: []model.FileSummary{
			{
				Path:     "a/a.go",
				Language: "go",
				Symbols: []model.Symbol{
					{File: "a/a.go", Kind: "function_definition", Name: "fnA", Signature: "func fnA()", StartLine: 1, EndLine: 30},
					{File: "a/a.go", Kind: "function_definition", Name: "fnC", Signature: "func fnC()", StartLine: 35, EndLine: 40},
				},
				References: []model.Reference{
					{File: "a/a.go", Kind: "reference.call", Name: "fnB", StartLine: 3, EndLine: 3},
					{File: "a/a.go", Kind: "reference.call", Name: "fnB", StartLine: 5, EndLine: 5},
					{File: "a/a.go", Kind: "reference.call", Name: "fnB", StartLine: 7, EndLine: 7},
					{File: "a/a.go", Kind: "reference.call", Name: "fnD", StartLine: 9, EndLine: 9},
					{File: "a/a.go", Kind: "reference.call", Name: "fnD", StartLine: 11, EndLine: 11},
					{File: "a/a.go", Kind: "reference.call", Name: "fnD", StartLine: 13, EndLine: 13},
					{File: "a/a.go", Kind: "reference.call", Name: "fnC", StartLine: 15, EndLine: 15},
				},
			},
			{
				Path:     "b/b.go",
				Language: "go",
				Symbols: []model.Symbol{
					{File: "b/b.go", Kind: "function_definition", Name: "fnB", Signature: "func fnB()", StartLine: 1, EndLine: 10},
				},
			},
			{
				Path:     "c/c.go",
				Language: "go",
				Symbols: []model.Symbol{
					{File: "c/c.go", Kind: "function_definition", Name: "fnD", Signature: "func fnD()", StartLine: 1, EndLine: 10},
				},
			},
		},
	}

	graph := buildXrefGraph(idx)

	enviedOrder := func() []string {
		report := Detect(Input{XrefGraph: graph})
		var order []string
		for _, s := range report.Smells {
			if s.ID == "feature_envy" && s.Name == "fnA" {
				if pkg, ok := s.Signals["envied_package"].(string); ok {
					order = append(order, pkg)
				}
			}
		}
		return order
	}

	first := enviedOrder()
	if len(first) != 2 {
		t.Fatalf("expected 2 feature_envy smells for fnA (packages b and c), got %v", first)
	}
	// Deterministic sorted order by envied package.
	if first[0] != "b" || first[1] != "c" {
		t.Errorf("expected envied packages in sorted order [b c], got %v", first)
	}
	for run := 0; run < 20; run++ {
		got := enviedOrder()
		if len(got) != len(first) {
			t.Fatalf("run %d: got %v, want %v", run, got, first)
		}
		for i := range first {
			if got[i] != first[i] {
				t.Fatalf("run %d: order %v differs from first run %v (nondeterministic)", run, got, first)
			}
		}
	}
}

// TestSortSmellsEqualKeyDeterministic verifies that smells sharing the same
// severity/file/start_line sort deterministically by secondary keys.
func TestSortSmellsEqualKeyDeterministic(t *testing.T) {
	smells := []Smell{
		{ID: "feature_envy", Severity: "warn", File: "a/a.go", Package: "a", Name: "fnA", StartLine: 1, EndLine: 20, Message: "fnA makes 3 calls to c but only 1 to own package a", Signals: map[string]any{"envied_package": "c"}},
		{ID: "feature_envy", Severity: "warn", File: "a/a.go", Package: "a", Name: "fnA", StartLine: 1, EndLine: 20, Message: "fnA makes 3 calls to b but only 1 to own package a", Signals: map[string]any{"envied_package": "b"}},
	}
	sortSmells(smells)
	if smells[0].Signals["envied_package"] != "b" || smells[1].Signals["envied_package"] != "c" {
		t.Errorf("expected b before c after sort, got %v then %v", smells[0].Signals["envied_package"], smells[1].Signals["envied_package"])
	}

	// Reversed input must produce the same output.
	reversed := []Smell{smells[1], smells[0]}
	sortSmells(reversed)
	if reversed[0].Signals["envied_package"] != "b" || reversed[1].Signals["envied_package"] != "c" {
		t.Errorf("expected b before c after sorting reversed input, got %v then %v", reversed[0].Signals["envied_package"], reversed[1].Signals["envied_package"])
	}
}
