// Package complexity provides AST-based complexity analysis for functions across 206 languages using gotreesitter.
package complexity

import (
	"fmt"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/odvcencio/gotreesitter"
	"github.com/odvcencio/gotreesitter/grammars"
	"m31labs.dev/canopy/pkg/model"
	"m31labs.dev/canopy/pkg/xref"
)

const (
	defaultFunctionParseTimeout = 2 * time.Second
	defaultComplexityWorkers    = 4
)

// FunctionMetrics holds all computed complexity metrics for a single function or method.
type FunctionMetrics struct {
	File       string `json:"file"`
	Name       string `json:"name"`
	Kind       string `json:"kind"`
	Language   string `json:"language"`
	StartLine  int    `json:"start_line"`
	EndLine    int    `json:"end_line"`
	Lines      int    `json:"lines"`
	Cyclomatic int    `json:"cyclomatic"`
	Cognitive  int    `json:"cognitive"`
	MaxNesting int    `json:"max_nesting"`
	Parameters int    `json:"parameters"`
	FanIn      int    `json:"fan_in"`
	FanOut     int    `json:"fan_out"`
	Returns    int    `json:"returns"`
	BoolDepth  int    `json:"bool_depth"`

	LOC             LOCMetrics             `json:"loc"`
	Halstead        HalsteadMetrics        `json:"halstead"`
	Maintainability MaintainabilityMetrics `json:"maintainability"`
}

// Summary holds aggregate statistics across all analyzed functions.
type Summary struct {
	Count         int     `json:"count"`
	AvgCyclomatic float64 `json:"avg_cyclomatic"`
	MaxCyclomatic int     `json:"max_cyclomatic"`
	P90Cyclomatic int     `json:"p90_cyclomatic"`
	AvgCognitive  float64 `json:"avg_cognitive"`
	MaxCognitive  int     `json:"max_cognitive"`
	AvgLines      float64 `json:"avg_lines"`
	MaxLines      int     `json:"max_lines"`
	AvgMaxNesting float64 `json:"avg_max_nesting"`

	AvgVolume          float64 `json:"avg_volume"`
	AvgMaintainability float64 `json:"avg_maintainability"`
	MinMaintainability float64 `json:"min_maintainability"`
}

// Report contains the full complexity analysis result.
type Report struct {
	Functions []FunctionMetrics `json:"functions"`
	Summary   Summary           `json:"summary"`
}

// Options controls filtering, sorting, and limiting of the analysis output.
type Options struct {
	MinCyclomatic int
	Sort          string // "cyclomatic", "cognitive", "lines", "nesting"
	Top           int
}

// Analyze computes complexity metrics for every function/method in the index.
func Analyze(idx *model.Index, root string, opts Options) (*Report, error) {
	if idx == nil {
		return &Report{}, nil
	}

	functions := make([]FunctionMetrics, 0, 128)
	fileResults := make([][]FunctionMetrics, len(idx.Files))
	workerCount := min(defaultComplexityWorkers, runtime.GOMAXPROCS(0), len(idx.Files))
	if workerCount < 1 {
		workerCount = 1
	}
	jobs := make(chan int, workerCount)
	var workers sync.WaitGroup
	for range workerCount {
		workers.Add(1)
		go func() {
			defer workers.Done()
			// Keep parsers worker-local because parser state is mutable.
			parserCache := map[*gotreesitter.Language]*gotreesitter.Parser{}
			for fileIndex := range jobs {
				fileResults[fileIndex] = analyzeFile(idx.Files[fileIndex], root, opts, parserCache)
			}
		}()
	}
	for fileIndex := range idx.Files {
		jobs <- fileIndex
	}
	close(jobs)
	workers.Wait()
	for _, fileFunctions := range fileResults {
		functions = append(functions, fileFunctions...)
	}

	// Summary statistics are computed over the full analyzed function set
	// before MinCyclomatic/Top filtering, so averages and percentiles
	// describe the whole codebase rather than the visible slice.
	summary := computeSummary(functions)

	if opts.MinCyclomatic > 0 {
		filtered := make([]FunctionMetrics, 0, len(functions))
		for _, fn := range functions {
			if fn.Cyclomatic >= opts.MinCyclomatic {
				filtered = append(filtered, fn)
			}
		}
		functions = filtered
	}

	sortFunctions(functions, opts.Sort)

	if opts.Top > 0 && opts.Top < len(functions) {
		functions = functions[:opts.Top]
	}

	return &Report{
		Functions: functions,
		Summary:   summary,
	}, nil
}

func analyzeFile(file model.FileSummary, root string, opts Options, parserCache map[*gotreesitter.Language]*gotreesitter.Parser) []FunctionMetrics {
	return analyzeFileWithTimeout(file, root, opts, parserCache, defaultFunctionParseTimeout)
}

func analyzeFileWithTimeout(file model.FileSummary, root string, opts Options, parserCache map[*gotreesitter.Language]*gotreesitter.Parser, parseTimeout time.Duration) []FunctionMetrics {
	entry := grammars.DetectLanguage(file.Path)
	if entry == nil {
		return nil
	}
	hasCallable := false
	for _, sym := range file.Symbols {
		if isCallableSymbol(sym.Kind) {
			hasCallable = true
			break
		}
	}
	if !hasCallable {
		return nil
	}

	absPath := file.Path
	if !filepath.IsAbs(absPath) && root != "" {
		absPath = filepath.Join(root, absPath)
	}
	source, err := os.ReadFile(absPath)
	if err != nil {
		return nil
	}
	lineOffsets := buildLineOffsets(source)

	lang := entry.Language()
	parser, ok := parserCache[lang]
	if !ok {
		parser = gotreesitter.NewParser(lang)
		parserCache[lang] = parser
	}
	timeoutMicros := uint64(0)
	if parseTimeout > 0 {
		timeoutMicros = uint64(parseTimeout / time.Microsecond)
		if timeoutMicros == 0 {
			timeoutMicros = 1
		}
	}
	parser.SetTimeoutMicros(timeoutMicros)

	tree, parseErr := parseWholeFile(parser, entry, lang, source)
	if parseErr != nil || tree == nil {
		return nil
	}
	defer tree.Release()
	if tree.ParseStoppedEarly() {
		return nil
	}
	rootNode := tree.RootNode()
	if rootNode == nil {
		return nil
	}

	nodeCache := make(map[*gotreesitter.Node]functionAnalysis)
	functions := make([]FunctionMetrics, 0, len(file.Symbols))
	for _, sym := range file.Symbols {
		if !isCallableSymbol(sym.Kind) {
			continue
		}
		body := extractBodyWithOffsets(source, lineOffsets, sym.StartLine, sym.EndLine)
		if len(body) == 0 {
			continue
		}

		fnNode := findCallableNode(rootNode, lang, sym.StartLine, sym.EndLine, sym.Name, source)
		if fnNode == nil {
			continue
		}

		analysis, cached := nodeCache[fnNode]
		if !cached {
			analysis = analyzeFunctionNode(fnNode, lang, source, sym.Signature)
			nodeCache[fnNode] = analysis
		}
		if !analysis.valid {
			continue
		}

		mi := maintainability(
			analysis.halstead.Volume,
			analysis.cyclomatic,
			analysis.loc.SLOC,
			commentPercent(analysis.loc),
		)
		metrics := FunctionMetrics{
			File:       file.Path,
			Name:       sym.Name,
			Kind:       sym.Kind,
			Language:   entry.Name,
			StartLine:  sym.StartLine,
			EndLine:    sym.EndLine,
			Lines:      countNonBlankLines(body),
			Cyclomatic: analysis.cyclomatic,
			Cognitive:  analysis.cognitive,
			MaxNesting: analysis.maxNesting,
			Parameters: analysis.parameters,
			Returns:    analysis.returns,
			BoolDepth:  analysis.boolDepth,

			LOC:             analysis.loc,
			Halstead:        analysis.halstead,
			Maintainability: mi,
		}
		// MinCyclomatic filtering is deferred to Analyze so the summary can
		// be computed over the full analyzed set before filtering.
		functions = append(functions, metrics)
	}
	return functions
}

type functionAnalysis struct {
	cyclomatic int
	cognitive  int
	maxNesting int
	parameters int
	returns    int
	boolDepth  int
	loc        LOCMetrics
	halstead   HalsteadMetrics
	valid      bool
}

func parseWholeFile(parser *gotreesitter.Parser, entry *grammars.LangEntry, lang *gotreesitter.Language, source []byte) (*gotreesitter.Tree, error) {
	if entry.TokenSourceFactory != nil {
		ts := entry.TokenSourceFactory(source, lang)
		if ts != nil {
			return parser.ParseWithTokenSource(source, ts)
		}
	}
	return parser.Parse(source)
}

func analyzeFunctionNode(fnNode *gotreesitter.Node, lang *gotreesitter.Language, source []byte, fallbackSig string) functionAnalysis {
	if fnNode == nil {
		return functionAnalysis{}
	}
	cyc, cog, maxNest, rets, boolDep := computeComplexity(fnNode, lang, source)
	loc, hal := analyzeSourceMetrics(fnNode, lang, source)
	params := countParametersFromAST(fnNode, lang, source, fallbackSig)
	return functionAnalysis{
		cyclomatic: cyc,
		cognitive:  cog,
		maxNesting: maxNest,
		parameters: params,
		returns:    rets,
		boolDepth:  boolDep,
		loc:        loc,
		halstead:   hal,
		valid:      true,
	}
}

func isCallableASTNode(nodeType string) bool {
	switch nodeType {
	case "function_declaration",
		"function_definition",
		"function_item",
		"function_expression",
		"arrow_function",
		"func_literal",
		"method_declaration",
		"method_definition",
		"method",
		"singleton_method",
		"constructor_declaration",
		"constructor_definition",
		"lambda_expression",
		"lambda",
		"closure",
		"anonymous_function",
		"anonymous_method",
		"closure_expression",
		"function_definition_item",
		"init_declaration",
		"secondary_constructor":
		return true
	default:
		return false
	}
}

func isWrapperASTNode(nodeType string) bool {
	switch nodeType {
	case "decorated_definition",
		"export_statement",
		"ambient_declaration",
		"lexical_declaration",
		"variable_declaration",
		"variable_declarator",
		"assignment",
		"assignment_expression",
		"pair",
		"field_definition",
		"public_field_definition":
		return true
	default:
		return false
	}
}

// findCallableNode locates the AST node inside a whole-file parse tree that
// corresponds to a symbol spanning 1-based inclusive lines [startLine..endLine].
func findCallableNode(root *gotreesitter.Node, lang *gotreesitter.Language, startLine, endLine int, symName string, source []byte) *gotreesitter.Node {
	if root == nil || startLine < 1 || endLine < startLine {
		return nil
	}
	targetStart := uint32(startLine - 1)
	targetEnd := uint32(endLine - 1)

	var best *gotreesitter.Node
	bestTier := 99
	var bestRowSpan uint32 = ^uint32(0)
	var bestByteSpan uint32 = ^uint32(0)
	bestNameMatch := false

	var walk func(n *gotreesitter.Node)
	walk = func(n *gotreesitter.Node) {
		if n == nil || !n.IsNamed() {
			return
		}
		nStart := n.StartPoint().Row
		nEnd := n.EndPoint().Row
		// Prune subtrees that cannot overlap [targetStart, targetEnd].
		if nEnd < targetStart || nStart > targetEnd {
			return
		}

		nodeType := n.Type(lang)
		callable := isCallableASTNode(nodeType)
		tier := 99
		switch {
		case callable && nStart == targetStart && nEnd == targetEnd:
			tier = 1
		case callable && ((nStart == targetStart && nEnd >= targetEnd) || (nStart <= targetStart && nEnd == targetEnd)):
			tier = 2
		case callable && nStart <= targetStart && nEnd >= targetEnd:
			tier = 3
		case isWrapperASTNode(nodeType) && nStart == targetStart && nEnd == targetEnd:
			tier = 4
		case n != root && nStart == targetStart && nEnd == targetEnd:
			tier = 5
		}

		if tier < 99 {
			rowSpan := nEnd - nStart
			byteSpan := n.EndByte() - n.StartByte()
			nameMatch := symName != "" && nodeHasName(n, lang, source, symName)
			better := false
			if tier < bestTier {
				better = true
			} else if tier == bestTier {
				if nameMatch != bestNameMatch {
					better = nameMatch
				} else if rowSpan != bestRowSpan {
					better = rowSpan < bestRowSpan
				} else if byteSpan < bestByteSpan {
					better = true
				}
			}
			if better {
				best = n
				bestTier = tier
				bestRowSpan = rowSpan
				bestByteSpan = byteSpan
				bestNameMatch = nameMatch
			}
		}

		for i := 0; i < n.NamedChildCount(); i++ {
			walk(n.NamedChild(i))
		}
	}

	walk(root)
	if best == nil {
		return nil
	}
	// If we landed on a wrapper node (e.g. decorated_definition, export_statement,
	// const fn = () => ...), unwrap to the inner callable AST node when present.
	if !isCallableASTNode(best.Type(lang)) {
		if inner := findDirectOrNestedCallable(best, lang); inner != nil {
			return inner
		}
	}
	return best
}

func nodeHasName(n *gotreesitter.Node, lang *gotreesitter.Language, source []byte, want string) bool {
	if n == nil || want == "" {
		return false
	}
	if nameNode := n.ChildByFieldName("name", lang); nameNode != nil {
		if strings.TrimSpace(nameNode.Text(source)) == want {
			return true
		}
	}
	if decl := n.ChildByFieldName("declarator", lang); decl != nil {
		if nodeHasName(decl, lang, source, want) {
			return true
		}
	}
	for i := 0; i < n.NamedChildCount(); i++ {
		c := n.NamedChild(i)
		switch c.Type(lang) {
		case "identifier", "field_identifier", "property_identifier", "simple_identifier", "name":
			if strings.TrimSpace(c.Text(source)) == want {
				return true
			}
		}
	}
	return false
}

func findDirectOrNestedCallable(n *gotreesitter.Node, lang *gotreesitter.Language) *gotreesitter.Node {
	if n == nil {
		return nil
	}
	for i := 0; i < n.NamedChildCount(); i++ {
		c := n.NamedChild(i)
		t := c.Type(lang)
		if isCallableASTNode(t) {
			return c
		}
		if isWrapperASTNode(t) {
			if inner := findDirectOrNestedCallable(c, lang); inner != nil {
				return inner
			}
		}
	}
	return nil
}

// EnrichWithXref populates fan-in and fan-out metrics by matching functions against xref definitions.
func EnrichWithXref(report *Report, graph xref.Graph) {
	if report == nil || len(report.Functions) == 0 {
		return
	}

	// Build a lookup from (file, name, startLine) to definition ID.
	defLookup := map[string]string{}
	for _, def := range graph.Definitions {
		key := fmt.Sprintf("%s\x00%s\x00%d", def.File, def.Name, def.StartLine)
		defLookup[key] = def.ID
	}

	for i := range report.Functions {
		fn := &report.Functions[i]
		key := fmt.Sprintf("%s\x00%s\x00%d", fn.File, fn.Name, fn.StartLine)
		defID, ok := defLookup[key]
		if !ok {
			continue
		}
		fn.FanIn = graph.IncomingCount(defID)
		fn.FanOut = graph.OutgoingCount(defID)
	}
}

// extractBody returns the source bytes between startLine and endLine
// (1-indexed, inclusive). The returned slice shares the source backing array,
// so callers must not retain it beyond the lifetime of source.
func extractBody(source []byte, startLine, endLine int) []byte {
	return extractBodyWithOffsets(source, buildLineOffsets(source), startLine, endLine)
}

func buildLineOffsets(source []byte) []int {
	offsets := make([]int, 1, 64)
	for i, b := range source {
		if b == '\n' && i+1 < len(source) {
			offsets = append(offsets, i+1)
		}
	}
	return offsets
}

func extractBodyWithOffsets(source []byte, offsets []int, startLine, endLine int) []byte {
	if len(source) == 0 || startLine > endLine || endLine < 1 || startLine > len(offsets) {
		return nil
	}
	if startLine < 1 {
		startLine = 1
	}
	start := offsets[startLine-1]
	end := len(source)
	if endLine < len(offsets) {
		end = offsets[endLine]
	}
	if start >= end {
		return nil
	}
	return source[start:end]
}

// countNonBlankLines counts lines that contain at least one non-whitespace character.
// Uses byte scanning to avoid allocating a []string from Split.
func countNonBlankLines(body []byte) int {
	count := 0
	hasNonSpace := false
	for _, b := range body {
		switch b {
		case '\n':
			if hasNonSpace {
				count++
			}
			hasNonSpace = false
		case ' ', '\t', '\r':
			// whitespace, skip
		default:
			hasNonSpace = true
		}
	}
	// Count final line if it has content and no trailing newline.
	if hasNonSpace {
		count++
	}
	return count
}

// countParametersFromAST counts declared parameters by inspecting the AST
// parameter list node of a function/method declaration rather than scanning
// commas in a truncated signature string.
func countParametersFromAST(fnNode *gotreesitter.Node, lang *gotreesitter.Language, source []byte, fallbackSig string) int {
	if fnNode == nil || lang == nil {
		return countParameters(fallbackSig)
	}

	paramList := findParameterListNode(fnNode, lang)
	if paramList != nil {
		return countParamsInList(paramList, lang, source)
	}

	// Single-identifier JS/TS arrow function: x => x + 1
	if single := fnNode.ChildByFieldName("parameter", lang); single != nil {
		return 1
	}

	// Swift and similar grammars place parameter nodes directly on the function node.
	directParams := 0
	for i := 0; i < fnNode.NamedChildCount(); i++ {
		if fnNode.NamedChild(i).Type(lang) == "parameter" {
			directParams++
		}
	}
	if directParams > 0 {
		return directParams
	}

	// If fnNode is a recognized callable AST node whose grammar omits empty
	// parameter lists (e.g. Ruby `def foo`), 0 parameters is accurate.
	if isCallableASTNode(fnNode.Type(lang)) {
		return 0
	}
	return countParameters(fallbackSig)
}

func findParameterListNode(fnNode *gotreesitter.Node, lang *gotreesitter.Language) *gotreesitter.Node {
	if fnNode == nil {
		return nil
	}
	// Field "parameters" unambiguously selects the parameter list in Go
	// (ignoring both `receiver` and multi-return `result`), Python, JS/TS,
	// Java, C#, Rust, Ruby, PHP, Scala, etc.
	if params := fnNode.ChildByFieldName("parameters", lang); params != nil {
		return params
	}
	// C / C++ wrap parameters under declarator -> function_declarator -> parameters.
	if decl := fnNode.ChildByFieldName("declarator", lang); decl != nil {
		if params := findDeclaratorParams(decl, lang); params != nil {
			return params
		}
	}
	// Grammars without a "parameters" field (e.g. Kotlin function_value_parameters).
	for i := 0; i < fnNode.NamedChildCount(); i++ {
		child := fnNode.NamedChild(i)
		switch child.Type(lang) {
		case "formal_parameters",
			"function_value_parameters",
			"method_parameters",
			"lambda_parameters",
			"closure_parameters",
			"parameters":
			return child
		}
	}
	return nil
}

func findDeclaratorParams(decl *gotreesitter.Node, lang *gotreesitter.Language) *gotreesitter.Node {
	for cur := decl; cur != nil; {
		if params := cur.ChildByFieldName("parameters", lang); params != nil {
			return params
		}
		if cur.Type(lang) == "function_declarator" {
			for i := 0; i < cur.NamedChildCount(); i++ {
				c := cur.NamedChild(i)
				if c.Type(lang) == "parameter_list" {
					return c
				}
			}
		}
		next := cur.ChildByFieldName("declarator", lang)
		if next == nil {
			for i := 0; i < cur.NamedChildCount(); i++ {
				c := cur.NamedChild(i)
				if strings.HasSuffix(c.Type(lang), "_declarator") {
					next = c
					break
				}
			}
		}
		if next == cur {
			break
		}
		cur = next
	}
	return nil
}

func countParamsInList(paramList *gotreesitter.Node, lang *gotreesitter.Language, source []byte) int {
	if paramList == nil {
		return 0
	}
	var params []*gotreesitter.Node
	for i := 0; i < paramList.NamedChildCount(); i++ {
		child := paramList.NamedChild(i)
		nodeType := child.Type(lang)
		if isCommentNode(nodeType) {
			continue
		}
		switch nodeType {
		case "positional_separator", "keyword_separator", "receiver_parameter", "this_parameter":
			continue
		}
		params = append(params, child)
	}
	if len(params) == 0 {
		return 0
	}
	// C/C++ `int f(void)` has a single void placeholder parameter, not a real parameter.
	if len(params) == 1 && params[0].Type(lang) == "parameter_declaration" {
		if strings.TrimSpace(params[0].Text(source)) == "void" {
			return 0
		}
	}

	count := 0
	for _, p := range params {
		if p.Type(lang) == "parameter_declaration" {
			// Go grouped parameters: `a, b, c int` is a single parameter_declaration
			// with multiple "name" field children.
			nameCount := 0
			for i := 0; i < p.ChildCount(); i++ {
				if p.FieldNameForChild(i, lang) == "name" {
					nameCount++
				}
			}
			if nameCount > 0 {
				count += nameCount
			} else {
				count++
			}
			continue
		}
		count++
	}
	return count
}

// countParameters parses a signature string as a fallback when no AST node is
// available. It handles Go method receivers, return tuples, and nested brackets
// so commas inside generics, maps, or callback parameter types do not inflate
// the parameter count.
func countParameters(signature string) int {
	sig := strings.TrimSpace(signature)
	if sig == "" {
		return 0
	}
	// Skip leading Go method receiver: `func (r *Recv) Name(a, b int) (int, error)`
	if strings.HasPrefix(sig, "func") {
		rest := strings.TrimSpace(sig[len("func"):])
		if strings.HasPrefix(rest, "(") {
			if closeRecv := matchingCloseParen(rest, 0); closeRecv >= 0 {
				sig = rest[closeRecv+1:]
			}
		}
	}

	start := strings.Index(sig, "(")
	if start < 0 {
		return 0
	}
	end := matchingCloseParen(sig, start)
	if end < 0 || end <= start {
		return 0
	}
	inner := strings.TrimSpace(sig[start+1 : end])
	if inner == "" || inner == "void" {
		return 0
	}

	// Count top-level comma-separated segments (ignoring commas inside nested
	// (), [], <>, or {}).
	count := 1
	depthParen, depthBracket, depthAngle, depthBrace := 0, 0, 0, 0
	for _, ch := range inner {
		switch ch {
		case '(':
			depthParen++
		case ')':
			if depthParen > 0 {
				depthParen--
			}
		case '[':
			depthBracket++
		case ']':
			if depthBracket > 0 {
				depthBracket--
			}
		case '<':
			depthAngle++
		case '>':
			if depthAngle > 0 {
				depthAngle--
			}
		case '{':
			depthBrace++
		case '}':
			if depthBrace > 0 {
				depthBrace--
			}
		case ',':
			if depthParen == 0 && depthBracket == 0 && depthAngle == 0 && depthBrace == 0 {
				count++
			}
		}
	}
	// Handle trailing comma in multi-line signatures.
	if strings.HasSuffix(strings.TrimSpace(inner), ",") && count > 1 {
		count--
	}
	return count
}

func matchingCloseParen(s string, openIdx int) int {
	if openIdx < 0 || openIdx >= len(s) || s[openIdx] != '(' {
		return -1
	}
	depth := 0
	for i := openIdx; i < len(s); i++ {
		switch s[i] {
		case '(':
			depth++
		case ')':
			depth--
			if depth == 0 {
				return i
			}
		}
	}
	return -1
}

// isCallableSymbol returns true for function, method, and constructor definition kinds.
func isCallableSymbol(kind string) bool {
	switch kind {
	case "function_definition", "method_definition", "constructor_definition":
		return true
	default:
		return false
	}
}

// isBranchingNode returns true for node types that represent control flow branching.
func isBranchingNode(nodeType string) bool {
	switch nodeType {
	case "if_statement", "if_expression", "if_let_expression",
		"for_statement", "for_expression", "for_in_statement",
		"while_statement", "while_expression",
		"switch_statement", "switch_expression",
		"match_expression", "match_statement",
		"case_clause", "case_statement", "match_arm",
		"try_statement",
		"catch_clause", "except_clause", "rescue",
		"conditional_expression", "ternary_expression",
		"elif_clause", "else_if_clause":
		return true
	default:
		return false
	}
}

// isLogicalOperatorNode returns true for nodes that represent logical operators (&&, ||, and, or).
func isLogicalOperatorNode(nodeType string) bool {
	switch nodeType {
	case "binary_expression", "boolean_operator", "logical_expression":
		return true
	default:
		return false
	}
}

// containsLogicalOperator checks if the node's text contains a logical operator.
func containsLogicalOperator(text string) bool {
	if strings.Contains(text, "&&") || strings.Contains(text, "||") {
		return true
	}
	if strings.Contains(text, " and ") || strings.Contains(text, " or ") {
		return true
	}
	return false
}

// computeComplexity performs a recursive walk of the AST to compute cyclomatic complexity,
// cognitive complexity, and maximum nesting depth.
func computeComplexity(root *gotreesitter.Node, lang *gotreesitter.Language, source []byte) (cyclomatic, cognitive, maxNesting, returns, boolDepth int) {
	cyclomatic = 1 // base path
	cognitive = 0
	maxNesting = 0
	returns = 0
	boolDepth = 0

	seenPrimary := root != nil && isCallableASTNode(root.Type(lang))
	var walk func(node *gotreesitter.Node, branchingDepth int, boolNesting int, seenPrimary bool)
	walk = func(node *gotreesitter.Node, branchingDepth int, boolNesting int, seenPrimary bool) {
		if node == nil {
			return
		}

		nodeType := node.Type(lang)
		nodeIsCallable := isCallableASTNode(nodeType)
		// Exclude nested callable interiors (closures, nested functions and
		// lambdas) from the enclosing function's counts: their branching,
		// logical operators and returns belong to the nested callable, not
		// to this function. The root itself (or the first callable found
		// under a wrapper root) is the primary callable and is not skipped.
		if nodeIsCallable && seenPrimary && node != root {
			return
		}
		childSeenPrimary := seenPrimary || nodeIsCallable

		isBranch := isBranchingNode(nodeType)

		if isBranch {
			cyclomatic++
			cognitive += 1 + branchingDepth
			branchingDepth++
			if branchingDepth > maxNesting {
				maxNesting = branchingDepth
			}
		}

		if nodeType == "return_statement" {
			returns++
		}

		if isLogicalOperatorNode(nodeType) {
			text := node.Text(source)
			if containsLogicalOperator(text) {
				// Count individual logical operators in direct text.
				// For nested binary_expression nodes, each node contributes its own operator.
				cyclomatic++
				cognitive++
				boolNesting++
				if boolNesting > boolDepth {
					boolDepth = boolNesting
				}
			}
		}

		for _, child := range node.Children() {
			walk(child, branchingDepth, boolNesting, childSeenPrimary)
		}
	}

	walk(root, 0, 0, seenPrimary)
	return
}

// sortFunctions sorts the function list descending by the selected field,
// with stable tiebreak by file + startLine.
func sortFunctions(functions []FunctionMetrics, sortField string) {
	sort.SliceStable(functions, func(i, j int) bool {
		// Float-valued fields are sorted separately: volume descending (most
		// voluminous first), maintainability ascending (worst/lowest first).
		switch sortField {
		case "volume":
			if fi, fj := functions[i].Halstead.Volume, functions[j].Halstead.Volume; fi != fj {
				return fi > fj
			}
			return tiebreak(functions, i, j)
		case "mi":
			if fi, fj := functions[i].Maintainability.Original, functions[j].Maintainability.Original; fi != fj {
				return fi < fj
			}
			return tiebreak(functions, i, j)
		}

		var vi, vj int
		switch sortField {
		case "cognitive":
			vi, vj = functions[i].Cognitive, functions[j].Cognitive
		case "lines":
			vi, vj = functions[i].Lines, functions[j].Lines
		case "nesting":
			vi, vj = functions[i].MaxNesting, functions[j].MaxNesting
		default: // "cyclomatic" or unspecified
			vi, vj = functions[i].Cyclomatic, functions[j].Cyclomatic
		}
		if vi != vj {
			return vi > vj // descending
		}
		return tiebreak(functions, i, j)
	})
}

// tiebreak orders equal-metric functions stably by file then start line.
func tiebreak(functions []FunctionMetrics, i, j int) bool {
	if functions[i].File != functions[j].File {
		return functions[i].File < functions[j].File
	}
	return functions[i].StartLine < functions[j].StartLine
}

// computeSummary calculates aggregate statistics for the function metrics.
func computeSummary(functions []FunctionMetrics) Summary {
	n := len(functions)
	if n == 0 {
		return Summary{}
	}

	var sumCyc, sumCog, sumLines, sumNesting int
	maxCyc, maxCog, maxLines := 0, 0, 0
	var sumVolume, sumMI float64
	minMI := math.Inf(1)

	for _, fn := range functions {
		sumCyc += fn.Cyclomatic
		sumCog += fn.Cognitive
		sumLines += fn.Lines
		sumNesting += fn.MaxNesting
		sumVolume += fn.Halstead.Volume
		sumMI += fn.Maintainability.Original
		if fn.Maintainability.Original < minMI {
			minMI = fn.Maintainability.Original
		}

		if fn.Cyclomatic > maxCyc {
			maxCyc = fn.Cyclomatic
		}
		if fn.Cognitive > maxCog {
			maxCog = fn.Cognitive
		}
		if fn.Lines > maxLines {
			maxLines = fn.Lines
		}
	}

	// P90 cyclomatic: sort a copy of cyclomatic values and pick the 90th percentile.
	cycValues := make([]int, n)
	for i, fn := range functions {
		cycValues[i] = fn.Cyclomatic
	}
	sort.Ints(cycValues)
	p90Index := int(float64(n-1) * 0.9)
	if p90Index >= n {
		p90Index = n - 1
	}

	return Summary{
		Count:         n,
		AvgCyclomatic: float64(sumCyc) / float64(n),
		MaxCyclomatic: maxCyc,
		P90Cyclomatic: cycValues[p90Index],
		AvgCognitive:  float64(sumCog) / float64(n),
		MaxCognitive:  maxCog,
		AvgLines:      float64(sumLines) / float64(n),
		MaxLines:      maxLines,
		AvgMaxNesting: float64(sumNesting) / float64(n),

		AvgVolume:          sumVolume / float64(n),
		AvgMaintainability: sumMI / float64(n),
		MinMaintainability: minMI,
	}
}
