package complexity

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"m31labs.dev/canopy/pkg/model"
)

// TestNestedCallableExcludedFromEnclosingCounts verifies that branching,
// returns and logical operators inside a nested closure do not inflate the
// enclosing function's cyclomatic/cognitive/return counts.
func TestNestedCallableExcludedFromEnclosingCounts(t *testing.T) {
	dir := t.TempDir()
	src := `package main

func outer(x int) int {
	if x > 0 {
		x++
	}
	f := func(y int) int {
		if y > 0 {
			return 1
		}
		for i := 0; i < y; i++ {
			if i%2 == 0 && y > 10 {
				x += i
			}
		}
		return 2
	}
	_ = f(x)
	return x
}
`
	path := filepath.Join(dir, "outer.go")
	if err := os.WriteFile(path, []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}

	idx := &model.Index{
		Version:     "1",
		Root:        dir,
		GeneratedAt: time.Now(),
		Files: []model.FileSummary{
			{
				Path:     path,
				Language: "go",
				Symbols: []model.Symbol{
					{
						File:      path,
						Kind:      "function_definition",
						Name:      "outer",
						Signature: "func outer(x int) int",
						StartLine: 3,
						EndLine:   20,
					},
				},
			},
		},
	}

	report, err := Analyze(idx, dir, Options{})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(report.Functions) != 1 {
		t.Fatalf("expected 1 function, got %d", len(report.Functions))
	}

	fn := report.Functions[0]
	// Outer has a single if: cyclomatic = 1 (base) + 1 (if) = 2, cognitive = 1,
	// returns = 1 (its own return). If the closure interior were counted the
	// values would be cyclomatic >= 5, cognitive >= 5, returns = 3.
	if fn.Cyclomatic != 2 {
		t.Errorf("expected cyclomatic=2 (closure excluded), got %d", fn.Cyclomatic)
	}
	if fn.Cognitive != 1 {
		t.Errorf("expected cognitive=1 (closure excluded), got %d", fn.Cognitive)
	}
	if fn.Returns != 1 {
		t.Errorf("expected returns=1 (closure excluded), got %d", fn.Returns)
	}
	if fn.MaxNesting != 1 {
		t.Errorf("expected max_nesting=1 (closure excluded), got %d", fn.MaxNesting)
	}
}

// TestNestedPythonFunctionExcluded verifies the same exclusion for a nested
// Python function definition.
func TestNestedPythonFunctionExcluded(t *testing.T) {
	dir := t.TempDir()
	src := `def outer(items):
    total = 0
    def inner(values):
        for v in values:
            if v > 0:
                return v
        return 0
    for item in items:
        total += inner([item])
    return total
`
	path := filepath.Join(dir, "nested.py")
	if err := os.WriteFile(path, []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}

	idx := &model.Index{
		Version:     "1",
		Root:        dir,
		GeneratedAt: time.Now(),
		Files: []model.FileSummary{
			{
				Path:     path,
				Language: "python",
				Symbols: []model.Symbol{
					{
						File:      path,
						Kind:      "function_definition",
						Name:      "outer",
						Signature: "def outer(items)",
						StartLine: 1,
						EndLine:   10,
					},
				},
			},
		},
	}

	report, err := Analyze(idx, dir, Options{})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(report.Functions) != 1 {
		t.Fatalf("expected 1 function, got %d", len(report.Functions))
	}

	fn := report.Functions[0]
	// Outer has one for loop and one return. Counting inner (for + if + 2
	// returns) would give cyclomatic >= 4 and returns = 3.
	if fn.Cyclomatic != 2 {
		t.Errorf("expected cyclomatic=2 (nested def excluded), got %d", fn.Cyclomatic)
	}
	if fn.Returns != 1 {
		t.Errorf("expected returns=1 (nested def excluded), got %d", fn.Returns)
	}
}

// TestSummaryComputedBeforeFiltering verifies that summary statistics are
// computed over the full analyzed set before MinCyclomatic and Top are
// applied.
func TestSummaryComputedBeforeFiltering(t *testing.T) {
	dir := t.TempDir()
	src := `package main

func simple() int {
	return 1
}

func branching(x int) int {
	if x > 0 {
		for i := 0; i < x; i++ {
			if i%2 == 0 {
				x += i
			}
		}
	}
	return x
}

func medium(x int) int {
	if x > 0 {
		return 1
	}
	return 0
}
`
	path := filepath.Join(dir, "summary.go")
	if err := os.WriteFile(path, []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}

	idx := &model.Index{
		Version:     "1",
		Root:        dir,
		GeneratedAt: time.Now(),
		Files: []model.FileSummary{
			{
				Path:     path,
				Language: "go",
				Symbols: []model.Symbol{
					{File: path, Kind: "function_definition", Name: "simple", Signature: "func simple() int", StartLine: 3, EndLine: 5},
					{File: path, Kind: "function_definition", Name: "branching", Signature: "func branching(x int) int", StartLine: 7, EndLine: 16},
					{File: path, Kind: "function_definition", Name: "medium", Signature: "func medium(x int) int", StartLine: 18, EndLine: 23},
				},
			},
		},
	}

	full, err := Analyze(idx, dir, Options{})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if full.Summary.Count != 3 || len(full.Functions) != 3 {
		t.Fatalf("full report: count=%d len(functions)=%d, want 3/3", full.Summary.Count, len(full.Functions))
	}

	scenarios := []struct {
		name string
		opts Options
	}{
		{"MinCyclomatic", Options{MinCyclomatic: 3}},
		{"Top", Options{Top: 1}},
		{"MinCyclomaticAndTop", Options{MinCyclomatic: 2, Top: 1}},
	}
	for _, tc := range scenarios {
		t.Run(tc.name, func(t *testing.T) {
			report, err := Analyze(idx, dir, tc.opts)
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if len(report.Functions) >= 3 {
				t.Fatalf("expected filtering/truncation to reduce functions, got %d", len(report.Functions))
			}
			// The summary must still describe the full set of 3 functions.
			if report.Summary.Count != full.Summary.Count {
				t.Errorf("Summary.Count = %d, want %d (full set)", report.Summary.Count, full.Summary.Count)
			}
			if report.Summary.AvgCyclomatic != full.Summary.AvgCyclomatic {
				t.Errorf("AvgCyclomatic = %f, want %f (full set)", report.Summary.AvgCyclomatic, full.Summary.AvgCyclomatic)
			}
			if report.Summary.P90Cyclomatic != full.Summary.P90Cyclomatic {
				t.Errorf("P90Cyclomatic = %d, want %d (full set)", report.Summary.P90Cyclomatic, full.Summary.P90Cyclomatic)
			}
			if report.Summary.AvgCognitive != full.Summary.AvgCognitive {
				t.Errorf("AvgCognitive = %f, want %f (full set)", report.Summary.AvgCognitive, full.Summary.AvgCognitive)
			}
			if report.Summary.AvgMaintainability != full.Summary.AvgMaintainability {
				t.Errorf("AvgMaintainability = %f, want %f (full set)", report.Summary.AvgMaintainability, full.Summary.AvgMaintainability)
			}
			if report.Summary.MinMaintainability != full.Summary.MinMaintainability {
				t.Errorf("MinMaintainability = %f, want %f (full set)", report.Summary.MinMaintainability, full.Summary.MinMaintainability)
			}
			if report.Summary.AvgVolume != full.Summary.AvgVolume {
				t.Errorf("AvgVolume = %f, want %f (full set)", report.Summary.AvgVolume, full.Summary.AvgVolume)
			}
			if report.Summary.MaxCyclomatic != full.Summary.MaxCyclomatic {
				t.Errorf("MaxCyclomatic = %d, want %d (full set)", report.Summary.MaxCyclomatic, full.Summary.MaxCyclomatic)
			}
		})
	}
}
