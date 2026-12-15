package similarity

import (
	"math"
	"os"
	"path/filepath"
	"testing"

	"m31labs.dev/canopy/pkg/model"
)

// TestCompareWithModeRejectsInvalidThreshold verifies that NaN, negative and
// >1 thresholds are rejected in every mode, while boundary values pass.
func TestCompareWithModeRejectsInvalidThreshold(t *testing.T) {
	empty := &model.Index{}
	invalid := []float64{math.NaN(), -0.1, -1, 1.1, 2, math.Inf(1), math.Inf(-1)}
	for _, threshold := range invalid {
		for _, mode := range []string{ModeExact, ModeNgram, ModeTurboQuant, ModeHybrid} {
			if _, err := CompareWithMode(empty, empty, "", "", threshold, 0, 0, mode); err == nil {
				t.Errorf("CompareWithMode(threshold=%v, mode=%s) accepted invalid threshold", threshold, mode)
			}
		}
		// Compare (which delegates to CompareWithMode) must reject too.
		if _, err := Compare(empty, empty, "", "", threshold, 0, 0); err == nil {
			t.Errorf("Compare(threshold=%v) accepted invalid threshold", threshold)
		}
	}

	for _, threshold := range []float64{0, 0.5, 1} {
		if _, err := CompareWithMode(empty, empty, "", "", threshold, 0, 0, ModeNgram); err != nil {
			t.Errorf("CompareWithMode(threshold=%v) rejected valid threshold: %v", threshold, err)
		}
	}
}

// TestComparableDistinctSpanSameName verifies the comparable() contract:
// only exact duplicate/identical-span entries in the same file are skipped;
// distinct-span same-name overloads in the same file are comparable.
func TestComparableDistinctSpanSameName(t *testing.T) {
	tests := []struct {
		name string
		a, b FunctionPrint
		want bool
	}{
		{
			name: "same file same name distinct span (overload)",
			a:    FunctionPrint{File: "x.go", Name: "Sum", StartLine: 1, EndLine: 3},
			b:    FunctionPrint{File: "x.go", Name: "Sum", StartLine: 10, EndLine: 12},
			want: true,
		},
		{
			name: "same file same name identical span (self/duplicate)",
			a:    FunctionPrint{File: "x.go", Name: "Sum", StartLine: 1, EndLine: 3},
			b:    FunctionPrint{File: "x.go", Name: "Sum", StartLine: 1, EndLine: 3},
			want: false,
		},
		{
			name: "same file different name identical span (duplicate symbol)",
			a:    FunctionPrint{File: "x.go", Name: "Sum", StartLine: 1, EndLine: 3},
			b:    FunctionPrint{File: "x.go", Name: "sum", StartLine: 1, EndLine: 3},
			want: false,
		},
		{
			name: "same file different name distinct span",
			a:    FunctionPrint{File: "x.go", Name: "Sum", StartLine: 1, EndLine: 3},
			b:    FunctionPrint{File: "x.go", Name: "Other", StartLine: 10, EndLine: 12},
			want: true,
		},
		{
			name: "same file same start different end",
			a:    FunctionPrint{File: "x.go", Name: "Sum", StartLine: 1, EndLine: 3},
			b:    FunctionPrint{File: "x.go", Name: "Sum", StartLine: 1, EndLine: 9},
			want: true,
		},
		{
			name: "different file same name same span",
			a:    FunctionPrint{File: "x.go", Name: "Sum", StartLine: 1, EndLine: 3},
			b:    FunctionPrint{File: "y.go", Name: "Sum", StartLine: 1, EndLine: 3},
			want: true,
		},
		{
			name: "different file different name distinct span",
			a:    FunctionPrint{File: "x.go", Name: "Sum", StartLine: 1, EndLine: 3},
			b:    FunctionPrint{File: "y.go", Name: "Other", StartLine: 10, EndLine: 12},
			want: true,
		},
	}
	for _, tt := range tests {
		if got := comparable(tt.a, tt.b); got != tt.want {
			t.Errorf("%s: comparable() = %v, want %v", tt.name, got, tt.want)
		}
	}
}

// TestCompareOverloadSameFileDistinctSpan verifies end-to-end that a
// same-name overload at a distinct span in the same file is compared, while
// the identical-span entry is skipped as a self-match.
func TestCompareOverloadSameFileDistinctSpan(t *testing.T) {
	root := t.TempDir()
	aDir := filepath.Join(root, "a")
	bDir := filepath.Join(root, "b")
	for _, dir := range []string{aDir, bDir} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}

	const body = `func Sum(values []int) int { total := 0; for _, value := range values { total += value }; return total }`
	// A: a single Sum on line 1 of same.go.
	if err := os.WriteFile(filepath.Join(aDir, "same.go"), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	// B: two Sum overloads in the same file with identical bodies, on
	// lines 1 and 4. The line-1 entry is the identical-span self-match and
	// must be skipped; the line-4 overload must be compared.
	bSource := body + "\n\n\n" + body + "\n"
	if err := os.WriteFile(filepath.Join(bDir, "same.go"), []byte(bSource), 0o600); err != nil {
		t.Fatal(err)
	}

	sym := func(line int) model.Symbol {
		return model.Symbol{Name: "Sum", Kind: "function_definition", Signature: "func Sum() int", StartLine: line, EndLine: line}
	}
	a := &model.Index{Files: []model.FileSummary{{Path: "same.go", Symbols: []model.Symbol{sym(1)}}}}
	b := &model.Index{Files: []model.FileSummary{{Path: "same.go", Symbols: []model.Symbol{sym(1), sym(4)}}}}

	for _, mode := range []string{ModeExact, ModeNgram, ModeTurboQuant, ModeHybrid} {
		pairs, err := CompareWithMode(a, b, aDir, bDir, 0.5, 0, 0, mode)
		if err != nil {
			t.Fatalf("mode %s: unexpected error: %v", mode, err)
		}
		if len(pairs) != 1 {
			t.Fatalf("mode %s: expected exactly 1 pair (the distinct-span overload), got %+v", mode, pairs)
		}
		if pairs[0].B.StartLine != 4 {
			t.Errorf("mode %s: expected pair with the line-4 overload, got B at line %d", mode, pairs[0].B.StartLine)
		}
	}
}

// TestTurboQuantHybridMultipleQueries guards the precomputed B-side n-grams
// refactor: hybrid scoring over several queries against a shared corpus
// must still produce the expected verified pairs.
func TestTurboQuantHybridMultipleQueries(t *testing.T) {
	left := FunctionPrint{File: "a.go", Name: "Sum", normalizedBody: "func Sum(values) { total = 0; for value in values { total += value }; return total }", BodyHash: hashBody("a-body")}
	left2 := FunctionPrint{File: "a2.go", Name: "Sum2", normalizedBody: "func Sum(values) { total = 0; for value in values { total += value }; return total }", BodyHash: hashBody("a2-body")}
	right := []FunctionPrint{
		{File: "b.go", Name: "SumClone", normalizedBody: "func Sum(values) { total = 0; for value in values { total += value }; return total }", BodyHash: hashBody("b-body")},
		{File: "c.go", Name: "Unrelated", normalizedBody: "func Open() { panic unavailable }", BodyHash: hashBody("c-body")},
	}

	pairs := turboQuantPairs([]FunctionPrint{left, left2}, right, 0.5, 0, ModeHybrid)
	if len(pairs) != 2 {
		t.Fatalf("expected 2 hybrid pairs (one per query), got %+v", pairs)
	}
	for _, pair := range pairs {
		if pair.B.Name != "SumClone" {
			t.Errorf("expected pair with SumClone, got %+v", pair.B)
		}
		if pair.Method != ModeHybrid {
			t.Errorf("expected hybrid method, got %q", pair.Method)
		}
		if pair.Score < 0.5 || pair.Score > 1 {
			t.Errorf("hybrid score out of range: %f", pair.Score)
		}
	}
}
