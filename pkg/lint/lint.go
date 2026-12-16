// Package lint exposes Canopy's lint engine as a public SDK.
package lint

import (
	"m31labs.dev/canopy/internal/deps"
	ilint "m31labs.dev/canopy/internal/lint"
	"m31labs.dev/canopy/pkg/coupling"
	"m31labs.dev/canopy/pkg/model"
)

type Rule = ilint.Rule
type QueryPattern = ilint.QueryPattern
type PatternOptions = ilint.PatternOptions
type Violation = ilint.Violation
type ThresholdRule = ilint.ThresholdRule
type Config = ilint.Config
type ConfigOverride = ilint.ConfigOverride
type PackageRule = ilint.PackageRule
type ConfigIgnore = ilint.ConfigIgnore
type LicenseRule = ilint.LicenseRule

var DefaultRules = ilint.DefaultRules

func Evaluate(idx *model.Index, rules []Rule) []Violation { return ilint.Evaluate(idx, rules) }
func EvaluatePatterns(idx *model.Index, patterns []QueryPattern) ([]Violation, error) {
	return ilint.EvaluatePatterns(idx, patterns)
}
func EvaluatePatternsWithOptions(idx *model.Index, patterns []QueryPattern, opts PatternOptions) ([]Violation, error) {
	return ilint.EvaluatePatternsWithOptions(idx, patterns, opts)
}
func EvaluateThresholds(idx *model.Index, rules []ThresholdRule) ([]Violation, error) {
	return ilint.EvaluateThresholds(idx, rules)
}
func EvaluatePackageRules(idx *model.Index, rules []PackageRule, edges []deps.Edge, report *coupling.Report) ([]Violation, error) {
	return ilint.EvaluatePackageRules(idx, rules, edges, report)
}
func LoadQueryPattern(path string) (QueryPattern, error) { return ilint.LoadQueryPattern(path) }
func ParseRule(raw string) (Rule, error)                 { return ilint.ParseRule(raw) }
func ParseThresholdOverride(override string, rules []ThresholdRule) error {
	return ilint.ParseThresholdOverride(override, rules)
}
func LoadConfig(dir string) (*Config, error)      { return ilint.LoadConfig(dir) }
func ParseConfig(content string) (*Config, error) { return ilint.ParseConfig(content) }
func SecretsPatterns() []QueryPattern             { return ilint.SecretsPatterns() }
