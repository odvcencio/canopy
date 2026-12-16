// Package risk computes composite risk scores per function and per package by
// combining complexity, coupling (fan-out), git churn, and test coverage into a
// single prioritised score.
package risk

import (
	"fmt"
	"math"
	"path/filepath"
	"sort"
	"strings"

	"m31labs.dev/canopy/pkg/complexity"
	"m31labs.dev/canopy/pkg/hotspot"
	"m31labs.dev/canopy/pkg/model"
	"m31labs.dev/canopy/pkg/xref"
)

// FunctionRisk holds the composite risk score and its constituent signals for a single function.
type FunctionRisk struct {
	File          string  `json:"file"`
	Name          string  `json:"name"`
	Kind          string  `json:"kind"`
	StartLine     int     `json:"start_line"`
	EndLine       int     `json:"end_line"`
	Risk          float64 `json:"risk"`
	ComplexityPct float64 `json:"complexity_pct"`
	CouplingPct   float64 `json:"coupling_pct"`
	ChurnPct      float64 `json:"churn_pct"`
	UntestedPct   float64 `json:"untested_pct"`
	Cyclomatic    int     `json:"cyclomatic"`
	FanOut        int     `json:"fan_out"`
	Commits       int     `json:"commits"`
	HasTest       bool    `json:"has_test"`
}

// PackageRisk aggregates function-level risk scores at the package (directory) level.
type PackageRisk struct {
	Package       string  `json:"package"`
	MaxRisk       float64 `json:"max_risk"`
	P90Risk       float64 `json:"p90_risk"`
	AvgRisk       float64 `json:"avg_risk"`
	HighRiskCount int     `json:"high_risk_count"`
	Functions     int     `json:"functions"`
}

// RiskSummary provides repo-wide aggregate risk statistics.
type RiskSummary struct {
	TotalFunctions int     `json:"total_functions"`
	MaxRisk        float64 `json:"max_risk"`
	P90Risk        float64 `json:"p90_risk"`
	AvgRisk        float64 `json:"avg_risk"`
	HighRiskCount  int     `json:"high_risk_count"`
}

// Report contains the full risk analysis result.
type Report struct {
	Functions []FunctionRisk `json:"functions"`
	Packages  []PackageRisk  `json:"packages"`
	Summary   RiskSummary    `json:"summary"`
}

// Input supplies the data sources required by Analyze.
type Input struct {
	Index      *model.Index
	Root       string
	Complexity *complexity.Report
	XrefGraph  xref.Graph
	TestMap    map[string]bool // key = "file\x00name\x00startLine" -> has test
	Since      string          // git churn window, e.g. "90d"
}

// Analyze computes composite risk scores for every function in the complexity
// report, aggregates them per package, and returns a sorted report.
func Analyze(input Input) (*Report, error) {
	if input.Complexity == nil || len(input.Complexity.Functions) == 0 {
		return &Report{}, nil
	}

	fns := input.Complexity.Functions

	// Collect git churn per file.
	since := input.Since
	if since == "" {
		since = "90d"
	}
	root := input.Root
	if root == "" {
		root = "."
	}
	rawGitChurn, err := hotspot.GitChurn(root, since)
	if err != nil {
		if hotspot.ResolveGitRoot(root) != "" {
			// Inside a Git repository but `git log` failed: surface the
			// error instead of silently masking it as zero churn.
			return nil, fmt.Errorf("git churn: %w", err)
		}
		// Not a Git repository: zero churn is the expected outcome,
		// not an error (mirrors hotspot's graceful degradation).
		rawGitChurn = map[string]hotspot.FileChurn{}
	}
	// GitChurn keys are git-root-relative; function metrics are
	// scan-root-relative. When the scan root is a subdirectory of the
	// repository those keys differ (e.g. "sub/a.go" vs "a.go") and every
	// lookup misses, losing all churn. Normalize exactly as hotspot does.
	rawChurn := hotspot.NormalizeChurnMap(rawGitChurn, root)
	churnFor := func(file string) hotspot.FileChurn {
		candidates := []string{filepath.ToSlash(filepath.Clean(file))}
		if filepath.IsAbs(file) {
			// Relate both the raw and symlink-resolved file/root (best effort)
			// so /tmp vs /private/tmp style paths still match.
			if absRoot, err := filepath.Abs(root); err == nil {
				addRel := func(base, target string) {
					if rel, err := filepath.Rel(base, target); err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
						cand := filepath.ToSlash(filepath.Clean(rel))
						for _, c := range candidates {
							if c == cand {
								return
							}
						}
						candidates = append(candidates, cand)
					}
				}
				addRel(absRoot, file)
				addRel(evalSymlinksBestEffort(absRoot), evalSymlinksBestEffort(file))
			}
		}
		// Prefer the scan-root-relative form, then fall back to the raw
		// git-root-relative form for metrics keyed that way.
		for _, cand := range candidates {
			if fc, ok := rawChurn[cand]; ok {
				return fc
			}
		}
		for _, cand := range candidates {
			if fc, ok := rawGitChurn[cand]; ok {
				return fc
			}
		}
		return hotspot.FileChurn{}
	}

	// Build raw value slices for percentile ranking.
	n := len(fns)
	rawCyclomatic := make([]float64, n)
	rawFanOut := make([]float64, n)
	rawChurnValues := make([]float64, n)

	for i, fn := range fns {
		rawCyclomatic[i] = float64(fn.Cyclomatic)
		rawFanOut[i] = float64(fn.FanOut)
		fc := churnFor(fn.File)
		rawChurnValues[i] = float64(fc.Commits) + float64(fc.Authors)*0.5
	}

	pctCyclomatic := percentileRank(rawCyclomatic)
	pctFanOut := percentileRank(rawFanOut)
	pctChurn := percentileRank(rawChurnValues)

	// Build function risk entries.
	results := make([]FunctionRisk, n)
	for i, fn := range fns {
		key := fmt.Sprintf("%s\x00%s\x00%d", fn.File, fn.Name, fn.StartLine)
		hasTested := false
		if input.TestMap != nil {
			hasTested = input.TestMap[key]
		}

		untested := 1.0
		if hasTested {
			untested = 0.01
		}

		fc := churnFor(fn.File)

		risk := geometricMean(pctCyclomatic[i], pctFanOut[i], pctChurn[i], untested)

		results[i] = FunctionRisk{
			File:          fn.File,
			Name:          fn.Name,
			Kind:          fn.Kind,
			StartLine:     fn.StartLine,
			EndLine:       fn.EndLine,
			Risk:          risk,
			ComplexityPct: pctCyclomatic[i],
			CouplingPct:   pctFanOut[i],
			ChurnPct:      pctChurn[i],
			UntestedPct:   untested,
			Cyclomatic:    fn.Cyclomatic,
			FanOut:        fn.FanOut,
			Commits:       fc.Commits,
			HasTest:       hasTested,
		}
	}

	// Sort functions by risk descending.
	sort.SliceStable(results, func(i, j int) bool {
		if results[i].Risk != results[j].Risk {
			return results[i].Risk > results[j].Risk
		}
		if results[i].File != results[j].File {
			return results[i].File < results[j].File
		}
		if results[i].StartLine != results[j].StartLine {
			return results[i].StartLine < results[j].StartLine
		}
		return results[i].Name < results[j].Name
	})

	// Package aggregation.
	pkgMap := map[string][]FunctionRisk{}
	for _, fr := range results {
		pkg := filepath.Dir(fr.File)
		pkgMap[pkg] = append(pkgMap[pkg], fr)
	}

	packages := make([]PackageRisk, 0, len(pkgMap))
	for pkg, funcs := range pkgMap {
		pr := aggregatePackage(pkg, funcs)
		packages = append(packages, pr)
	}
	sort.SliceStable(packages, func(i, j int) bool {
		if packages[i].MaxRisk != packages[j].MaxRisk {
			return packages[i].MaxRisk > packages[j].MaxRisk
		}
		return packages[i].Package < packages[j].Package
	})

	// Summary.
	summary := computeSummary(results)

	return &Report{
		Functions: results,
		Packages:  packages,
		Summary:   summary,
	}, nil
}

// percentileRank converts raw values to percentile ranks in [0, 1].
// percentileRank converts raw values to percentile ranks in [0, 1].
// Tied values share the average (mid) rank of the positions they occupy:
// all members of a tie group receive the same rank, a group tied at the
// maximum averages its span instead of collapsing to its first position,
// and an all-equal slice (no signal, e.g. zero churn everywhere) ranks
// every value neutrally at 0.5 — consistent with the single-value case
// below rather than all-zero.
func percentileRank(values []float64) []float64 {
	n := len(values)
	if n == 0 {
		return nil
	}
	if n == 1 {
		return []float64{0.5}
	}

	sorted := make([]float64, n)
	copy(sorted, values)
	sort.Float64s(sorted)

	ranks := make([]float64, n)
	for i, v := range values {
		lo := sort.SearchFloat64s(sorted, v)
		hi := sort.Search(len(sorted), func(j int) bool { return sorted[j] > v }) - 1
		if hi < lo {
			hi = lo
		}
		ranks[i] = (float64(lo) + float64(hi)) / 2 / float64(n-1)
	}
	return ranks
}

// geometricMean computes the geometric mean of four values, clamping each to a
// minimum epsilon to prevent a zero in one dimension from collapsing the score.
func geometricMean(a, b, c, d float64) float64 {
	const epsilon = 0.01
	a = math.Max(a, epsilon)
	b = math.Max(b, epsilon)
	c = math.Max(c, epsilon)
	d = math.Max(d, epsilon)
	return math.Pow(a*b*c*d, 0.25)
}

// aggregatePackage computes aggregate risk statistics for a set of functions
// belonging to the same package.
func aggregatePackage(pkg string, funcs []FunctionRisk) PackageRisk {
	n := len(funcs)
	if n == 0 {
		return PackageRisk{Package: pkg}
	}

	var maxR, sumR float64
	highCount := 0
	risks := make([]float64, n)

	for i, fr := range funcs {
		risks[i] = fr.Risk
		sumR += fr.Risk
		if fr.Risk > maxR {
			maxR = fr.Risk
		}
		if fr.Risk > 0.7 {
			highCount++
		}
	}

	sort.Float64s(risks)
	p90Idx := int(float64(n-1) * 0.9)
	if p90Idx >= n {
		p90Idx = n - 1
	}

	return PackageRisk{
		Package:       pkg,
		MaxRisk:       maxR,
		P90Risk:       risks[p90Idx],
		AvgRisk:       sumR / float64(n),
		HighRiskCount: highCount,
		Functions:     n,
	}
}

// evalSymlinksBestEffort returns the symlink-resolved path, or p unchanged if
// resolution fails.
func evalSymlinksBestEffort(p string) string {
	if resolved, err := filepath.EvalSymlinks(p); err == nil {
		return resolved
	}
	return p
}

// computeSummary calculates repo-wide aggregate risk statistics.
func computeSummary(funcs []FunctionRisk) RiskSummary {
	n := len(funcs)
	if n == 0 {
		return RiskSummary{}
	}

	var maxR, sumR float64
	highCount := 0
	risks := make([]float64, n)

	for i, fr := range funcs {
		risks[i] = fr.Risk
		sumR += fr.Risk
		if fr.Risk > maxR {
			maxR = fr.Risk
		}
		if fr.Risk > 0.7 {
			highCount++
		}
	}

	sort.Float64s(risks)
	p90Idx := int(float64(n-1) * 0.9)
	if p90Idx >= n {
		p90Idx = n - 1
	}

	return RiskSummary{
		TotalFunctions: n,
		MaxRisk:        maxR,
		P90Risk:        risks[p90Idx],
		AvgRisk:        sumR / float64(n),
		HighRiskCount:  highCount,
	}
}
