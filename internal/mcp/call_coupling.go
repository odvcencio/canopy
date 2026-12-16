package mcp

import (
	"m31labs.dev/canopy/pkg/coupling"
)

func (s *Service) callCoupling(args map[string]any) (any, error) {
	target := s.stringArgOrDefault(args, "path", s.defaultRoot)
	cachePath := s.stringArgOrDefault(args, "cache", s.defaultCache)
	sortField := s.stringArgOrDefault(args, "sort", "distance")
	top := intArg(args, "top", 0)
	minDistance := floatArg(args, "min_distance", 0)

	idx, graph, _, err := s.loadFilteredIndexAndGraph(cachePath, target, boolArg(args, "include_generated", false), stringArg(args, "generator"))
	if err != nil {
		return nil, err
	}

	report, err := coupling.Analyze(idx, *graph)
	if err != nil {
		return nil, err
	}

	_ = sortField
	_ = top
	_ = minDistance

	return report, nil
}
