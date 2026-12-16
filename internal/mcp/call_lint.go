package mcp

import (
	"fmt"
	"path/filepath"
	"sort"
	"strings"

	"m31labs.dev/canopy/internal/lint"
)

func (s *Service) callLint(args map[string]any) (any, error) {
	target := s.stringArgOrDefault(args, "path", s.defaultRoot)
	cachePath := s.stringArgOrDefault(args, "cache", s.defaultCache)
	rawRules := stringSliceArg(args, "rule")
	rawPatterns := stringSliceArg(args, "pattern")
	if len(rawRules) == 0 && len(rawPatterns) == 0 {
		return nil, fmt.Errorf("at least one rule or pattern is required")
	}

	idx, err := s.loadOrBuild(cachePath, target)
	if err != nil {
		return nil, err
	}
	idx = applyGeneratedFilter(idx, boolArg(args, "include_generated", false), stringArg(args, "generator"))

	rules := make([]lint.Rule, 0, len(rawRules))
	for _, rawRule := range rawRules {
		rule, parseErr := lint.ParseRule(rawRule)
		if parseErr != nil {
			return nil, fmt.Errorf("parse rule %q: %w", rawRule, parseErr)
		}
		rules = append(rules, rule)
	}

	patterns := make([]lint.QueryPattern, 0, len(rawPatterns))
	for _, rawPattern := range rawPatterns {
		pattern, loadErr := s.loadLintPattern(rawPattern)
		if loadErr != nil {
			return nil, fmt.Errorf("load pattern %q: %w", rawPattern, loadErr)
		}
		patterns = append(patterns, pattern)
	}

	violations := lint.Evaluate(idx, rules)
	patternViolations, err := lint.EvaluatePatternsWithOptions(idx, patterns, lint.PatternOptions{
		Lang: stringArg(args, "lang"),
	})
	if err != nil {
		return nil, err
	}
	violations = append(violations, patternViolations...)
	sort.Slice(violations, func(i, j int) bool {
		if violations[i].File == violations[j].File {
			if violations[i].StartLine == violations[j].StartLine {
				if violations[i].RuleID == violations[j].RuleID {
					return violations[i].Name < violations[j].Name
				}
				return violations[i].RuleID < violations[j].RuleID
			}
			return violations[i].StartLine < violations[j].StartLine
		}
		return violations[i].File < violations[j].File
	})
	if violations == nil {
		violations = []lint.Violation{}
	}

	return map[string]any{
		"rules":      rules,
		"patterns":   patterns,
		"violations": violations,
		"count":      len(violations),
	}, nil
}

// loadLintPattern resolves a gts_lint pattern argument. Patterns beginning with
// "(" are inline tree-sitter queries. Anything else is a file path that must
// resolve (after symlink evaluation) to a location inside the service root.
func (s *Service) loadLintPattern(raw string) (lint.QueryPattern, error) {
	trimmed := strings.TrimSpace(raw)
	if strings.HasPrefix(trimmed, "(") {
		return lint.QueryPattern{
			ID:    "inline-query",
			Path:  "<inline>",
			Query: trimmed,
		}, nil
	}

	root, err := filepath.Abs(s.defaultRoot)
	if err != nil {
		return lint.QueryPattern{}, err
	}
	rootReal, err := filepath.EvalSymlinks(root)
	if err != nil {
		return lint.QueryPattern{}, err
	}
	candidate := trimmed
	if !filepath.IsAbs(candidate) {
		candidate = filepath.Join(rootReal, candidate)
	}
	candidate, err = filepath.Abs(candidate)
	if err != nil {
		return lint.QueryPattern{}, err
	}
	resolved, err := filepath.EvalSymlinks(candidate)
	if err != nil {
		return lint.QueryPattern{}, err
	}
	rel, err := filepath.Rel(rootReal, resolved)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return lint.QueryPattern{}, fmt.Errorf("pattern path %q is outside the workspace", raw)
	}
	return lint.LoadQueryPattern(resolved)
}
