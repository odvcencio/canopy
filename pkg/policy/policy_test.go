package policy

import (
	"testing"

	"m31labs.dev/canopy/pkg/boundaries"
	"m31labs.dev/canopy/pkg/capa"
	"m31labs.dev/canopy/pkg/model"
	"m31labs.dev/canopy/pkg/risk"
)

func TestEvaluateGates(t *testing.T) {
	idx := &model.Index{Files: []model.FileSummary{{Path: "pkg/a.go", Imports: []string{"blocked"}, References: []model.Reference{{Kind: "reference.call", Name: "Danger", StartLine: 2}}, Symbols: []model.Symbol{{Name: "Run", StartLine: 1, EndLine: 3}}}}}
	ctx := NewContext(".", idx)
	ctx.Boundaries = &boundaries.Config{Rules: []boundaries.Rule{{Module: "pkg/*", Type: "deny", Targets: []string{"blocked"}}}}
	ctx.CapabilityRules = []capa.Rule{{Name: "danger", Category: "execution", AnyAPIs: []string{"Danger"}}}
	ctx.RiskReport = &risk.Report{Functions: []risk.FunctionRisk{{File: "pkg/a.go", Name: "Run", Risk: .9}}}

	max := 0
	failed, err := Evaluate(ctx, Gate{MaxBoundaryViolations: &max, DenyCategories: []string{"EXECUTION"}, MaxHighRiskFunctions: &max})
	if err != nil {
		t.Fatal(err)
	}
	if failed.Passed || len(failed.Findings) != 3 {
		t.Fatalf("expected three failing findings, got %#v", failed)
	}
	if failed.ToSARIF().Runs[0].Results == nil || len(failed.ToSARIF().Runs[0].Results) != 3 {
		t.Fatal("SARIF results missing")
	}

	passed, err := Evaluate(ctx, Gate{})
	if err != nil {
		t.Fatal(err)
	}
	if !passed.Passed || len(passed.Findings) != 0 {
		t.Fatalf("expected pass, got %#v", passed)
	}
}

func TestEvaluateFailOnCycles(t *testing.T) {
	cycleIndex := &model.Index{Root: ".", Files: []model.FileSummary{
		{Path: "a/a.go", Imports: []string{"m31labs.dev/canopy/b"}},
		{Path: "b/b.go", Imports: []string{"m31labs.dev/canopy/a"}},
	}}
	failed, err := Evaluate(NewContext(".", cycleIndex), Gate{FailOnCycles: true})
	if err != nil {
		t.Fatal(err)
	}
	if failed.Passed || len(failed.Findings) == 0 || failed.Findings[0].RuleID != "policy/cycle" {
		t.Fatalf("expected cycle finding, got %#v", failed)
	}

	acyclic := &model.Index{Root: ".", Files: []model.FileSummary{{Path: "a/a.go", Imports: []string{"fmt"}}}}
	passed, err := Evaluate(NewContext(".", acyclic), Gate{FailOnCycles: true})
	if err != nil {
		t.Fatal(err)
	}
	if !passed.Passed {
		t.Fatalf("expected acyclic index to pass, got %#v", passed)
	}
}

func TestEvaluateMinCoverage(t *testing.T) {
	threshold := 1.0
	index := &model.Index{Files: []model.FileSummary{
		{Path: "pkg/impl.go", Language: "go", Symbols: []model.Symbol{{Name: "Covered", Kind: "function_definition"}, {Name: "Uncovered", Kind: "function_definition"}}},
		{Path: "pkg/impl_test.go", Language: "go", Symbols: []model.Symbol{{Name: "TestCovered", Kind: "function_definition"}}, References: []model.Reference{{Kind: "reference.call", Name: "Covered"}}},
	}}
	failed, err := Evaluate(NewContext(".", index), Gate{MinCoverage: &threshold})
	if err != nil {
		t.Fatal(err)
	}
	if failed.Passed || len(failed.Findings) != 1 || failed.Findings[0].RuleID != "policy/coverage" {
		t.Fatalf("expected coverage finding, got %#v", failed)
	}

	index.Files[0].Symbols = index.Files[0].Symbols[:1]
	passed, err := Evaluate(NewContext(".", index), Gate{MinCoverage: &threshold})
	if err != nil {
		t.Fatal(err)
	}
	if !passed.Passed {
		t.Fatalf("expected fully tested index to pass, got %#v", passed)
	}
}

func TestEvaluateParseErrorGate(t *testing.T) {
	index := &model.Index{Errors: []model.ParseError{{Path: "bad.go", Error: "invalid syntax"}}}
	max := 1
	failed, err := Evaluate(NewContext(".", index), Gate{FailOnParseErrors: true})
	if err != nil {
		t.Fatal(err)
	}
	if failed.Passed || len(failed.Findings) != 1 || failed.Findings[0].RuleID != "parse-error" || failed.Findings[0].File != "bad.go" {
		t.Fatalf("expected parse error finding, got %#v", failed)
	}
	if results := failed.ToSARIF().Runs[0].Results; len(results) != 1 {
		t.Fatalf("expected SARIF parse error result, got %#v", results)
	}
	passed, err := Evaluate(NewContext(".", &model.Index{}), Gate{FailOnParseErrors: true})
	if err != nil || !passed.Passed {
		t.Fatalf("expected clean index to pass, report %#v, err %v", passed, err)
	}
	passed, err = Evaluate(NewContext(".", index), Gate{MaxUntrustedFiles: &max})
	if err != nil || !passed.Passed {
		t.Fatalf("expected untrusted count at limit to pass, report %#v, err %v", passed, err)
	}
}

func TestEvaluateMaxUntrustedFiles(t *testing.T) {
	index := &model.Index{Files: []model.FileSummary{{Path: "partial.go", ParseCoverage: &model.ParseCoverage{Status: model.ParseCoveragePartial}}}}
	zero := 0
	failed, err := Evaluate(NewContext(".", index), Gate{MaxUntrustedFiles: &zero})
	if err != nil {
		t.Fatal(err)
	}
	if failed.Passed || len(failed.Findings) != 1 || failed.Findings[0].RuleID != "untrusted-parse-coverage" {
		t.Fatalf("expected untrusted coverage finding, got %#v", failed)
	}
	if results := failed.ToSARIF().Runs[0].Results; len(results) != 1 {
		t.Fatalf("expected SARIF untrusted result, got %#v", results)
	}
	clean, err := Evaluate(NewContext(".", &model.Index{Files: []model.FileSummary{{Path: "clean.go", ParseCoverage: &model.ParseCoverage{Status: model.ParseCoverageClean}}}}), Gate{MaxUntrustedFiles: &zero})
	if err != nil || !clean.Passed {
		t.Fatalf("expected clean index to pass, report %#v, err %v", clean, err)
	}
}

func TestGraphLazyShared(t *testing.T) {
	ctx := NewContext(".", &model.Index{})
	first, err := ctx.Graph()
	if err != nil {
		t.Fatal(err)
	}
	second, err := ctx.Graph()
	if err != nil {
		t.Fatal(err)
	}
	if len(first.Definitions) != len(second.Definitions) || len(first.Edges) != len(second.Edges) {
		t.Fatal("graph differs")
	}
}
