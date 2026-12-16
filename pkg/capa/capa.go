package capa

import (
	"path/filepath"
	"sort"
	"strings"

	"m31labs.dev/canopy/pkg/model"
)

// Rule defines a capability detection pattern.
type Rule struct {
	Name         string   `json:"name"`
	Description  string   `json:"description"`
	AttackID     string   `json:"attack_id"`
	Category     string   `json:"category"`
	AnyAPIs      []string `json:"any_apis,omitempty"`
	AllAPIs      []string `json:"all_apis,omitempty"`
	Confidence   string   `json:"confidence"`
	FileGlobs    []string `json:"file_globs,omitempty"`
	ExcludeFiles []string `json:"exclude_files,omitempty"`
	ExcludeAPIs  []string `json:"exclude_apis,omitempty"`
	PrefixMatch  bool     `json:"prefix_match,omitempty"`
}

// Match represents a detected capability.
type Match struct {
	Rule        Rule     `json:"rule"`
	MatchedAPIs []string `json:"matched_apis"`
	Functions   []string `json:"functions"`
	Files       []string `json:"files"`
}

type apiLocation struct {
	file     string
	function string
}

// Detect runs capability detection against an index using the provided rules.
func Detect(idx *model.Index, rules []Rule) []Match {
	if idx == nil {
		return []Match{}
	}
	apiUsage := make(map[string][]apiLocation)

	for _, f := range idx.Files {
		for _, ref := range f.References {
			if ref.Kind != "reference.call" {
				continue
			}
			// Find enclosing function
			enclosing := ""
			for _, sym := range f.Symbols {
				if sym.StartLine <= ref.StartLine && ref.StartLine <= sym.EndLine {
					enclosing = sym.Name
					break
				}
			}
			// References outside every symbol span stay unattributed
			// (enclosing == ""); never fall back to an unrelated symbol.
			apiUsage[ref.Name] = append(apiUsage[ref.Name], apiLocation{file: filepath.ToSlash(f.Path), function: enclosing})
		}
	}

	matches := []Match{}
	for _, rule := range rules {
		m := matchRule(rule, apiUsage)
		if m != nil {
			matches = append(matches, *m)
		}
	}
	return matches
}

func matchRule(rule Rule, apiUsage map[string][]apiLocation) *Match {
	filtered := make(map[string][]apiLocation)
	for api, locations := range apiUsage {
		if excludedAPI(api, rule.ExcludeAPIs, rule.PrefixMatch) {
			continue
		}
		for _, loc := range locations {
			if fileAllowed(loc.file, rule.FileGlobs, rule.ExcludeFiles) {
				filtered[api] = append(filtered[api], loc)
			}
		}
	}
	fileSet, funcSet := make(map[string]bool), make(map[string]bool)
	var matched []string
	add := func(api string) {
		matched = append(matched, api)
		for _, loc := range filtered[api] {
			fileSet[loc.file] = true
			if loc.function != "" {
				funcSet[loc.function] = true
			}
		}
	}
	if len(rule.AllAPIs) > 0 {
		for _, api := range rule.AllAPIs {
			if len(matchingAPIs(api, filtered, rule.PrefixMatch)) == 0 {
				return nil
			}
		}
		for _, api := range rule.AllAPIs {
			for _, actual := range matchingAPIs(api, filtered, rule.PrefixMatch) {
				add(actual)
			}
		}
	} else if len(rule.AnyAPIs) > 0 {
		for _, api := range rule.AnyAPIs {
			for _, actual := range matchingAPIs(api, filtered, rule.PrefixMatch) {
				add(actual)
			}
		}
		if len(matched) == 0 {
			return nil
		}
	} else {
		return nil
	}
	files, funcs := make([]string, 0, len(fileSet)), make([]string, 0, len(funcSet))
	for f := range fileSet {
		files = append(files, f)
	}
	for f := range funcSet {
		funcs = append(funcs, f)
	}
	sort.Strings(files)
	sort.Strings(funcs)
	return &Match{Rule: rule, MatchedAPIs: matched, Functions: funcs, Files: files}
}

func matchingAPIs(pattern string, usage map[string][]apiLocation, prefix bool) []string {
	if _, ok := usage[pattern]; ok {
		names := []string{pattern}
		if prefix {
			for name := range usage {
				if name != pattern && strings.HasPrefix(name, pattern) {
					names = append(names, name)
				}
			}
			sort.Strings(names)
		}
		return names
	}
	if !prefix {
		return nil
	}
	var names []string
	for name := range usage {
		if strings.HasPrefix(name, pattern) {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	return names
}
func excludedAPI(api string, excludes []string, prefix bool) bool {
	for _, pattern := range excludes {
		if api == pattern || (prefix && strings.HasPrefix(api, pattern)) {
			return true
		}
	}
	return false
}
func fileAllowed(file string, globs, excludes []string) bool {
	file = filepath.ToSlash(file)
	for _, pattern := range excludes {
		if ok, _ := filepath.Match(filepath.ToSlash(pattern), file); ok {
			return false
		}
	}
	if len(globs) == 0 {
		return true
	}
	for _, pattern := range globs {
		if ok, _ := filepath.Match(filepath.ToSlash(pattern), file); ok {
			return true
		}
	}
	return false
}
