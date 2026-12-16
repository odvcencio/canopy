package mcp

import (
	"fmt"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

func (s *Service) callRefs(args map[string]any) (any, error) {
	name, err := requiredStringArg(args, "name")
	if err != nil {
		return nil, err
	}
	regexMode := boolArg(args, "regex", false)
	limit := intArg(args, "limit", 0)
	lang := stringArg(args, "lang")
	fileFilter := stringArg(args, "file")
	target := s.stringArgOrDefault(args, "path", s.defaultRoot)
	cachePath := s.stringArgOrDefault(args, "cache", s.defaultCache)

	idx, err := s.loadOrBuild(cachePath, target)
	if err != nil {
		return nil, err
	}
	idx = applyGeneratedFilter(idx, boolArg(args, "include_generated", false), stringArg(args, "generator"))

	matchReference := func(candidate string) bool { return candidate == name }
	if regexMode {
		compiled, compileErr := regexp.Compile(name)
		if compileErr != nil {
			return nil, fmt.Errorf("compile regex: %w", compileErr)
		}
		matchReference = compiled.MatchString
	}

	type referenceMatch struct {
		File        string `json:"file"`
		Kind        string `json:"kind"`
		Name        string `json:"name"`
		StartLine   int    `json:"start_line"`
		EndLine     int    `json:"end_line"`
		StartColumn int    `json:"start_column"`
		EndColumn   int    `json:"end_column"`
	}
	matches := make([]referenceMatch, 0, idx.ReferenceCount())
	for _, file := range idx.Files {
		if lang != "" && !strings.EqualFold(file.Language, lang) {
			continue
		}
		if fileFilter != "" && !refsFileMatches(file.Path, fileFilter) {
			continue
		}
		for _, reference := range file.References {
			if !matchReference(reference.Name) {
				continue
			}
			matches = append(matches, referenceMatch{
				File:        file.Path,
				Kind:        reference.Kind,
				Name:        reference.Name,
				StartLine:   reference.StartLine,
				EndLine:     reference.EndLine,
				StartColumn: reference.StartColumn,
				EndColumn:   reference.EndColumn,
			})
		}
	}

	sort.Slice(matches, func(i, j int) bool {
		if matches[i].File == matches[j].File {
			if matches[i].StartLine == matches[j].StartLine {
				if matches[i].StartColumn == matches[j].StartColumn {
					return matches[i].Name < matches[j].Name
				}
				return matches[i].StartColumn < matches[j].StartColumn
			}
			return matches[i].StartLine < matches[j].StartLine
		}
		return matches[i].File < matches[j].File
	})

	// limit <= 0 means unlimited, mirroring the CLI --limit 0 contract.
	// Truncate after sorting so a limited page is the deterministic
	// first N matches in file/line/column order. Like the CLI JSON
	// shapes, "truncated" is only present (true) when matches were cut;
	// "count" stays the number of matches actually returned.
	truncated := false
	if limit > 0 && len(matches) > limit {
		matches = matches[:limit]
		truncated = true
	}

	result := map[string]any{
		"matches": matches,
		"count":   len(matches),
	}
	if truncated {
		result["truncated"] = true
	}
	return result, nil
}

// refsFileMatches reports whether path equals the filter or lives under
// it as a directory, using a separator boundary so "a/b" does not match
// "a/b2".
func refsFileMatches(path, filter string) bool {
	path = filepath.Clean(path)
	filter = filepath.Clean(filter)
	if path == filter {
		return true
	}
	if !strings.HasSuffix(filter, string(filepath.Separator)) {
		filter += string(filepath.Separator)
	}
	return strings.HasPrefix(path, filter)
}
