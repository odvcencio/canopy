package outline

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	gts "github.com/odvcencio/gotreesitter"
	"github.com/odvcencio/gotreesitter/grammars"
	"m31labs.dev/canopy/pkg/lang/treesitter"
)

func putSource(t *testing.T, name, src string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(path, []byte(src), 0640); err != nil {
		t.Fatal(err)
	}
	return path
}
func TestReadFile_LanguagesAndCoverage(t *testing.T) {
	for _, tc := range []struct {
		name, src, want string
		owner           string
	}{
		{"sample.go", "package sample\ntype Service struct{}\nfunc (s *Service) Read() string { return \"ok\" }\nfunc Other() {}\n", "Read", "Service"},
		{"sample.py", "class Service:\n    def read(self):\n        def inner():\n            return 42\n        return inner()\n", "inner", ""},
		{"sample.ts", "class Service { read(): number { return 42; } }\nfunction other() { return 1; }\n", "other", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			report, err := ReadFile(context.Background(), putSource(t, tc.name, tc.src), Options{})
			if err != nil {
				t.Fatal(err)
			}
			if report.Coverage.TreeHasError || report.Coverage.DeclineReason != "" || report.Coverage.QueryTruncated || len(report.Coverage.DefinitionKinds) == 0 {
				t.Fatalf("coverage: %+v", report.Coverage)
			}
			found := false
			for index, sym := range report.Symbols {
				if sym.StartLine == 0 || sym.EndLine < sym.StartLine || sym.ParentIndex >= index {
					t.Fatalf("invalid location/parent: %+v", sym)
				}
				if sym.Name == tc.want {
					found = true
					if tc.owner != "" && sym.Owner != tc.owner {
						t.Fatalf("owner=%q want %q", sym.Owner, tc.owner)
					}
				}
			}
			if !found {
				t.Fatalf("missing %q: %+v", tc.want, report.Symbols)
			}
			t.Logf("language=%s symbols=%d wanted=%s found=true owner=%s parse_error=false kinds=%v", report.Language, report.TotalSymbols, tc.want, tc.owner, report.Coverage.DefinitionKinds)
		})
	}
	broken, err := ReadFile(context.Background(), putSource(t, "broken.go", "package bad\nfunc Broken( {\n"), Options{})
	if err != nil {
		t.Fatal(err)
	}
	if !broken.Coverage.TreeHasError {
		t.Fatalf("malformed source not reported: %+v", broken.Coverage)
	}
	empty, err := ReadFile(context.Background(), putSource(t, "empty.go", "package empty\n"), Options{})
	if err != nil || empty.TotalSymbols != 0 || empty.Coverage.DeclineReason != "" {
		t.Fatalf("empty outline: %+v %v", empty, err)
	}
	jsonFile, err := ReadFile(context.Background(), putSource(t, "data.json", "{\"a\": 1}\n"), Options{})
	if err != nil {
		t.Fatal(err)
	}
	if jsonFile.Coverage.DeclineReason != "query_empty" || !jsonFile.Coverage.ParseSkipped {
		t.Fatalf("unsupported tags silently complete: %+v", jsonFile)
	}
}
func TestReadFile_PagesAndSourceIdentity(t *testing.T) {
	src := "package page\n"
	for i := 0; i < 120; i++ {
		src += fmt.Sprintf("func Function%03d() {}\n", i)
	}
	path := putSource(t, "pages.go", src)
	cursor := ""
	seen := map[string]bool{}
	pages := 0
	firstCursor := ""
	for {
		report, err := ReadFile(context.Background(), path, Options{Limit: 7, Cursor: cursor})
		if err != nil {
			t.Fatal(err)
		}
		pages++
		raw, _ := json.Marshal(report)
		if len(raw) > DefaultOutputBytes || len(report.Symbols) > 7 || report.Coverage.QueryTruncated {
			t.Fatalf("unbounded/incomplete page: bytes=%d %+v", len(raw), report.Coverage)
		}
		for _, sym := range report.Symbols {
			if seen[sym.Name] {
				t.Fatalf("duplicate %s", sym.Name)
			}
			seen[sym.Name] = true
		}
		cursor = report.NextCursor
		if firstCursor == "" {
			firstCursor = cursor
		}
		if cursor == "" {
			break
		}
		if pages > 30 {
			t.Fatal("cursor did not advance")
		}
	}
	if len(seen) != 120 {
		t.Fatalf("returned %d want 120", len(seen))
	}
	if err := os.WriteFile(path, []byte(src+"func Added() {}\n"), 0640); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadFile(context.Background(), path, Options{Cursor: firstCursor}); err == nil || !strings.Contains(err.Error(), "restart") {
		t.Fatalf("stale cursor accepted: %v", err)
	}
	other := putSource(t, "other.go", src)
	if _, err := ReadFile(context.Background(), other, Options{Cursor: firstCursor}); err == nil {
		t.Fatal("cross-file cursor accepted")
	}
	t.Logf("symbols=120 returned_unique=%d pages=%d stale_cursor_rejected=true cross_file_cursor_rejected=true", len(seen), pages)
}
func TestReadFile_BudgetsAndSmallOutline(t *testing.T) {
	src := "package compact\nfunc Read() string {\n" + strings.Repeat("// irrelevant implementation detail\n", 10000) + "return \"answer\"\n}\n"
	path := putSource(t, "large.go", src)
	report, err := ReadFile(context.Background(), path, Options{})
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(report)
	if len(raw) > DefaultOutputBytes || len(raw)*100 > len(src) || report.TotalSymbols != 1 || strings.Contains(string(raw), "implementation detail") {
		t.Fatalf("source leaked instead of outline: source=%d outline=%d", len(src), len(raw))
	}
	t.Logf("source_bytes=%d outline_json_bytes=%d symbols=%d implementation_bodies_omitted=true", len(src), len(raw), report.TotalSymbols)
	long := putSource(t, "names.go", "package long\nfunc "+strings.Repeat("界", 1000)+"() {}\n")
	report, err = ReadFile(context.Background(), long, Options{})
	if err != nil || len(report.Symbols) != 1 || !report.Symbols[0].NameTruncated || len(report.Symbols[0].Name) > maxNameBytes {
		t.Fatalf("long name: %+v %v", report, err)
	}
	if _, err := ReadFile(context.Background(), putSource(t, "oversized.go", strings.Repeat("x", DefaultFileBytes+1)), Options{}); err == nil {
		t.Fatal("oversized file accepted")
	}
	if _, err := ReadFile(context.Background(), t.TempDir(), Options{}); err == nil {
		t.Fatal("directory accepted")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := ReadFile(ctx, "nonexistent", Options{}); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancellation lost: %v", err)
	}
}

func TestReadFile_LargeFileDoesNotTruncateAndGoEOFFinalDecl(t *testing.T) {
	// Under gotreesitter v0.59.0, the work budget applies to the entire cursor
	// run. A large multi-hundred-symbol Go file must not truncate prematurely.
	var sb strings.Builder
	sb.WriteString("package large\n\n")
	const pairs = 250
	for i := 0; i < pairs; i++ {
		fmt.Fprintf(&sb, "type S%03d struct {\n\tFieldA int\n\tFieldB string\n}\n\n", i)
		fmt.Fprintf(&sb, "func (s *S%03d) Compute%03d(x int) int {\n\tif x > 0 {\n\t\treturn s.FieldA + x\n\t}\n\treturn 0\n}\n\n", i, i)
	}
	path := putSource(t, "large_real.go", sb.String())
	report, err := ReadFile(context.Background(), path, Options{Limit: MaxLimit})
	if err != nil {
		t.Fatalf("ReadFile(large_real.go): %v", err)
	}
	if report.Coverage.QueryTruncated {
		t.Fatalf("large_real.go (%d bytes) unexpectedly truncated: %+v", report.SourceBytes, report.Coverage)
	}
	if want := pairs * 2; report.TotalSymbols != want {
		t.Fatalf("TotalSymbols = %d, want %d", report.TotalSymbols, want)
	}

	// Go file without a trailing newline exercises ParseContext's EOF
	// final-declaration recovery.
	noNewline := putSource(t, "no_newline.go", "package eof\n\nfunc FinalDecl() int { return 7 }")
	eofReport, err := ReadFile(context.Background(), noNewline, Options{})
	if err != nil {
		t.Fatalf("ReadFile(no_newline.go): %v", err)
	}
	if eofReport.Coverage.TreeHasError {
		t.Fatalf("expected clean tree for Go EOF final declaration without newline: %+v", eofReport.Coverage)
	}
	if eofReport.TotalSymbols != 1 || eofReport.Symbols[0].Name != "FinalDecl" {
		t.Fatalf("unexpected symbols for no_newline.go: %+v", eofReport.Symbols)
	}
}

func TestReadFile_CachedOutlinerConcurrent(t *testing.T) {
	path := putSource(t, "concurrent.go", "package c\ntype T struct{}\nfunc (t *T) Run() {}\nfunc Helper() {}\n")
	var wg sync.WaitGroup
	errs := make(chan error, 16)
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			rep, err := ReadFile(context.Background(), path, Options{})
			if err != nil {
				errs <- err
				return
			}
			if rep.TotalSymbols != 3 || rep.Coverage.QueryTruncated {
				errs <- fmt.Errorf("unexpected report: %+v", rep)
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
}

func BenchmarkReadFile_CachedOutliner(b *testing.B) {
	src := "package bench\ntype Service struct{}\nfunc (s *Service) Handle() {}\nfunc Helper() {}\n"
	path := filepath.Join(b.TempDir(), "bench.go")
	if err := os.WriteFile(path, []byte(src), 0o640); err != nil {
		b.Fatal(err)
	}
	// Warm the cache once.
	if _, err := ReadFile(context.Background(), path, Options{}); err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		rep, err := ReadFile(context.Background(), path, Options{})
		if err != nil || rep.TotalSymbols != 3 {
			b.Fatalf("ReadFile: rep=%+v err=%v", rep, err)
		}
	}
}

func BenchmarkNewOutliner_UncachedPerCall(b *testing.B) {
	entry := grammars.DetectLanguage("bench.go")
	lang := entry.Language()
	query := treesitter.ResolveTagsQuery(*entry)
	rules := grammars.OutlineOwnerRules(*entry)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		o, err := gts.NewOutliner(lang, query, gts.WithOutlineOwnerRules(rules), gts.WithOutlineMatchLimit(defaultMatchLimit), gts.WithOutlineMatchWorkBudget(defaultMatchWorkBudget))
		if err != nil || o.QueryEmpty() {
			b.Fatalf("NewOutliner: err=%v", err)
		}
	}
}
