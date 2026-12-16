package similarity

import (
	"fmt"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"m31labs.dev/canopy/pkg/model"
	"m31labs.dev/turboquant"
)

func TestStructuralVector(t *testing.T) {
	terms := []string{"read", "configuration", "file"}
	vec := StructuralVector(terms)
	if len(vec) != 384 || !reflect.DeepEqual(vec, StructuralVector(terms)) {
		t.Fatal("expected a deterministic 384-dimensional vector")
	}
	var squaredNorm float64
	for _, value := range vec {
		squaredNorm += float64(value) * float64(value)
	}
	if math.Abs(squaredNorm-1) > 1e-6 {
		t.Fatalf("squared L2 norm = %f, want 1", squaredNorm)
	}
	if reflect.DeepEqual(vec, StructuralVector([]string{"file", "configuration", "read"})) {
		t.Fatal("vector does not encode token ordering")
	}
	a := functionVector(FunctionPrint{normalizedBody: "return value", signature: "func Local() int"})
	b := functionVector(FunctionPrint{normalizedBody: "return value", signature: "func Remote() string"})
	if reflect.DeepEqual(a, b) {
		t.Fatal("function signature had no effect on the vector")
	}
}

func TestCompareWithMode(t *testing.T) {
	root := t.TempDir()
	const sum = `func Sum(values []int) int { total := 0; for _, value := range values { total += value }; return total }`
	const similar = `func SumWithOffset(values []int) int { total := 2; for _, value := range values { total += value }; return total }`
	const unrelated = `func Open() { panic("unavailable") }`
	index := func(path, source string, symbols ...model.Symbol) *model.Index {
		t.Helper()
		if err := os.WriteFile(filepath.Join(root, path), []byte(source), 0o600); err != nil {
			t.Fatal(err)
		}
		return &model.Index{Files: []model.FileSummary{{Path: path, Symbols: symbols}}}
	}
	function := func(name string, line int) model.Symbol {
		return model.Symbol{Name: name, Kind: "function_definition", Signature: "func " + name + "()", StartLine: line, EndLine: line}
	}
	a := index("a.go", sum, function("Sum", 1))
	b := index("b.go", sum+"\n"+similar+"\n"+unrelated,
		function("Sum", 1), function("SumWithOffset", 2), function("Open", 3), function("Stale", 8))

	legacy, err := Compare(a, b, root, root, 0.5, 0, 0)
	if err != nil || len(legacy) != 2 || legacy[0].Method != ModeExact || legacy[1].Method != ModeNgram {
		t.Fatalf("Compare returned %+v, %v", legacy, err)
	}
	exact, err := CompareWithMode(a, b, root, root, 0.5, 0, 0, ModeExact)
	if err != nil || len(exact) != 1 || exact[0].B.Name != "Sum" || exact[0].Score != 1 {
		t.Fatalf("exact mode returned %+v, %v", exact, err)
	}
	for _, mode := range []string{ModeTurboQuant, ModeHybrid} {
		t.Run(mode, func(t *testing.T) {
			pairs, err := CompareWithMode(a, b, root, root, 0.5, 0, 0, mode)
			if err != nil || len(pairs) != 2 || pairs[0].B.Name != "Sum" || pairs[1].B.Name != "SumWithOffset" {
				t.Fatalf("returned %+v, %v", pairs, err)
			}
			if pairs[1].Method != mode || pairs[1].Score < 0.5 || pairs[1].Score >= 1 {
				t.Fatalf("unexpected verified neighbor %+v", pairs[1])
			}
			if mode == ModeHybrid && pairs[0].Method != ModeExact {
				t.Fatalf("hybrid exact match method = %q", pairs[0].Method)
			}
			top, err := CompareWithMode(a, b, root, root, 0.5, 1, 0, mode)
			if err != nil || !reflect.DeepEqual(top, pairs[:1]) {
				t.Fatalf("top-1 returned %+v, %v", top, err)
			}
			self, err := CompareWithMode(a, a, root, root, 0, 0, 0, mode)
			if err != nil || len(self) != 0 {
				t.Fatalf("self comparison returned %+v, %v", self, err)
			}
		})
	}
	if _, err := CompareWithMode(a, b, root, root, 0, 0, 0, "unknown"); err == nil {
		t.Fatal("unknown similarity mode accepted")
	}
}

func TestTurboQuantShortlist(t *testing.T) {
	left := FunctionPrint{File: "same.go", Name: "ReadConfig", normalizedBody: "func ReadConfig() { loadConfig(path) }"}
	right := []FunctionPrint{left}
	for i := 0; i < 2*defaultNeighbors; i++ {
		right = append(right, FunctionPrint{File: "other.go", Name: fmt.Sprintf("worker%d", i),
			normalizedBody: fmt.Sprintf("func worker%d() { processQueue(task%d) }", i, i)})
	}
	neighbor := left
	neighbor.File = "clone.go"
	right = append(right, neighbor)
	pairs := turboQuantPairs([]FunctionPrint{left}, right, 0, 0, ModeTurboQuant)
	if len(pairs) != defaultNeighbors || pairs[0].B.File != neighbor.File || pairs[0].Score < 0.999 {
		t.Fatalf("shortlist has %d candidates, want %d headed by %s", len(pairs), defaultNeighbors, neighbor.File)
	}
	for _, pair := range pairs {
		if pair.B.File == left.File {
			t.Fatal("self match consumed a shortlist slot")
		}
	}
}

func BenchmarkFastScanNeighbors(b *testing.B) {
	for _, size := range []int{1000, 10000} {
		b.Run(fmt.Sprintf("%d", size), func(b *testing.B) {
			query := functionVector(FunctionPrint{normalizedBody: "func ReadConfig() { return loadConfig(path) }"})
			prints := make([]FunctionPrint, size)
			vectors := make([]turboquant.IPQuantized, size)
			for i := range vectors {
				prints[i] = FunctionPrint{File: "right.go", Name: fmt.Sprintf("fn%d", i),
					normalizedBody: fmt.Sprintf("func fn%d() { return processQueue(task%d) }", i, i)}
				vectors[i] = structuralQuantizer.Quantize(functionVector(prints[i]))
			}
			corpus := structuralQuantizer.NewFastScanCorpus(vectors)
			prepared := structuralQuantizer.AllocFastScanQuery()
			left := FunctionPrint{File: "left.go", Name: "ReadConfig"}
			for b.Loop() {
				structuralQuantizer.PrepareFastScanQueryTo(&prepared, query)
				corpus.TopKFiltered(prepared, defaultNeighbors, func(i int) bool { return comparable(left, prints[i]) })
			}
		})
	}
}
