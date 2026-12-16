package lint

import (
	"os"
	"path/filepath"
	"testing"

	"m31labs.dev/canopy/pkg/model"
)

func TestEvaluate(t *testing.T) {
	idx := &model.Index{Files: []model.FileSummary{{Path: "a.go", Symbols: []model.Symbol{{Kind: "function_definition", Name: "long", File: "a.go", StartLine: 1, EndLine: 3}}}}}
	rule, err := ParseRule("no func longer than 2 lines")
	if err != nil {
		t.Fatal(err)
	}
	if got := Evaluate(idx, []Rule{rule}); len(got) != 1 || got[0].Name != "long" {
		t.Fatalf("Evaluate() = %#v", got)
	}
}

func TestEvaluatePatternsWithOptions(t *testing.T) {
	got, err := EvaluatePatternsWithOptions(nil, []QueryPattern{{ID: "test"}}, PatternOptions{})
	if err != nil || len(got) != 0 {
		t.Fatalf("EvaluatePatternsWithOptions(nil) = %#v, %v", got, err)
	}
}

func TestConfigParsingAndLoading(t *testing.T) {
	content := "cyclomatic > 35 -> warn \"complex\"\n"
	cfg, err := ParseConfig(content)
	if err != nil || len(cfg.Overrides) != 1 {
		t.Fatalf("ParseConfig() = %#v, %v", cfg, err)
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, ".canopylint"), []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
	loaded, err := LoadConfig(dir)
	if err != nil || len(loaded.Overrides) != 1 {
		t.Fatalf("LoadConfig() = %#v, %v", loaded, err)
	}
}
