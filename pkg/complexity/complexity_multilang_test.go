package complexity

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/odvcencio/gotreesitter"
	"github.com/odvcencio/gotreesitter/grammars"
	"m31labs.dev/canopy/pkg/index"
	"m31labs.dev/canopy/pkg/model"
)

func TestAnalyzeASTParameterCountingGo(t *testing.T) {
	dir := t.TempDir()
	src := `package sample

type Server struct{}

func (s *Server) Handle(
	ctx string,
	opts map[string]int,
	cb func(a, b int) (bool, error),
	tags ...string,
) (int, error) {
	if len(tags) > 0 && cb != nil {
		return 1, nil
	}
	return 0, nil
}

func Grouped(a, b, c int) (int, int, error) {
	return a, b + c, nil
}

func NoParams() (string, error) {
	return "", nil
}
`
	if err := os.WriteFile(filepath.Join(dir, "server.go"), []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}
	idx, err := index.NewBuilder().BuildPath(dir)
	if err != nil {
		t.Fatalf("BuildPath: %v", err)
	}
	report, err := Analyze(idx, dir, Options{})
	if err != nil {
		t.Fatalf("Analyze: %v", err)
	}

	byName := map[string]FunctionMetrics{}
	for _, fn := range report.Functions {
		byName[fn.Name] = fn
	}

	wantParams := map[string]int{
		"Handle":   4, // ignores receiver `(s *Server)`, inner callback commas, and `(int, error)` return tuple
		"Grouped":  3, // `a, b, c int` -> 3 params, ignores `(int, int, error)` return tuple
		"NoParams": 0, // ignores `(string, error)` return tuple
	}
	for name, want := range wantParams {
		fn, ok := byName[name]
		if !ok {
			t.Fatalf("missing function %q in report (got %v)", name, byName)
		}
		if fn.Parameters != want {
			t.Errorf("%s: Parameters = %d, want %d", name, fn.Parameters, want)
		}
	}
	if byName["Handle"].Cyclomatic < 3 {
		t.Errorf("Handle: expected Cyclomatic >= 3 (if + &&), got %d", byName["Handle"].Cyclomatic)
	}
	if byName["Handle"].Returns != 2 {
		t.Errorf("Handle: expected Returns = 2, got %d", byName["Handle"].Returns)
	}
}

func TestAnalyzeMultiLanguageWholeFileAST(t *testing.T) {
	dir := t.TempDir()
	files := map[string]string{
		"processor.py": `class Processor:
    def handle(self, items, mapping: dict[str, int], *, strict: bool = False):
        total = 0
        for item in items:
            if item > 0 and strict:
                total += item
        return total
`,
		"service.ts": `export class OrderService {
  process(items: number[], filter: (a: number, b: number) => boolean): number {
    let total = 0;
    for (const item of items) {
      if (item > 0 && filter(item, total)) {
        total += item;
      }
    }
    return total;
  }
}

export function merge<K, V>(a: Map<K, V>, b: Map<K, V>): number {
  if (a.size > 0 || b.size > 0) {
    return a.size + b.size;
  }
  return 0;
}
`,
		"Service.java": `import java.util.Map;

public class Service {
    public int compute(Map<String, Integer> scores, int limit) {
        int total = 0;
        for (int i = 0; i < limit; i++) {
            if (i > 0 && scores != null) {
                total += i;
            }
        }
        return total;
    }
}
`,
		"Calc.cs": `public class Calc {
    public int Evaluate(int a, int b, bool flag) {
        if (a > 0 && flag) {
            for (int i = 0; i < b; i++) {
                a += i;
            }
        }
        return a;
    }
}
`,
		"worker.rs": `pub struct Worker;

impl Worker {
    pub fn run(&self, limit: i32, flag: bool) -> i32 {
        let mut total = 0;
        for i in 0..limit {
            if i > 0 && flag {
                total += i;
            }
        }
        total
    }
}
`,
	}

	for name, content := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
			t.Fatalf("write %s: %v", name, err)
		}
	}

	idx, err := index.NewBuilder().BuildPath(dir)
	if err != nil {
		t.Fatalf("BuildPath: %v", err)
	}
	report, err := Analyze(idx, dir, Options{})
	if err != nil {
		t.Fatalf("Analyze: %v", err)
	}

	byKey := map[string]FunctionMetrics{}
	for _, fn := range report.Functions {
		byKey[fn.File+":"+fn.Name] = fn
	}

	checks := []struct {
		key        string
		wantParams int
		minCyc     int
		minNesting int
	}{
		{"processor.py:handle", 4, 3, 2}, // self, items, mapping, strict (ignoring `*` keyword_separator)
		{"service.ts:process", 2, 3, 2},
		{"service.ts:merge", 2, 3, 1},
		{"Service.java:compute", 2, 3, 2},
		{"Calc.cs:Evaluate", 3, 3, 2},
		{"worker.rs:run", 3, 3, 2}, // &self, limit, flag
	}
	for _, tc := range checks {
		fn, ok := byKey[tc.key]
		if !ok {
			t.Errorf("missing %q in complexity report (got keys: %v)", tc.key, keysOf(byKey))
			continue
		}
		if fn.Parameters != tc.wantParams {
			t.Errorf("%s: Parameters = %d, want %d", tc.key, fn.Parameters, tc.wantParams)
		}
		if fn.Cyclomatic < tc.minCyc {
			t.Errorf("%s: Cyclomatic = %d, want >= %d", tc.key, fn.Cyclomatic, tc.minCyc)
		}
		if fn.MaxNesting < tc.minNesting {
			t.Errorf("%s: MaxNesting = %d, want >= %d", tc.key, fn.MaxNesting, tc.minNesting)
		}
	}
}

func TestAnalyzeTimeoutEarlyStop(t *testing.T) {
	// Generate a large Go file so a 1-microsecond parse timeout triggers
	// gotreesitter v0.59.0's ParseStoppedEarly() path reliably.
	var sb strings.Builder
	sb.WriteString("package big\n\nfunc Big(x int) int {\n")
	for i := range 2500 {
		fmt.Fprintf(&sb, "\tif x == %d { x += %d }\n", i, i+1)
	}
	sb.WriteString("\treturn x\n}\n")
	src := []byte(sb.String())

	entry := grammars.DetectLanguage("big.go")
	if entry == nil {
		t.Fatal("go grammar unavailable")
	}
	lang := entry.Language()
	parser := gotreesitter.NewParser(lang)
	parser.SetTimeoutMicros(1)
	tree, err := parseWholeFile(parser, entry, lang, src)
	if err != nil {
		t.Fatalf("parseWholeFile returned unexpected error: %v", err)
	}
	if tree == nil {
		t.Fatal("expected non-nil stopped tree on timeout")
	}
	defer tree.Release()
	if !tree.ParseStoppedEarly() {
		t.Fatalf("expected ParseStoppedEarly()==true with 1us timeout on %d-byte Go file", len(src))
	}
	if root := tree.RootNode(); root != nil && root.Type(lang) != "ERROR" && !root.HasError() {
		t.Fatalf("expected stopped tree root to be ERROR/HasError, got type=%q hasError=%v", root.Type(lang), root.HasError())
	}

	// Now verify analyzeFileWithTimeout skips the timed-out file cleanly rather
	// than returning corrupted metrics.
	dir := t.TempDir()
	path := filepath.Join(dir, "big.go")
	if err := os.WriteFile(path, src, 0o644); err != nil {
		t.Fatal(err)
	}
	file := model.FileSummary{
		Path:     "big.go",
		Language: "go",
		Symbols: []model.Symbol{
			{
				File:      "big.go",
				Kind:      "function_definition",
				Name:      "Big",
				Signature: "func Big(x int) int",
				StartLine: 3,
				EndLine:   2505,
			},
		},
	}
	parserCache := map[*gotreesitter.Language]*gotreesitter.Parser{}
	got := analyzeFileWithTimeout(file, dir, Options{}, parserCache, 1*time.Microsecond)
	if len(got) != 0 {
		t.Fatalf("expected 0 metrics when parse stops early on timeout, got %+v", got)
	}
}

func keysOf(m map[string]FunctionMetrics) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}
