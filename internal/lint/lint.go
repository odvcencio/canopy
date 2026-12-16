// Package lint evaluates structural linting rules and tree-sitter query patterns against a parsed index.
package lint

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/odvcencio/gotreesitter"
	"github.com/odvcencio/gotreesitter/grammars"

	"m31labs.dev/canopy/internal/deps"
	"m31labs.dev/canopy/pkg/complexity"
	"m31labs.dev/canopy/pkg/coupling"
	"m31labs.dev/canopy/pkg/model"
	"m31labs.dev/canopy/pkg/xref"
)

const (
	defaultPatternParseTimeout = 2 * time.Second
	defaultPatternWorkers      = 4
)

var maxLinesRulePattern = regexp.MustCompile(`(?i)^\s*no\s+([a-z_]+)s?\s+longer\s+than\s+(\d+)\s+lines?\s*$`)
var noImportRulePattern = regexp.MustCompile(`(?i)^\s*no\s+import\s+(.+?)\s*$`)

type Rule struct {
	ID         string `json:"id"`
	Raw        string `json:"raw"`
	Type       string `json:"type"`
	Kind       string `json:"kind,omitempty"`
	KindLabel  string `json:"kind_label,omitempty"`
	MaxLines   int    `json:"max_lines,omitempty"`
	ImportPath string `json:"import_path,omitempty"`
}

type QueryPattern struct {
	ID       string `json:"id"`
	Path     string `json:"path"`
	Query    string `json:"query"`
	Message  string `json:"message,omitempty"`
	Language string `json:"language,omitempty"`
}

// PatternOptions configures execution of tree-sitter query patterns in
// EvaluatePatternsWithOptions.
type PatternOptions struct {
	Lang    string        // optional language filter (e.g. "go", "python")
	Timeout time.Duration // per-file parse timeout (default 2s)
	Workers int           // bounded worker count (default 4)
}

type Violation struct {
	RuleID    string `json:"rule_id"`
	File      string `json:"file"`
	Kind      string `json:"kind"`
	Name      string `json:"name"`
	StartLine int    `json:"start_line"`
	EndLine   int    `json:"end_line"`
	Span      int    `json:"span"`
	Message   string `json:"message"`
	Severity  string `json:"severity,omitempty"`
	Value     int    `json:"value,omitempty"`
}

// ThresholdRule expresses a simple metric > N threshold check.
type ThresholdRule struct {
	ID        string `json:"id"`
	Metric    string `json:"metric"`
	Threshold int    `json:"threshold"`
	Severity  string `json:"severity"`
	Message   string `json:"message"`
	Scope     string `json:"scope,omitempty"`
}

// DefaultRules is the built-in set of threshold-based lint rules.
var DefaultRules = []ThresholdRule{
	{ID: "complexity/cyclomatic", Metric: "cyclomatic", Threshold: 25, Severity: "warn", Message: "function too complex"},
	{ID: "complexity/cognitive", Metric: "cognitive", Threshold: 50, Severity: "warn", Message: "hard to reason about"},
	{ID: "complexity/lines", Metric: "lines", Threshold: 200, Severity: "warn", Message: "function too long"},
	{ID: "complexity/nesting", Metric: "nesting", Threshold: 5, Severity: "warn", Message: "deeply nested"},
	{ID: "complexity/params", Metric: "params", Threshold: 7, Severity: "warn", Message: "too many parameters"},
	{ID: "architecture/fan-in", Metric: "fan_in", Threshold: 30, Severity: "warn", Message: "chokepoint risk"},
	{ID: "architecture/fan-out", Metric: "fan_out", Threshold: 15, Severity: "warn", Message: "too many dependencies"},
}

// EvaluateThresholds checks every function in the index against the given threshold rules.
// It runs complexity analysis and xref graph building to gather per-function metrics,
// then compares each metric against each rule's threshold.
func EvaluateThresholds(idx *model.Index, rules []ThresholdRule) ([]Violation, error) {
	if idx == nil || len(rules) == 0 {
		return nil, nil
	}

	report, err := complexity.Analyze(idx, idx.Root, complexity.Options{})
	if err != nil {
		return nil, fmt.Errorf("complexity analysis: %w", err)
	}

	graph, err := xref.Build(idx)
	if err != nil {
		return nil, fmt.Errorf("xref build: %w", err)
	}
	complexity.EnrichWithXref(report, graph)

	violations := make([]Violation, 0, 32)
	for _, fn := range report.Functions {
		for _, rule := range rules {
			if rule.Scope != "" {
				fnPkg := filepath.ToSlash(filepath.Dir(fn.File))
				if !matchPkgGlob(rule.Scope, fnPkg) {
					continue
				}
			}
			value, ok := thresholdMetricValue(fn, rule.Metric)
			if !ok {
				continue
			}
			if value <= rule.Threshold {
				continue
			}
			violations = append(violations, Violation{
				RuleID:    rule.ID,
				File:      fn.File,
				Kind:      fn.Kind,
				Name:      fn.Name,
				StartLine: fn.StartLine,
				EndLine:   fn.EndLine,
				Span:      fn.Lines,
				Message:   fmt.Sprintf("%s (%s=%d, threshold=%d)", rule.Message, rule.Metric, value, rule.Threshold),
				Severity:  rule.Severity,
				Value:     value,
			})
		}
	}

	sortViolations(violations)
	return violations, nil
}

// thresholdMetricValue extracts the named metric from function metrics.
func thresholdMetricValue(fn complexity.FunctionMetrics, metric string) (int, bool) {
	switch metric {
	case "cyclomatic":
		return fn.Cyclomatic, true
	case "cognitive":
		return fn.Cognitive, true
	case "lines":
		return fn.Lines, true
	case "nesting":
		return fn.MaxNesting, true
	case "params":
		return fn.Parameters, true
	case "fan_in":
		return fn.FanIn, true
	case "fan_out":
		return fn.FanOut, true
	default:
		return 0, false
	}
}

// ParseThresholdOverride parses a string like "cyclomatic=35" and applies it
// to the given rules slice, modifying the matching rule's threshold in place.
func ParseThresholdOverride(override string, rules []ThresholdRule) error {
	parts := strings.SplitN(strings.TrimSpace(override), "=", 2)
	if len(parts) != 2 {
		return fmt.Errorf("invalid threshold override %q: expected metric=value", override)
	}
	metric := strings.TrimSpace(parts[0])
	valueStr := strings.TrimSpace(parts[1])

	value, err := strconv.Atoi(valueStr)
	if err != nil || value < 0 {
		return fmt.Errorf("invalid threshold value in %q: must be a non-negative integer", override)
	}

	found := false
	for i := range rules {
		if rules[i].Metric == metric {
			rules[i].Threshold = value
			found = true
			break
		}
	}
	if !found {
		return fmt.Errorf("unknown metric %q in threshold override (valid: cyclomatic, cognitive, lines, nesting, params, fan_in, fan_out)", metric)
	}
	return nil
}

func ParseRule(raw string) (Rule, error) {
	text := strings.TrimSpace(raw)
	if text == "" {
		return Rule{}, fmt.Errorf("rule cannot be empty")
	}

	matches := maxLinesRulePattern.FindStringSubmatch(text)
	if matches != nil {
		kind, kindLabel, err := normalizeRuleKind(matches[1])
		if err != nil {
			return Rule{}, err
		}

		maxLines, err := strconv.Atoi(matches[2])
		if err != nil || maxLines <= 0 {
			return Rule{}, fmt.Errorf("invalid max line count in rule %q", raw)
		}

		return Rule{
			ID:        fmt.Sprintf("max-lines:%s:%d", kind, maxLines),
			Raw:       text,
			Type:      "max_lines",
			Kind:      kind,
			KindLabel: kindLabel,
			MaxLines:  maxLines,
		}, nil
	}

	matches = noImportRulePattern.FindStringSubmatch(text)
	if matches != nil {
		importPath := strings.TrimSpace(matches[1])
		importPath = strings.Trim(importPath, `"'`)
		if importPath == "" {
			return Rule{}, fmt.Errorf("import path cannot be empty in rule %q", raw)
		}
		return Rule{
			ID:         fmt.Sprintf("no-import:%s", importPath),
			Raw:        text,
			Type:       "no_import",
			ImportPath: importPath,
		}, nil
	}
	return Rule{}, fmt.Errorf("unsupported rule %q", raw)
}

func normalizeRuleKind(kind string) (string, string, error) {
	switch strings.ToLower(strings.TrimSpace(kind)) {
	case "function", "func", "function_definition":
		return "function_definition", "function", nil
	case "method", "method_definition":
		return "method_definition", "method", nil
	case "type", "type_definition":
		return "type_definition", "type", nil
	case "symbol", "any", "all", "*":
		return "*", "symbol", nil
	default:
		return "", "", fmt.Errorf("unsupported rule target %q", kind)
	}
}

func LoadQueryPattern(path string) (QueryPattern, error) {
	cleaned := strings.TrimSpace(path)
	if cleaned == "" {
		return QueryPattern{}, fmt.Errorf("pattern path cannot be empty")
	}

	source, err := os.ReadFile(cleaned)
	if err != nil {
		return QueryPattern{}, err
	}

	queryText := strings.TrimSpace(string(source))
	if queryText == "" {
		return QueryPattern{}, fmt.Errorf("pattern %q is empty", cleaned)
	}

	id := "query-pattern:" + filepath.ToSlash(filepath.Clean(cleaned))
	message := ""
	language := ""
	for _, line := range strings.Split(queryText, "\n") {
		trimmed := strings.TrimSpace(line)
		if !strings.HasPrefix(trimmed, ";") {
			continue
		}
		meta := strings.TrimSpace(strings.TrimPrefix(trimmed, ";"))
		switch {
		case strings.HasPrefix(strings.ToLower(meta), "id:"):
			value := strings.TrimSpace(meta[len("id:"):])
			if value != "" {
				id = value
			}
		case strings.HasPrefix(strings.ToLower(meta), "message:"):
			value := strings.TrimSpace(meta[len("message:"):])
			if value != "" {
				message = value
			}
		case strings.HasPrefix(strings.ToLower(meta), "lang:"):
			value := strings.TrimSpace(meta[len("lang:"):])
			if value != "" {
				language = value
			}
		case strings.HasPrefix(strings.ToLower(meta), "language:"):
			value := strings.TrimSpace(meta[len("language:"):])
			if value != "" {
				language = value
			}
		}
	}

	return QueryPattern{
		ID:       id,
		Path:     filepath.ToSlash(filepath.Clean(cleaned)),
		Query:    queryText,
		Message:  message,
		Language: language,
	}, nil
}

func Evaluate(idx *model.Index, rules []Rule) []Violation {
	if idx == nil || len(rules) == 0 {
		return nil
	}

	violations := make([]Violation, 0, 16)
	for _, rule := range rules {
		switch rule.Type {
		case "max_lines":
			for _, file := range idx.Files {
				for _, symbol := range file.Symbols {
					span := symbolSpan(symbol)
					if rule.Kind != "*" && symbol.Kind != rule.Kind {
						continue
					}
					if span <= rule.MaxLines {
						continue
					}

					violations = append(violations, Violation{
						RuleID:    rule.ID,
						File:      symbol.File,
						Kind:      symbol.Kind,
						Name:      symbol.Name,
						StartLine: symbol.StartLine,
						EndLine:   symbol.EndLine,
						Span:      span,
						Message:   fmt.Sprintf("%s %q spans %d lines (max %d)", rule.KindLabel, symbol.Name, span, rule.MaxLines),
					})
				}
			}
		case "no_import":
			for _, file := range idx.Files {
				for _, imp := range file.Imports {
					if strings.TrimSpace(imp) != rule.ImportPath {
						continue
					}
					violations = append(violations, Violation{
						RuleID:  rule.ID,
						File:    file.Path,
						Kind:    "import",
						Name:    imp,
						Message: fmt.Sprintf("import %q is forbidden by rule", imp),
					})
				}
			}
		}
	}

	sortViolations(violations)

	return violations
}

func EvaluatePatterns(idx *model.Index, patterns []QueryPattern) ([]Violation, error) {
	return EvaluatePatternsWithOptions(idx, patterns, PatternOptions{})
}

// EvaluatePatternsWithOptions evaluates tree-sitter query patterns across
// indexed files with optional language filtering, bounded worker parallelism,
// and per-file parse timeouts.
func EvaluatePatternsWithOptions(idx *model.Index, patterns []QueryPattern, opts PatternOptions) ([]Violation, error) {
	if idx == nil || len(patterns) == 0 {
		return nil, nil
	}

	langFilter := ""
	if trimmed := strings.TrimSpace(opts.Lang); trimmed != "" {
		entry := grammars.DetectLanguageByName(trimmed)
		if entry == nil {
			return nil, fmt.Errorf("unknown language %q", trimmed)
		}
		langFilter = entry.Name
	}

	timeout := opts.Timeout
	if timeout <= 0 {
		timeout = defaultPatternParseTimeout
	}
	timeoutMicros := uint64(timeout / time.Microsecond)
	if timeoutMicros == 0 {
		timeoutMicros = 1
	}

	entriesByLanguage := map[string]grammars.LangEntry{}
	for _, entry := range grammars.AllLanguages() {
		if strings.TrimSpace(entry.Name) == "" || entry.Language == nil {
			continue
		}
		entriesByLanguage[entry.Name] = entry
	}

	// Normalize optional per-pattern language metadata.
	patternLangs := make([]string, len(patterns))
	for i, p := range patterns {
		if l := strings.TrimSpace(p.Language); l != "" {
			if entry := grammars.DetectLanguageByName(l); entry != nil {
				patternLangs[i] = entry.Name
			} else {
				patternLangs[i] = strings.ToLower(l)
			}
		}
	}

	type compiledPattern struct {
		pattern QueryPattern
		query   *gotreesitter.Query
	}
	langByName := map[string]*gotreesitter.Language{}
	compiledByLang := map[string][]compiledPattern{}
	compiledChecked := map[string]bool{}

	type fileJob struct {
		file     model.FileSummary
		entry    grammars.LangEntry
		lang     *gotreesitter.Language
		patterns []compiledPattern
	}
	jobs := make([]fileJob, 0, len(idx.Files))
	for _, file := range idx.Files {
		if langFilter != "" && file.Language != langFilter {
			continue
		}
		entry, ok := entriesByLanguage[file.Language]
		if !ok {
			continue
		}
		if !compiledChecked[file.Language] {
			compiledChecked[file.Language] = true
			lang := entry.Language()
			if lang != nil {
				langByName[file.Language] = lang
				var list []compiledPattern
				for i, pattern := range patterns {
					if patternLangs[i] != "" && patternLangs[i] != file.Language {
						continue
					}
					q, qErr := gotreesitter.NewQuery(pattern.Query, lang)
					if qErr != nil {
						// Only silently skip unscoped patterns; an explicit
						// per-pattern or caller-selected language means the
						// user expects this query to run, so surface the error.
						if patternLangs[i] != "" || langFilter != "" {
							return nil, fmt.Errorf("compile lint pattern %q for %s: %w", pattern.ID, file.Language, qErr)
						}
						continue
					}
					list = append(list, compiledPattern{pattern: pattern, query: q})
				}
				compiledByLang[file.Language] = list
			}
		}
		compiled := compiledByLang[file.Language]
		if len(compiled) == 0 {
			continue
		}
		jobs = append(jobs, fileJob{
			file:     file,
			entry:    entry,
			lang:     langByName[file.Language],
			patterns: compiled,
		})
	}
	if len(jobs) == 0 {
		return nil, nil
	}

	workerCount := opts.Workers
	if workerCount <= 0 {
		workerCount = defaultPatternWorkers
	}
	workerCount = min(workerCount, runtime.GOMAXPROCS(0), len(jobs))
	if workerCount < 1 {
		workerCount = 1
	}

	perFileViolations := make([][]Violation, len(jobs))
	perFileErr := make([]error, len(jobs))

	jobCh := make(chan int, workerCount*2)
	var wg sync.WaitGroup
	for range workerCount {
		wg.Add(1)
		go func() {
			defer wg.Done()
			parsers := map[string]*gotreesitter.Parser{}
			for i := range jobCh {
				job := jobs[i]
				sourcePath := filepath.Join(idx.Root, filepath.FromSlash(job.file.Path))
				source, err := os.ReadFile(sourcePath)
				if err != nil {
					perFileErr[i] = err
					continue
				}

				parser, ok := parsers[job.file.Language]
				if !ok {
					parser = gotreesitter.NewParser(job.lang)
					parser.SetTimeoutMicros(timeoutMicros)
					parsers[job.file.Language] = parser
				}

				var tree *gotreesitter.Tree
				var parseErr error
				if job.entry.TokenSourceFactory != nil {
					tokenSource := job.entry.TokenSourceFactory(source, job.lang)
					if tokenSource != nil {
						tree, parseErr = parser.ParseWithTokenSource(source, tokenSource)
					}
				}
				if tree == nil && parseErr == nil {
					tree, parseErr = parser.Parse(source)
				}
				if parseErr != nil || tree == nil {
					continue
				}
				if tree.ParseStoppedEarly() || tree.RootNode() == nil {
					tree.Release()
					continue
				}

				var local []Violation
				for _, cp := range job.patterns {
					matches := cp.query.Execute(tree)
					for _, match := range matches {
						captureName, node := pickViolationCapture(match.Captures)
						if node == nil {
							continue
						}

						startLine := int(node.StartPoint().Row) + 1
						endLine := int(node.EndPoint().Row) + 1
						if endLine < startLine {
							endLine = startLine
						}
						span := endLine - startLine + 1
						if span < 1 {
							span = 1
						}

						message := cp.pattern.Message
						if strings.TrimSpace(message) == "" {
							message = fmt.Sprintf("query pattern %q matched", cp.pattern.Path)
						}
						if captureName != "" {
							message = message + " (@" + captureName + ")"
						}

						local = append(local, Violation{
							RuleID:    cp.pattern.ID,
							File:      job.file.Path,
							Kind:      "query_pattern",
							Name:      compactPatternText(node.Text(source)),
							StartLine: startLine,
							EndLine:   endLine,
							Span:      span,
							Message:   message,
						})
					}
				}
				tree.Release()
				perFileViolations[i] = local
			}
		}()
	}

	for i := range jobs {
		jobCh <- i
	}
	close(jobCh)
	wg.Wait()

	for _, err := range perFileErr {
		if err != nil {
			return nil, err
		}
	}

	violations := make([]Violation, 0, 32)
	for _, list := range perFileViolations {
		violations = append(violations, list...)
	}

	sortViolations(violations)
	return violations, nil
}

func symbolSpan(symbol model.Symbol) int {
	if symbol.StartLine <= 0 || symbol.EndLine < symbol.StartLine {
		return 0
	}
	return symbol.EndLine - symbol.StartLine + 1
}

func pickViolationCapture(captures []gotreesitter.QueryCapture) (string, *gotreesitter.Node) {
	if len(captures) == 0 {
		return "", nil
	}
	for _, capture := range captures {
		if capture.Node == nil {
			continue
		}
		if capture.Name == "violation" {
			return capture.Name, capture.Node
		}
	}
	for _, capture := range captures {
		if capture.Node == nil {
			continue
		}
		return capture.Name, capture.Node
	}
	return "", nil
}

func compactPatternText(text string) string {
	trimmed := strings.Join(strings.Fields(strings.TrimSpace(text)), " ")
	const maxLen = 120
	if len(trimmed) <= maxLen {
		return trimmed
	}
	return trimmed[:maxLen] + "..."
}

// EvaluatePackageRules checks package-level metrics against the given rules.
// It supports exported_symbols, import_depth, no_import_cycles, instability,
// distance, and lcom metrics. The optional couplingReport provides coupling
// analysis results for instability/distance/lcom checks.
func EvaluatePackageRules(idx *model.Index, rules []PackageRule, depsEdges []deps.Edge, couplingReport *coupling.Report) ([]Violation, error) {
	if idx == nil || len(rules) == 0 {
		return nil, nil
	}

	violations := make([]Violation, 0, 16)

	for _, rule := range rules {
		switch rule.Metric {
		case "exported_symbols":
			pkgFiles := groupByPackage(idx)
			for pkg, files := range pkgFiles {
				if rule.Scope != "" && !matchPkgGlob(rule.Scope, pkg) {
					continue
				}
				count := countExportedSymbols(files)
				if count > rule.Threshold {
					violations = append(violations, Violation{
						RuleID:   "package/" + rule.Metric,
						File:     pkg,
						Kind:     "package",
						Name:     pkg,
						Message:  fmt.Sprintf("%s (%s=%d, threshold=%d)", rule.Message, rule.Metric, count, rule.Threshold),
						Severity: rule.Severity,
						Value:    count,
					})
				}
			}

		case "import_depth":
			depths := computeImportDepths(depsEdges)
			for pkg, depth := range depths {
				if rule.Scope != "" && !matchPkgGlob(rule.Scope, pkg) {
					continue
				}
				if depth > rule.Threshold {
					violations = append(violations, Violation{
						RuleID:   "package/" + rule.Metric,
						File:     pkg,
						Kind:     "package",
						Name:     pkg,
						Message:  fmt.Sprintf("%s (%s=%d, threshold=%d)", rule.Message, rule.Metric, depth, rule.Threshold),
						Severity: rule.Severity,
						Value:    depth,
					})
				}
			}

		case "no_import_cycles":
			graph := deps.GraphFromEdges(depsEdges)
			cycles := deps.DetectCycles(graph)
			for _, cycle := range cycles {
				// Use the first node in the cycle path as the representative package.
				pkg := ""
				if len(cycle.Path) > 0 {
					pkg = cycle.Path[0]
				}
				if rule.Scope != "" && !matchPkgGlob(rule.Scope, pkg) {
					continue
				}
				violations = append(violations, Violation{
					RuleID:   "package/" + rule.Metric,
					File:     pkg,
					Kind:     "package",
					Name:     pkg,
					Message:  fmt.Sprintf("%s: %s", rule.Message, strings.Join(cycle.Path, " -> ")),
					Severity: rule.Severity,
				})
			}

		case "instability":
			if couplingReport != nil {
				for _, pm := range couplingReport.Packages {
					if rule.Scope != "" && !matchPkgGlob(rule.Scope, pm.Package) {
						continue
					}
					// Compare instability * 100 against threshold to allow integer thresholds.
					val := int(pm.Instability * 100)
					if val > rule.Threshold {
						violations = append(violations, Violation{
							RuleID:   "package/" + rule.Metric,
							File:     pm.Package,
							Kind:     "package",
							Name:     pm.Package,
							Message:  fmt.Sprintf("%s (instability=%.2f, threshold=%.2f)", rule.Message, pm.Instability, float64(rule.Threshold)/100),
							Severity: rule.Severity,
							Value:    val,
						})
					}
				}
			}

		case "distance":
			if couplingReport != nil {
				for _, pm := range couplingReport.Packages {
					if rule.Scope != "" && !matchPkgGlob(rule.Scope, pm.Package) {
						continue
					}
					val := int(pm.Distance * 100)
					if val > rule.Threshold {
						violations = append(violations, Violation{
							RuleID:   "package/" + rule.Metric,
							File:     pm.Package,
							Kind:     "package",
							Name:     pm.Package,
							Message:  fmt.Sprintf("%s (distance=%.2f, threshold=%.2f)", rule.Message, pm.Distance, float64(rule.Threshold)/100),
							Severity: rule.Severity,
							Value:    val,
						})
					}
				}
			}

		case "lcom":
			if couplingReport != nil {
				for _, pm := range couplingReport.Packages {
					if rule.Scope != "" && !matchPkgGlob(rule.Scope, pm.Package) {
						continue
					}
					if pm.LCOM > rule.Threshold {
						violations = append(violations, Violation{
							RuleID:   "package/" + rule.Metric,
							File:     pm.Package,
							Kind:     "package",
							Name:     pm.Package,
							Message:  fmt.Sprintf("%s (lcom=%d, threshold=%d)", rule.Message, pm.LCOM, rule.Threshold),
							Severity: rule.Severity,
							Value:    pm.LCOM,
						})
					}
				}
			}
		}
	}

	sortViolations(violations)
	return violations, nil
}

// groupByPackage groups files by their directory (package path).
func groupByPackage(idx *model.Index) map[string][]model.FileSummary {
	result := make(map[string][]model.FileSummary)
	for _, file := range idx.Files {
		pkg := filepath.ToSlash(filepath.Dir(file.Path))
		result[pkg] = append(result[pkg], file)
	}
	return result
}

// countExportedSymbols counts symbols with exported names (uppercase first letter).
func countExportedSymbols(files []model.FileSummary) int {
	count := 0
	for _, file := range files {
		for _, sym := range file.Symbols {
			if isExported(sym.Name) {
				count++
			}
		}
	}
	return count
}

// isExported returns true if the name starts with an uppercase letter (Go convention).
func isExported(name string) bool {
	r, _ := utf8.DecodeRuneInString(name)
	return r != utf8.RuneError && unicode.IsUpper(r)
}

// matchPkgGlob matches a package path against a glob pattern.
// Supports exact match, "prefix/*" (matches anything under prefix/), and "*"/"**" (matches all).
func matchPkgGlob(pattern, pkg string) bool {
	if pattern == "" {
		return false
	}
	if pattern == "*" || pattern == "**" {
		return true
	}
	if strings.HasSuffix(pattern, "/*") {
		prefix := pattern[:len(pattern)-1] // keep trailing slash: "pkg/"
		return strings.HasPrefix(pkg, prefix)
	}
	return pattern == pkg
}

// computeImportDepths computes the longest import chain depth for each package
// using BFS from root nodes (nodes with no incoming internal edges).
func computeImportDepths(edges []deps.Edge) map[string]int {
	// Build adjacency and track incoming edges (internal only).
	outgoing := make(map[string][]string)
	incoming := make(map[string]int)
	allNodes := make(map[string]bool)

	for _, edge := range edges {
		if !edge.Internal {
			continue
		}
		allNodes[edge.From] = true
		allNodes[edge.To] = true
		outgoing[edge.From] = append(outgoing[edge.From], edge.To)
		incoming[edge.To]++
	}
	// Ensure nodes with no incoming edges are tracked.
	for node := range allNodes {
		if _, ok := incoming[node]; !ok {
			incoming[node] = 0
		}
	}

	// BFS from root nodes (no incoming edges).
	depths := make(map[string]int)
	type queueItem struct {
		node  string
		depth int
	}
	queue := make([]queueItem, 0, len(allNodes))
	for node := range allNodes {
		if incoming[node] == 0 {
			queue = append(queue, queueItem{node: node, depth: 0})
			depths[node] = 0
		}
	}

	for len(queue) > 0 {
		current := queue[0]
		queue = queue[1:]

		for _, next := range outgoing[current.node] {
			newDepth := current.depth + 1
			if existing, ok := depths[next]; !ok || newDepth > existing {
				depths[next] = newDepth
				queue = append(queue, queueItem{node: next, depth: newDepth})
			}
		}
	}

	return depths
}

func sortViolations(violations []Violation) {
	sort.Slice(violations, func(i, j int) bool {
		if violations[i].File == violations[j].File {
			if violations[i].StartLine == violations[j].StartLine {
				if violations[i].RuleID == violations[j].RuleID {
					return violations[i].Name < violations[j].Name
				}
				return violations[i].RuleID < violations[j].RuleID
			}
			return violations[i].StartLine < violations[j].StartLine
		}
		return violations[i].File < violations[j].File
	})
}
