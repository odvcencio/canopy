package mcp

import (
	"m31labs.dev/canopy/pkg/complexity"
)

func (s *Service) callComplexity(args map[string]any) (any, error) {
	target := s.stringArgOrDefault(args, "path", s.defaultRoot)
	cachePath := s.stringArgOrDefault(args, "cache", s.defaultCache)
	minCyclomatic := intArg(args, "min_cyclomatic", 0)
	sortField := s.stringArgOrDefault(args, "sort", "cyclomatic")
	top := intArg(args, "top", 0)

	idx, graph, _, err := s.loadFilteredIndexAndGraph(cachePath, target, boolArg(args, "include_generated", false), stringArg(args, "generator"))
	if err != nil {
		return nil, err
	}

	opts := complexity.Options{
		MinCyclomatic: minCyclomatic,
		Sort:          sortField,
		Top:           top,
	}

	report, err := complexity.Analyze(idx, idx.Root, opts)
	if err != nil {
		return nil, err
	}

	if graph != nil {
		complexity.EnrichWithXref(report, *graph)
	}

	return report, nil
}
