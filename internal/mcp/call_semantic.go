package mcp

import (
	"context"
	"fmt"

	"m31labs.dev/canopy/pkg/vectorindex"
)

type semanticResult struct {
	Hits  []vectorindex.SearchHit `json:"hits"`
	Count int                     `json:"count"`
}

func (s *Service) callSemantic(args map[string]any) (any, error) {
	query, err := requiredStringArg(args, "query")
	if err != nil {
		return nil, err
	}
	top := intArg(args, "top", vectorindex.DefaultTop)
	if top <= 0 {
		return nil, fmt.Errorf("top must be positive")
	}

	ctx := context.Background()
	var semantic *vectorindex.Index
	if saved := stringArg(args, "vector_index"); saved != "" {
		semantic, err = vectorindex.Open(saved)
		if err != nil {
			return nil, fmt.Errorf("open semantic index: %w", err)
		}
	} else {
		idx, err := s.loadFilteredIndex(
			s.stringArgOrDefault(args, "cache", s.defaultCache),
			s.stringArgOrDefault(args, "path", s.defaultRoot),
			boolArg(args, "include_generated", false),
			stringArg(args, "generator"),
		)
		if err != nil {
			return nil, err
		}
		semantic, err = vectorindex.BuildFromIndex(idx, "", vectorindex.BuildOptions{Context: ctx})
		if err != nil {
			return nil, err
		}
	}
	hits, err := semantic.Search(ctx, query, vectorindex.SearchOptions{
		Top:      top,
		Language: stringArg(args, "lang"),
		Path:     stringArg(args, "file"),
		Kind:     stringArg(args, "kind"),
		FastScan: boolArg(args, "fastscan", false),
	})
	if err != nil {
		return nil, err
	}
	return semanticResult{Hits: hits, Count: len(hits)}, nil
}
