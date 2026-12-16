package capa

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"m31labs.dev/canopy/pkg/model"
)

func TestRuleFiltersAndPrefix(t *testing.T) {
	idx := &model.Index{Files: []model.FileSummary{
		{Path: `src/a.go`, References: []model.Reference{{Kind: "reference.call", Name: "exec.Command", StartLine: 1}, {Kind: "reference.call", Name: "exec.LookPath", StartLine: 2}}},
		{Path: `vendor/b.go`, References: []model.Reference{{Kind: "reference.call", Name: "exec.Command", StartLine: 1}}},
		{Path: `src/c.go`, References: []model.Reference{{Kind: "reference.call", Name: "exec.Command", StartLine: 1}, {Kind: "reference.call", Name: "os.Exit", StartLine: 2}}},
	}}
	rule := Rule{AnyAPIs: []string{"exec."}, PrefixMatch: true, FileGlobs: []string{"src/*.go"}, ExcludeFiles: []string{"src/c.go"}, ExcludeAPIs: []string{"exec.LookPath"}}
	matches := Detect(idx, []Rule{rule})
	if len(matches) != 1 || !reflect.DeepEqual(matches[0].MatchedAPIs, []string{"exec.Command"}) || !reflect.DeepEqual(matches[0].Files, []string{"src/a.go"}) {
		t.Fatalf("unexpected filtered prefix match: %#v", matches)
	}
	// Exclusions suppress only excluded APIs, and an unmatched file glob suppresses all.
	rule.FileGlobs = []string{"none/*.go"}
	if got := Detect(idx, []Rule{rule}); len(got) != 0 {
		t.Fatalf("unexpected match outside glob: %#v", got)
	}
	rule.FileGlobs = nil
	rule.ExcludeFiles = nil
	rule.ExcludeAPIs = []string{"exec."}
	if got := Detect(idx, []Rule{rule}); len(got) != 0 {
		t.Fatalf("excluded API matched: %#v", got)
	}
}

func TestParseAndLoadRules(t *testing.T) {
	for _, input := range []string{`[{"name":"x","any_apis":["a"]}]`, `{"rules":[{"name":"x","any_apis":["a"]}]}`} {
		rules, err := ParseRules([]byte(input))
		if err != nil || len(rules) != 1 || rules[0].Name != "x" {
			t.Fatalf("ParseRules(%s) = %#v, %v", input, rules, err)
		}
	}
	if _, err := ParseRules([]byte(`{"wrong":[]}`)); err == nil {
		t.Fatal("expected invalid wrapper error")
	}
	path := filepath.Join(t.TempDir(), "rules.json")
	if err := os.WriteFile(path, []byte(`{"rules":[{"name":"loaded"}]}`), 0600); err != nil {
		t.Fatal(err)
	}
	rules, err := LoadRules(path)
	if err != nil || len(rules) != 1 || rules[0].Name != "loaded" {
		t.Fatalf("LoadRules = %#v, %v", rules, err)
	}
	if _, err := LoadRules(filepath.Join(t.TempDir(), "missing")); err == nil {
		t.Fatal("expected missing file error")
	}
}

func TestDetectEmpty(t *testing.T) {
	idx := &model.Index{}
	matches := Detect(idx, BuiltinRules())
	if len(matches) != 0 {
		t.Fatalf("expected 0 matches on empty index, got %d", len(matches))
	}
}

func TestDetectAnyAPIMatch(t *testing.T) {
	idx := &model.Index{
		Files: []model.FileSummary{
			{
				Path: "malware.c", Language: "c",
				Symbols: []model.Symbol{
					{Kind: "function_definition", Name: "inject", StartLine: 1, EndLine: 10},
				},
				References: []model.Reference{
					{Kind: "reference.call", Name: "VirtualAllocEx", StartLine: 3},
				},
			},
		},
	}
	rules := []Rule{
		{Name: "test", AttackID: "T1055", Category: "injection",
			AnyAPIs: []string{"VirtualAllocEx", "WriteProcessMemory"}, Confidence: "high"},
	}
	matches := Detect(idx, rules)
	if len(matches) != 1 {
		t.Fatalf("expected 1 match, got %d", len(matches))
	}
	if matches[0].MatchedAPIs[0] != "VirtualAllocEx" {
		t.Fatalf("expected VirtualAllocEx matched, got %v", matches[0].MatchedAPIs)
	}
}

func TestDetectAllAPIsRequirement(t *testing.T) {
	// Only 2 of 3 required APIs present — should NOT match
	idx := &model.Index{
		Files: []model.FileSummary{
			{
				Path: "malware.c", Language: "c",
				Symbols: []model.Symbol{
					{Kind: "function_definition", Name: "inject", StartLine: 1, EndLine: 10},
				},
				References: []model.Reference{
					{Kind: "reference.call", Name: "VirtualAllocEx", StartLine: 3},
					{Kind: "reference.call", Name: "WriteProcessMemory", StartLine: 5},
				},
			},
		},
	}
	rules := []Rule{
		{Name: "full_injection", AttackID: "T1055", Category: "process_injection",
			AllAPIs: []string{"VirtualAllocEx", "WriteProcessMemory", "CreateRemoteThread"}, Confidence: "high"},
	}
	matches := Detect(idx, rules)
	if len(matches) != 0 {
		t.Fatalf("expected 0 matches (missing CreateRemoteThread), got %d", len(matches))
	}

	// Now add the third API
	idx.Files[0].References = append(idx.Files[0].References,
		model.Reference{Kind: "reference.call", Name: "CreateRemoteThread", StartLine: 7})
	matches = Detect(idx, rules)
	if len(matches) != 1 {
		t.Fatalf("expected 1 match with all 3 APIs, got %d", len(matches))
	}
}

func TestBuiltinRulesValid(t *testing.T) {
	rules := BuiltinRules()
	if len(rules) == 0 {
		t.Fatal("expected at least one builtin rule")
	}
	for _, r := range rules {
		if r.Name == "" {
			t.Fatal("rule has empty name")
		}
		if r.Category == "" {
			t.Fatal("rule has empty category")
		}
		if r.AttackID == "" {
			t.Fatal("rule has empty attack ID")
		}
		if len(r.AnyAPIs) == 0 && len(r.AllAPIs) == 0 {
			t.Fatalf("rule %q has no APIs defined", r.Name)
		}
	}
}

func TestDetectNilIndex(t *testing.T) {
	matches := Detect(nil, BuiltinRules())
	if matches == nil {
		t.Fatal("expected non-nil empty report for nil index")
	}
	if len(matches) != 0 {
		t.Fatalf("expected 0 matches for nil index, got %d", len(matches))
	}
	if matches := Detect(nil, nil); matches == nil || len(matches) != 0 {
		t.Fatalf("expected non-nil empty report for nil index/rules, got %#v", matches)
	}
}

// Regression: a reference outside every symbol span must not be
// attributed to Symbols[0]; it stays unattributed (no function).
func TestDetectOutsideSymbolSpanNotMisattributed(t *testing.T) {
	idx := &model.Index{
		Files: []model.FileSummary{
			{
				Path: "malware.c", Language: "c",
				Symbols: []model.Symbol{
					{Kind: "function_definition", Name: "first", StartLine: 1, EndLine: 10},
					{Kind: "function_definition", Name: "second", StartLine: 20, EndLine: 30},
				},
				References: []model.Reference{
					{Kind: "reference.call", Name: "VirtualAllocEx", StartLine: 99},     // outside all spans
					{Kind: "reference.call", Name: "WriteProcessMemory", StartLine: 25}, // inside second
				},
			},
		},
	}
	rules := []Rule{
		{Name: "test", AttackID: "T1055", Category: "injection",
			AnyAPIs: []string{"VirtualAllocEx", "WriteProcessMemory"}, Confidence: "high"},
	}
	matches := Detect(idx, rules)
	if len(matches) != 1 {
		t.Fatalf("expected 1 match, got %d", len(matches))
	}
	if want := []string{"second"}; !reflect.DeepEqual(matches[0].Functions, want) {
		t.Fatalf("expected Functions %v (outside-span ref unattributed), got %v", want, matches[0].Functions)
	}
	if want := []string{"malware.c"}; !reflect.DeepEqual(matches[0].Files, want) {
		t.Fatalf("expected Files %v, got %v", want, matches[0].Files)
	}
}

func TestDetectOutsideSpanOnlyLeavesFunctionEmpty(t *testing.T) {
	idx := &model.Index{
		Files: []model.FileSummary{
			{
				Path: "malware.c", Language: "c",
				Symbols: []model.Symbol{
					{Kind: "function_definition", Name: "first", StartLine: 1, EndLine: 10},
				},
				References: []model.Reference{
					{Kind: "reference.call", Name: "VirtualAllocEx", StartLine: 99},
				},
			},
			{
				Path: "nosym.c", Language: "c",
				References: []model.Reference{
					{Kind: "reference.call", Name: "VirtualAllocEx", StartLine: 3},
				},
			},
		},
	}
	rules := []Rule{
		{Name: "test", AttackID: "T1055", Category: "injection",
			AnyAPIs: []string{"VirtualAllocEx"}, Confidence: "high"},
	}
	matches := Detect(idx, rules)
	if len(matches) != 1 {
		t.Fatalf("expected 1 match, got %d", len(matches))
	}
	if len(matches[0].Functions) != 0 {
		t.Fatalf("expected no attributed functions, got %v", matches[0].Functions)
	}
	if want := []string{"malware.c", "nosym.c"}; !reflect.DeepEqual(matches[0].Files, want) {
		t.Fatalf("expected Files %v, got %v", want, matches[0].Files)
	}
}

// Regression: Files and Functions built from maps must be sorted so
// output is reproducible across runs (Go map iteration is random).
func TestDetectSortedFilesAndFunctions(t *testing.T) {
	idx := &model.Index{
		Files: []model.FileSummary{
			{
				Path: "z.c", Language: "c",
				Symbols: []model.Symbol{
					{Kind: "function_definition", Name: "zfunc", StartLine: 1, EndLine: 10},
				},
				References: []model.Reference{
					{Kind: "reference.call", Name: "VirtualAllocEx", StartLine: 3},
				},
			},
			{
				Path: "a.c", Language: "c",
				Symbols: []model.Symbol{
					{Kind: "function_definition", Name: "zeta", StartLine: 1, EndLine: 10},
					{Kind: "function_definition", Name: "alpha", StartLine: 20, EndLine: 30},
				},
				References: []model.Reference{
					{Kind: "reference.call", Name: "WriteProcessMemory", StartLine: 5},
					{Kind: "reference.call", Name: "VirtualAllocEx", StartLine: 25},
				},
			},
			{
				Path: "m.c", Language: "c",
				Symbols: []model.Symbol{
					{Kind: "function_definition", Name: "mfunc", StartLine: 1, EndLine: 10},
				},
				References: []model.Reference{
					{Kind: "reference.call", Name: "VirtualAllocEx", StartLine: 2},
				},
			},
		},
	}
	rules := []Rule{
		{Name: "test", AttackID: "T1055", Category: "injection",
			AnyAPIs: []string{"VirtualAllocEx", "WriteProcessMemory"}, Confidence: "high"},
	}
	wantFiles := []string{"a.c", "m.c", "z.c"}
	wantFuncs := []string{"alpha", "mfunc", "zeta", "zfunc"}
	for i := 0; i < 25; i++ {
		matches := Detect(idx, rules)
		if len(matches) != 1 {
			t.Fatalf("run %d: expected 1 match, got %d", i, len(matches))
		}
		if !reflect.DeepEqual(matches[0].Files, wantFiles) {
			t.Fatalf("run %d: expected Files %v, got %v", i, wantFiles, matches[0].Files)
		}
		if !reflect.DeepEqual(matches[0].Functions, wantFuncs) {
			t.Fatalf("run %d: expected Functions %v, got %v", i, wantFuncs, matches[0].Functions)
		}
	}
}
