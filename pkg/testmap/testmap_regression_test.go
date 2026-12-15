package testmap

import (
	"testing"

	"m31labs.dev/canopy/pkg/model"
)

func TestIsTestFileBoundaryAware(t *testing.T) {
	tests := []struct {
		path     string
		language string
		want     bool
	}{
		// Substring lookalikes: contain "test" but not as a token.
		{"latest.go", "go", false},
		{"latest.go", "", false},
		{"latestNews.go", "", false},
		{"contest.py", "python", false},
		{"contest.py", "", false},
		{"protest.ts", "typescript", false},
		{"protest.ts", "", false},
		{"protest.java", "java", false},
		{"Protest.java", "java", false},
		{"Latest.java", "java", false},
		{"testament.go", "", false},
		{"mytest.go", "", false},
		{"testing.go", "", false},
		{"src/contest.ts", "", false},
		{"contest_test.go", "go", true}, // genuinely a _test.go file

		// Token-delimited names remain test files.
		{"handler-test.go", "", true},
		{"handler_test.py", "", true},
		{"test_handler.py", "python", true},
		{"test_handler.py", "", true},
		{"handler.test.ts", "typescript", true},
		{"handler.spec.ts", "typescript", true},
		{"HandlerTest.java", "java", true},
		{"HandlerTests.java", "java", true},
		{"HandlerTest.kt", "kotlin", true},
		{"handler_test.java", "java", true},
		{"tests/contest.py", "python", true}, // tests/ directory still counts
	}
	for _, tc := range tests {
		t.Run(tc.path+"|"+tc.language, func(t *testing.T) {
			if got := IsTestFile(tc.path, tc.language); got != tc.want {
				t.Errorf("IsTestFile(%q, %q) = %v, want %v", tc.path, tc.language, got, tc.want)
			}
		})
	}
}

func TestMapKindFilterAppliesAfterPartition(t *testing.T) {
	// A method test calls the function impl; a function test calls the
	// method impl. Filtering by Kind must scope the reported impls only:
	// with Kind=function the method test must still mark the function
	// tested (and vice versa). Filtering before partitioning loses the
	// cross-kind test and reports the impl as untested.
	idx := &model.Index{
		Root: "/tmp/repo",
		Files: []model.FileSummary{
			{
				Path:     "impl.go",
				Language: "go",
				Symbols: []model.Symbol{
					{File: "impl.go", Kind: "function_definition", Name: "DoFunc", StartLine: 1, EndLine: 5},
					{File: "impl.go", Kind: "method_definition", Name: "DoMethod", Receiver: "s *Svc", StartLine: 7, EndLine: 12},
				},
			},
			{
				Path:     "impl_test.go",
				Language: "go",
				Symbols: []model.Symbol{
					{File: "impl_test.go", Kind: "method_definition", Name: "TestDoFunc", Receiver: "s *Svc", StartLine: 1, EndLine: 6},
					{File: "impl_test.go", Kind: "function_definition", Name: "TestDoMethod", StartLine: 8, EndLine: 13},
				},
				References: []model.Reference{
					{File: "impl_test.go", Kind: "reference.call", Name: "DoFunc", StartLine: 3, EndLine: 3, StartColumn: 2, EndColumn: 8},
					{File: "impl_test.go", Kind: "reference.call", Name: "DoMethod", StartLine: 10, EndLine: 10, StartColumn: 2, EndColumn: 10},
				},
			},
		},
	}

	report, err := Map(idx, Options{Kind: "function", MaxDepth: 3})
	if err != nil {
		t.Fatalf("Map(function): %v", err)
	}
	if len(report.Mappings) != 1 || report.Mappings[0].Symbol != "DoFunc" {
		t.Fatalf("Kind=function mappings = %+v, want only DoFunc", report.Mappings)
	}
	if report.Mappings[0].Coverage != "tested" {
		t.Errorf("DoFunc coverage = %q, want %q (method test must be partitioned before Kind filtering)", report.Mappings[0].Coverage, "tested")
	}
	if report.TestedCount != 1 || report.UntestedCount != 0 {
		t.Errorf("Kind=function counts tested=%d untested=%d, want 1/0", report.TestedCount, report.UntestedCount)
	}

	report, err = Map(idx, Options{Kind: "method", MaxDepth: 3})
	if err != nil {
		t.Fatalf("Map(method): %v", err)
	}
	if len(report.Mappings) != 1 || report.Mappings[0].Symbol != "DoMethod" {
		t.Fatalf("Kind=method mappings = %+v, want only DoMethod", report.Mappings)
	}
	if report.Mappings[0].Coverage != "tested" {
		t.Errorf("DoMethod coverage = %q, want %q (function test must be partitioned before Kind filtering)", report.Mappings[0].Coverage, "tested")
	}
	if report.TestedCount != 1 || report.UntestedCount != 0 {
		t.Errorf("Kind=method counts tested=%d untested=%d, want 1/0", report.TestedCount, report.UntestedCount)
	}
}
