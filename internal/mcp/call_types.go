package mcp

import (
	"m31labs.dev/canopy/pkg/typemetrics"
)

func (s *Service) callTypeMetrics(args map[string]any) (any, error) {
	target := s.stringArgOrDefault(args, "path", s.defaultRoot)
	cachePath := s.stringArgOrDefault(args, "cache", s.defaultCache)
	sortField := s.stringArgOrDefault(args, "sort", "fields")
	top := intArg(args, "top", 0)
	minFields := intArg(args, "min_fields", 0)

	idx, graph, _, err := s.loadFilteredIndexAndGraph(cachePath, target, boolArg(args, "include_generated", false), stringArg(args, "generator"))
	if err != nil {
		return nil, err
	}

	report, err := typemetrics.Analyze(idx, idx.Root, *graph)
	if err != nil {
		return nil, err
	}

	_ = sortField
	_ = top
	_ = minFields

	return report, nil
}
