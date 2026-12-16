package main

import (
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"m31labs.dev/canopy/pkg/boundaries"
	"m31labs.dev/canopy/pkg/capa"
	"m31labs.dev/canopy/pkg/policy"
)

type policyCLIResult struct {
	Passed   bool             `json:"passed"`
	Summary  string           `json:"summary"`
	Findings []policy.Finding `json:"findings"`
}

func newPolicyCmd() *cobra.Command {
	var (
		cachePath             string
		noCache               bool
		jsonOutput            bool
		format                string
		failOnCycles          bool
		maxBoundaryViolations int
		denyCategories        []string
		minCoverage           float64
		timeout               time.Duration
	)

	cmd := &cobra.Command{
		Use:   "policy [path]",
		Short: "Evaluate structural policy gates across cycles, boundaries, capabilities, and coverage",
		Args:  cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			target := "."
			if len(args) == 1 {
				target = args[0]
			}

			outFormat := strings.ToLower(strings.TrimSpace(format))
			if jsonOutput {
				outFormat = "json"
			}
			switch outFormat {
			case "", "text", "json", "sarif":
			default:
				return fmt.Errorf("unsupported --format %q (expected text, json, or sarif)", format)
			}
			if outFormat == "" {
				outFormat = "text"
			}

			idx, err := loadOrBuild(cmd, cachePath, target, noCache)
			if err != nil {
				return err
			}
			idx = applyGeneratedFilter(cmd, idx)

			ctx := policy.NewContext(target, idx)
			cfg, err := boundaries.LoadConfig(target)
			if err == nil {
				ctx.Boundaries = cfg
			} else if !os.IsNotExist(err) {
				return err
			}

			var normalizedDeny []string
			for _, raw := range denyCategories {
				for _, part := range strings.Split(raw, ",") {
					part = strings.TrimSpace(part)
					if part != "" {
						normalizedDeny = append(normalizedDeny, part)
					}
				}
			}
			if len(normalizedDeny) > 0 {
				ctx.CapabilityRules = capa.BuiltinRules()
			}

			gate := policy.Gate{
				FailOnCycles:   failOnCycles,
				DenyCategories: normalizedDeny,
			}
			if cmd.Flags().Changed("max-boundary-violations") {
				v := maxBoundaryViolations
				gate.MaxBoundaryViolations = &v
			}
			if cmd.Flags().Changed("min-coverage") {
				v := minCoverage
				gate.MinCoverage = &v
			}

			report, err := policy.Evaluate(ctx, gate)
			if err != nil {
				return err
			}
			findings := report.Findings
			if findings == nil {
				findings = []policy.Finding{}
			}

			switch outFormat {
			case "sarif":
				log := report.ToSARIF()
				if err := log.Encode(os.Stdout); err != nil {
					return err
				}
			case "json":
				res := policyCLIResult{
					Passed:   report.Passed,
					Summary:  report.Summary,
					Findings: findings,
				}
				if err := emitJSON(res); err != nil {
					return err
				}
			default:
				fmt.Printf("policy: %s\n", report.Summary)
				for _, f := range findings {
					if f.File != "" && f.StartLine > 0 {
						fmt.Printf("  [%s] %s (%s:%d): %s\n", f.Severity, f.RuleID, f.File, f.StartLine, f.Message)
					} else if f.File != "" {
						fmt.Printf("  [%s] %s (%s): %s\n", f.Severity, f.RuleID, f.File, f.Message)
					} else {
						fmt.Printf("  [%s] %s: %s\n", f.Severity, f.RuleID, f.Message)
					}
				}
			}

			if !report.Passed {
				return exitCodeError{code: 3, err: fmt.Errorf("policy check failed: %s", report.Summary)}
			}
			return nil
		},
	}

	cmd.Flags().StringVar(&cachePath, "cache", "", "load index from cache instead of parsing")
	cmd.Flags().BoolVar(&noCache, "no-cache", false, "skip auto-discovery of cached index")
	cmd.Flags().BoolVar(&jsonOutput, "json", false, "emit JSON output")
	cmd.Flags().StringVar(&format, "format", "text", "output format: text, json, sarif")
	cmd.Flags().BoolVar(&failOnCycles, "fail-on-cycles", false, "fail if dependency cycles are detected")
	cmd.Flags().IntVar(&maxBoundaryViolations, "max-boundary-violations", 0, "maximum allowed boundary violations")
	cmd.Flags().StringArrayVar(&denyCategories, "deny-category", nil, "capability category to deny (repeatable or comma-separated)")
	cmd.Flags().Float64Var(&minCoverage, "min-coverage", 0, "minimum required symbol test coverage ratio (0.0-1.0)")
	cmd.Flags().DurationVar(&timeout, "timeout", defaultAnalysisTimeout, "hard runtime limit, capped at 4m45s")
	cmd.RunE = boundedAnalysisRun(&timeout, cmd.RunE)
	return cmd
}
