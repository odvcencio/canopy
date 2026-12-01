package mcp

import (
	"fmt"

	"m31labs.dev/canopy/pkg/complexity"
	"m31labs.dev/canopy/pkg/model"
	"m31labs.dev/canopy/pkg/risk"
	"m31labs.dev/canopy/pkg/testmap"
	"m31labs.dev/canopy/pkg/xref"
)

func (s *Service) callRisk(args map[string]any) (any, error) {
	target := s.stringArgOrDefault(args, "path", s.defaultRoot)
	cachePath := s.stringArgOrDefault(args, "cache", s.defaultCache)
	top := intArg(args, "top", 20)
	minRisk := floatArg(args, "min_risk", 0)
	since := s.stringArgOrDefault(args, "since", "90d")
	byPackage := boolArg(args, "by_package", false)

	idx, graph, _, err := s.loadFilteredIndexAndGraph(cachePath, target, boolArg(args, "include_generated", false), stringArg(args, "generator"))
	if err != nil {
		return nil, err
	}

	// Run complexity analysis and enrich with cached xref graph.
	compReport, err := complexity.Analyze(idx, idx.Root, complexity.Options{})
	if err != nil {
		return nil, fmt.Errorf("complexity analysis: %w", err)
	}
	complexity.EnrichWithXref(compReport, *graph)

	// Build test coverage map directly from cached xref graph.
	testMapLookup := mcpBuildTestMapLookup(idx, graph)

	// Run risk analysis.
	report, err := risk.Analyze(risk.Input{
		Index:      idx,
		Root:       target,
		Complexity: compReport,
		XrefGraph:  *graph,
		TestMap:    testMapLookup,
		Since:      since,
	})
	if err != nil {
		return nil, fmt.Errorf("risk analysis: %w", err)
	}

	// Apply --min-risk filter.
	if minRisk > 0 {
		filtered := report.Functions[:0]
		for _, fn := range report.Functions {
			if fn.Risk >= minRisk {
				filtered = append(filtered, fn)
			}
		}
		report.Functions = filtered
	}

	// Apply --top limit.
	if top > 0 {
		if len(report.Functions) > top {
			report.Functions = report.Functions[:top]
		}
		if len(report.Packages) > top {
			report.Packages = report.Packages[:top]
		}
	}

	if byPackage {
		return struct {
			Packages []risk.PackageRisk `json:"packages"`
			Summary  risk.RiskSummary   `json:"summary"`
		}{
			Packages: report.Packages,
			Summary:  report.Summary,
		}, nil
	}

	return report, nil
}

// mcpBuildTestMapLookup constructs a test coverage lookup map directly from the
// cached xref graph (matching testmap.Map's default MaxDepth=3) without
// triggering a redundant xref.Build.
func mcpBuildTestMapLookup(idx *model.Index, graph *xref.Graph) map[string]bool {
	if idx == nil || graph == nil {
		return nil
	}
	fileLang := make(map[string]string, len(idx.Files))
	for _, f := range idx.Files {
		fileLang[f.Path] = f.Language
	}
	var testIDs []string
	for _, def := range graph.Definitions {
		if def.Callable && testmap.IsTestFile(def.File, fileLang[def.File]) {
			testIDs = append(testIDs, def.ID)
		}
	}
	if len(testIDs) == 0 {
		return map[string]bool{}
	}
	walk := graph.Walk(testIDs, 3, false)
	lookup := make(map[string]bool, len(walk.Nodes))
	for _, node := range walk.Nodes {
		if !node.Callable || testmap.IsTestFile(node.File, fileLang[node.File]) {
			continue
		}
		key := fmt.Sprintf("%s\x00%s\x00%d", node.File, node.Name, node.StartLine)
		lookup[key] = true
	}
	return lookup
}
