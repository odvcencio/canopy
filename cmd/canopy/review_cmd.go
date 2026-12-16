package main

import (
	"fmt"
	"io"
	"os"
	"os/exec"
	"sort"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"m31labs.dev/canopy/internal/deps"
	"m31labs.dev/canopy/internal/indexcoverage"
	"m31labs.dev/canopy/pkg/boundaries"
	"m31labs.dev/canopy/pkg/capa"
	"m31labs.dev/canopy/pkg/complexity"
	"m31labs.dev/canopy/pkg/impact"
	"m31labs.dev/canopy/pkg/sarif"
	"m31labs.dev/canopy/pkg/xref"
)

type reviewComplexityDelta struct {
	File       string `json:"file"`
	Name       string `json:"name"`
	Cyclomatic int    `json:"cyclomatic"`
	Cognitive  int    `json:"cognitive"`
	Lines      int    `json:"lines"`
}

type reviewCapaMatch struct {
	Name       string `json:"name"`
	Category   string `json:"category"`
	Confidence string `json:"confidence"`
	AttackID   string `json:"attack_id,omitempty"`
}

type reviewReport struct {
	Base            string                  `json:"base"`
	ChangedFiles    int                     `json:"changed_files"`
	Files           []string                `json:"files"`
	IndexScope      string                  `json:"index_scope"`
	ComplexityDelta []reviewComplexityDelta `json:"complexity_delta,omitempty"`
	BoundaryIssues  []boundaries.Violation  `json:"boundary_issues,omitempty"`
	NewCapabilities []reviewCapaMatch       `json:"new_capabilities,omitempty"`
	BlastRadius     int                     `json:"blast_radius"`
	ParserHealth    *indexcoverage.Health   `json:"parser_health,omitempty"`
	Warnings        []string                `json:"warnings,omitempty"`
}

func newReviewCmd() *cobra.Command {
	var (
		cachePath  string
		noCache    bool
		base       string
		jsonOutput bool
		format     string
		timeout    time.Duration
	)

	cmd := &cobra.Command{
		Use:   "review [path]",
		Short: "Aggregate review report for changed files vs a base ref",
		Args:  cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			outFormat, err := resolveReviewFormat(format, jsonOutput, cmd.Flags().Changed("format"))
			if err != nil {
				return err
			}
			if base == "" {
				return fmt.Errorf("--base is required")
			}

			target := "."
			if len(args) == 1 {
				target = args[0]
			}

			// Get changed files via git diff.
			changed, err := reviewChangedFiles(target, base)
			if err != nil {
				return err
			}
			if len(changed) == 0 {
				report := reviewReport{Base: base, ChangedFiles: 0, Files: []string{}, IndexScope: "changed"}
				return emitReviewOutput(report, outFormat, os.Stdout)
			}

			changedSet := make(map[string]bool, len(changed))
			for _, f := range changed {
				changedSet[f] = true
			}

			stopPhase := startAnalysisPhase("loading or building the structural index")
			idx, changedScoped, err := loadOrBuildChanged(cmd, cachePath, target, noCache, changed)
			stopPhase()
			if err != nil {
				return err
			}
			parserHealth, parserHealthErr := indexcoverage.BuildHealthForPaths(idx, changed, 5)
			idx = applyGeneratedFilter(cmd, idx)

			report := reviewReport{
				Base:         base,
				ChangedFiles: len(changed),
				Files:        changed,
				IndexScope:   "repository",
			}
			if changedScoped {
				report.IndexScope = "changed"
			}
			if parserHealthErr == nil {
				report.ParserHealth = &parserHealth
			}
			var (
				reviewGraph      xref.Graph
				reviewGraphReady bool
			)

			// 1. Complexity for changed files.
			stopPhase = startAnalysisPhase("computing function complexity")
			compReport, compErr := complexity.Analyze(idx, idx.Root, complexity.Options{})
			stopPhase()
			if compErr != nil {
				return fmt.Errorf("complexity analysis: %w", compErr)
			}
			if compReport != nil {
				stopPhase = startAnalysisPhase("building cross-references")
				graph, xrefErr := xref.Build(idx)
				stopPhase()
				if xrefErr == nil {
					reviewGraph = graph
					reviewGraphReady = true
					complexity.EnrichWithXref(compReport, graph)
				} else {
					report.Warnings = append(report.Warnings, fmt.Sprintf("xref: %v", xrefErr))
				}
				for _, fn := range compReport.Functions {
					if !changedSet[fn.File] {
						continue
					}
					report.ComplexityDelta = append(report.ComplexityDelta, reviewComplexityDelta{
						File:       fn.File,
						Name:       fn.Name,
						Cyclomatic: fn.Cyclomatic,
						Cognitive:  fn.Cognitive,
						Lines:      fn.Lines,
					})
				}
			}

			// 2. Boundary violations.
			cfg, cfgErr := boundaries.LoadConfig(target)
			if cfgErr != nil {
				report.Warnings = append(report.Warnings, fmt.Sprintf("boundaries: %v", cfgErr))
			} else if cfg != nil && len(cfg.Rules) > 0 {
				depReport, depErr := deps.Build(idx, deps.Options{Mode: "package", IncludeEdges: true})
				if depErr != nil {
					report.Warnings = append(report.Warnings, fmt.Sprintf("boundaries: %v", depErr))
				} else {
					importEdges := make([]boundaries.ImportEdge, 0, len(depReport.Edges))
					for _, edge := range depReport.Edges {
						if edge.Internal {
							importEdges = append(importEdges, boundaries.ImportEdge{From: edge.From, To: edge.To})
						}
					}
					violations := boundaries.Evaluate(cfg, importEdges)
					for _, v := range violations {
						for _, f := range changed {
							pkg := reviewFileToPackage(f)
							if pkg == v.From || pkg == v.To {
								report.BoundaryIssues = append(report.BoundaryIssues, v)
								break
							}
						}
					}
				}
			}

			// 3. Capabilities in changed files.
			rules := capa.BuiltinRules()
			changedIdx := *idx
			changedIdx.Files = nil
			changedIdx.Errors = nil
			for _, f := range idx.Files {
				if changedSet[f.Path] {
					changedIdx.Files = append(changedIdx.Files, f)
				}
			}
			matches := capa.Detect(&changedIdx, rules)
			for _, m := range matches {
				report.NewCapabilities = append(report.NewCapabilities, reviewCapaMatch{
					Name:       m.Rule.Name,
					Category:   m.Rule.Category,
					Confidence: m.Rule.Confidence,
					AttackID:   m.Rule.AttackID,
				})
			}

			// 4. Blast radius.
			impactOpts := impact.Options{
				DiffRef:  base,
				Root:     target,
				MaxDepth: 5,
			}
			var impactResult *impact.Result
			var impactErr error
			stopPhase = startAnalysisPhase("computing the change blast radius")
			if reviewGraphReady {
				impactResult, impactErr = impact.AnalyzeWithGraph(idx, reviewGraph, impactOpts)
			} else {
				impactResult, impactErr = impact.Analyze(idx, impactOpts)
			}
			stopPhase()
			if impactErr != nil {
				report.Warnings = append(report.Warnings, fmt.Sprintf("impact: %v", impactErr))
			} else if impactResult != nil {
				report.BlastRadius = impactResult.TotalAffected
			} else {
				report.Warnings = append(report.Warnings, "impact: no result")
			}

			if outFormat != "text" {
				return emitReviewOutput(report, outFormat, os.Stdout)
			}

			// Text output.
			fmt.Printf("review: base=%s changed_files=%d index_scope=%s blast_radius=%d", report.Base, report.ChangedFiles, report.IndexScope, report.BlastRadius)
			if report.ParserHealth != nil {
				fmt.Printf(" parser_health=%s", report.ParserHealth.Status)
			}
			fmt.Println()
			if report.ParserHealth != nil && len(report.ParserHealth.IssueFiles) > 0 {
				fmt.Println("\nparser issues in changed files:")
				for _, file := range report.ParserHealth.IssueFiles {
					fmt.Printf("  %s status=%s gaps=%d\n", file.Path, file.Coverage.Status, len(file.Coverage.Gaps))
				}
			}
			if len(report.ComplexityDelta) > 0 {
				fmt.Println("\ncomplexity in changed files:")
				for _, cd := range report.ComplexityDelta {
					fmt.Printf("  %s %s cyc=%d cog=%d lines=%d\n", cd.File, cd.Name, cd.Cyclomatic, cd.Cognitive, cd.Lines)
				}
			}
			if len(report.BoundaryIssues) > 0 {
				fmt.Printf("\nboundary violations: %d\n", len(report.BoundaryIssues))
				for _, v := range report.BoundaryIssues {
					fmt.Printf("  %s\n", v.Message)
				}
			}
			if len(report.Warnings) > 0 {
				fmt.Println("\nwarnings:")
				for _, w := range report.Warnings {
					fmt.Printf("  %s\n", w)
				}
			}
			if len(report.NewCapabilities) > 0 {
				fmt.Printf("\ncapabilities detected: %d\n", len(report.NewCapabilities))
				for _, c := range report.NewCapabilities {
					fmt.Printf("  %s (%s, %s)\n", c.Name, c.Category, c.Confidence)
				}
			}
			return nil
		},
	}

	cmd.Flags().StringVar(&cachePath, "cache", "", "load index from cache instead of parsing")
	cmd.Flags().BoolVar(&noCache, "no-cache", false, "skip auto-discovery of cached index")
	cmd.Flags().StringVar(&base, "base", "", "git ref to diff against (required)")
	cmd.Flags().BoolVar(&jsonOutput, "json", false, "emit JSON output")
	cmd.Flags().StringVar(&format, "format", "text", "output format: text, json, or sarif")
	cmd.Flags().DurationVar(&timeout, "timeout", defaultAnalysisTimeout, "hard runtime limit, capped at 4m45s")
	cmd.RunE = boundedAnalysisRun(&timeout, cmd.RunE)
	return cmd
}

func resolveReviewFormat(format string, jsonOutput, formatChanged bool) (string, error) {
	resolved := strings.ToLower(strings.TrimSpace(format))
	if resolved == "" {
		resolved = "text"
	}
	if jsonOutput && !formatChanged {
		resolved = "json"
	}
	switch resolved {
	case "text", "json", "sarif":
		return resolved, nil
	default:
		return "", fmt.Errorf("unknown review format %q (expected text, json, or sarif)", format)
	}
}

func emitReviewOutput(report reviewReport, format string, w io.Writer) error {
	switch format {
	case "json":
		return emitJSON(report)
	case "sarif":
		return buildReviewSARIF(report).Encode(w)
	case "text":
		fmt.Fprintf(w, "review: base=%s changed_files=%d\n", report.Base, report.ChangedFiles)
		return nil
	default:
		return fmt.Errorf("unknown review format %q (expected text, json, or sarif)", format)
	}
}

func buildReviewSARIF(report reviewReport) *sarif.Log {
	log := sarif.NewLog()
	log.AddRule("canopy/review/complexity", "Function complexity metrics in changed files")
	log.AddRule("canopy/review/boundary", "Architecture boundary violation introduced or touched by change")
	log.AddRule("canopy/review/capability", "Security capability detected in changed files")

	for _, cd := range report.ComplexityDelta {
		log.AddResult(
			"canopy/review/complexity",
			"warning",
			fmt.Sprintf("%s: cyclomatic=%d cognitive=%d lines=%d", cd.Name, cd.Cyclomatic, cd.Cognitive, cd.Lines),
			cd.File,
			1,
			1,
		)
	}
	for _, bv := range report.BoundaryIssues {
		file := bv.From
		if len(report.Files) > 0 && file == "" {
			file = report.Files[0]
		}
		log.AddResult("canopy/review/boundary", "error", bv.Message, file, 1, 1)
	}
	defaultFile := ""
	if len(report.Files) > 0 {
		defaultFile = report.Files[0]
	}
	for _, capMatch := range report.NewCapabilities {
		msg := fmt.Sprintf("capability detected: %s (%s, confidence=%s)", capMatch.Name, capMatch.Category, capMatch.Confidence)
		if capMatch.AttackID != "" {
			msg += fmt.Sprintf(" [%s]", capMatch.AttackID)
		}
		log.AddResult("canopy/review/capability", "note", msg, defaultFile, 1, 1)
	}
	return log
}

func reviewChangedFiles(repoDir, base string) ([]string, error) {
	gitCmd := exec.Command("git", "-C", repoDir, "diff", "--name-only", base)
	out, err := gitCmd.Output()
	if err != nil {
		return nil, fmt.Errorf("git diff --name-only %s: %w", base, err)
	}
	var files []string
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		line = strings.TrimSpace(line)
		if line != "" {
			files = append(files, line)
		}
	}
	sort.Strings(files)
	return files, nil
}

func reviewFileToPackage(path string) string {
	parts := strings.Split(path, "/")
	if len(parts) <= 1 {
		return "."
	}
	return strings.Join(parts[:len(parts)-1], "/")
}
