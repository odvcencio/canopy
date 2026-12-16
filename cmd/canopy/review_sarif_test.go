package main

import (
	"bytes"
	"encoding/json"
	"testing"

	"m31labs.dev/canopy/pkg/boundaries"
	"m31labs.dev/canopy/pkg/sarif"
)

func TestResolveReviewFormat(t *testing.T) {
	if got, err := resolveReviewFormat("text", false, false); err != nil || got != "text" {
		t.Fatalf("got (%q, %v), want (text, nil)", got, err)
	}
	if got, err := resolveReviewFormat("text", true, false); err != nil || got != "json" {
		t.Fatalf("got (%q, %v), want (json, nil)", got, err)
	}
	if got, err := resolveReviewFormat("sarif", false, true); err != nil || got != "sarif" {
		t.Fatalf("got (%q, %v), want (sarif, nil)", got, err)
	}
	if _, err := resolveReviewFormat("xml", false, true); err == nil {
		t.Fatal("expected error for unknown review format")
	}
}

func TestBuildReviewSARIF(t *testing.T) {
	report := reviewReport{
		Base:         "main",
		ChangedFiles: 1,
		Files:        []string{"pkg/a/a.go"},
		ComplexityDelta: []reviewComplexityDelta{
			{File: "pkg/a/a.go", Name: "Heavy", Cyclomatic: 12, Cognitive: 15, Lines: 60},
		},
		BoundaryIssues: []boundaries.Violation{
			{From: "pkg/a", To: "pkg/b", Message: "forbidden edge pkg/a -> pkg/b"},
		},
		NewCapabilities: []reviewCapaMatch{
			{Name: "exec_cmd", Category: "execution", Confidence: "high", AttackID: "T1059"},
		},
	}

	var buf bytes.Buffer
	if err := emitReviewOutput(report, "sarif", &buf); err != nil {
		t.Fatalf("emitReviewOutput sarif: %v", err)
	}

	var decoded sarif.Log
	if err := json.Unmarshal(buf.Bytes(), &decoded); err != nil {
		t.Fatalf("invalid SARIF JSON: %v", err)
	}
	if decoded.Version != "2.1.0" || len(decoded.Runs) != 1 {
		t.Fatalf("unexpected SARIF metadata: version=%q runs=%d", decoded.Version, len(decoded.Runs))
	}
	if len(decoded.Runs[0].Tool.Driver.Rules) != 3 {
		t.Fatalf("expected 3 rules, got %d", len(decoded.Runs[0].Tool.Driver.Rules))
	}
	if len(decoded.Runs[0].Results) != 3 {
		t.Fatalf("expected 3 SARIF results, got %d", len(decoded.Runs[0].Results))
	}
}
