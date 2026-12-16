package policy

import (
	"crypto/sha256"
	"fmt"
	"sort"
	"strings"
	"sync"

	"m31labs.dev/canopy/pkg/boundaries"
	"m31labs.dev/canopy/pkg/capa"
	"m31labs.dev/canopy/pkg/model"
	"m31labs.dev/canopy/pkg/risk"
	"m31labs.dev/canopy/pkg/sarif"
	"m31labs.dev/canopy/pkg/xref"
)

// Context contains reusable inputs and lazily builds a shared call graph.
type Context struct {
	Root            string
	Index           *model.Index
	Boundaries      *boundaries.Config
	CapabilityRules []capa.Rule
	RiskReport      *risk.Report
	graph           *xref.Graph
	graphErr        error
	graphOnce       sync.Once
}

func NewContext(root string, idx *model.Index) *Context { return &Context{Root: root, Index: idx} }

func (c *Context) Graph() (xref.Graph, error) {
	if c == nil {
		return xref.Graph{}, fmt.Errorf("policy context is nil")
	}
	c.graphOnce.Do(func() {
		if c.Index == nil {
			c.graphErr = fmt.Errorf("index is nil")
			return
		}
		g, err := xref.Build(c.Index)
		if err != nil {
			c.graphErr = err
			return
		}
		c.graph = &g
	})
	if c.graphErr != nil {
		return xref.Graph{}, c.graphErr
	}
	return *c.graph, nil
}

// Gate defines optional CI thresholds. Nil integer pointers disable their check.
type Gate struct {
	MaxBoundaryViolations *int
	DenyCategories        []string
	MaxHighRiskFunctions  *int
	MinCoverage           *float64
	FailOnCycles          bool
}

type Finding struct {
	ID        string
	RuleID    string
	Severity  string
	File      string
	StartLine int
	Message   string
}
type Report struct {
	Passed   bool
	Findings []Finding
	Summary  string
}

func (c *Context) ImportEdges() []boundaries.ImportEdge {
	if c == nil || c.Index == nil {
		return nil
	}
	var edges []boundaries.ImportEdge
	for _, f := range c.Index.Files {
		for _, imp := range f.Imports {
			edges = append(edges, boundaries.ImportEdge{From: f.Path, To: imp})
		}
	}
	return edges
}

// Evaluate runs configured checks and returns findings in stable order.
func Evaluate(ctx *Context, gate Gate) (*Report, error) {
	if ctx == nil {
		return nil, fmt.Errorf("policy context is nil")
	}
	if ctx.Index == nil {
		return nil, fmt.Errorf("index is nil")
	}
	r := &Report{Passed: true, Findings: []Finding{}}
	add := func(rule, severity, file string, line int, msg string) {
		h := sha256.Sum256([]byte(fmt.Sprintf("%s\x00%s\x00%d\x00%s", rule, file, line, msg)))
		r.Findings = append(r.Findings, Finding{ID: fmt.Sprintf("%x", h[:8]), RuleID: rule, Severity: severity, File: file, StartLine: line, Message: msg})
	}
	violations := boundaries.Evaluate(ctx.Boundaries, ctx.ImportEdges())
	if gate.MaxBoundaryViolations != nil && len(violations) > *gate.MaxBoundaryViolations {
		for _, v := range violations {
			add("boundary", "error", v.From, 0, v.Message)
		}
	}
	for _, m := range capa.Detect(ctx.Index, ctx.CapabilityRules) {
		for _, category := range gate.DenyCategories {
			if strings.EqualFold(category, m.Rule.Category) {
				file := ""
				if len(m.Files) > 0 {
					file = m.Files[0]
				}
				add("capability", "error", file, 0, fmt.Sprintf("denied capability %s (%s)", m.Rule.Name, m.Rule.Category))
				break
			}
		}
	}
	if gate.MaxHighRiskFunctions != nil && ctx.RiskReport != nil {
		count := 0
		for _, f := range ctx.RiskReport.Functions {
			if f.Risk > .7 {
				count++
			}
		}
		if count > *gate.MaxHighRiskFunctions {
			add("risk", "error", "", 0, fmt.Sprintf("high-risk functions %d exceed maximum %d", count, *gate.MaxHighRiskFunctions))
		}
	}
	// Coverage and cycle thresholds are retained for API evolution; the current
	// index/report inputs do not expose the data required to evaluate them.
	_ = gate.MinCoverage
	_ = gate.FailOnCycles
	sort.Slice(r.Findings, func(i, j int) bool {
		a, b := r.Findings[i], r.Findings[j]
		if a.RuleID != b.RuleID {
			return a.RuleID < b.RuleID
		}
		if a.File != b.File {
			return a.File < b.File
		}
		if a.StartLine != b.StartLine {
			return a.StartLine < b.StartLine
		}
		return a.ID < b.ID
	})
	if len(r.Findings) > 0 {
		r.Passed = false
	}
	r.Summary = fmt.Sprintf("%d policy finding(s)", len(r.Findings))
	return r, nil
}

func (r *Report) ToSARIF() *sarif.Log {
	log := sarif.NewLog()
	if r == nil {
		return log
	}
	seen := map[string]bool{}
	for _, f := range r.Findings {
		if !seen[f.RuleID] {
			log.AddRule(f.RuleID, f.RuleID)
			seen[f.RuleID] = true
		}
		log.AddResult(f.RuleID, sarif.MapSeverity(f.Severity), f.Message, f.File, f.StartLine, f.StartLine)
	}
	return log
}
