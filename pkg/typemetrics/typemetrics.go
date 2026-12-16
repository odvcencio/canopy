// Package typemetrics computes per-type structural metrics: field count, interface width, method set size, and nesting depth.
package typemetrics

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/odvcencio/gotreesitter"
	"github.com/odvcencio/gotreesitter/grammars"

	"m31labs.dev/canopy/pkg/model"
	"m31labs.dev/canopy/pkg/xref"
)

const (
	defaultTypeParseTimeout = 2 * time.Second
	defaultTypeWorkers      = 4
)

// TypeMetrics holds all computed structural metrics for a single type.
type TypeMetrics struct {
	File           string `json:"file"`
	Name           string `json:"name"`
	Kind           string `json:"kind"` // "struct", "interface", "class", etc.
	Language       string `json:"language"`
	StartLine      int    `json:"start_line"`
	EndLine        int    `json:"end_line"`
	Fields         int    `json:"fields"`
	InterfaceWidth int    `json:"interface_width"`
	MethodSetSize  int    `json:"method_set_size"`
	NestingDepth   int    `json:"nesting_depth"`
}

// TypeSummary holds aggregate statistics across all analyzed types.
type TypeSummary struct {
	Count             int     `json:"count"`
	AvgFields         float64 `json:"avg_fields"`
	MaxFields         int     `json:"max_fields"`
	AvgInterfaceWidth float64 `json:"avg_interface_width"`
	MaxInterfaceWidth int     `json:"max_interface_width"`
	AvgMethodSet      float64 `json:"avg_method_set"`
	MaxMethodSet      int     `json:"max_method_set"`
}

// Report contains the full type metrics analysis result.
type Report struct {
	Types   []TypeMetrics `json:"types"`
	Summary TypeSummary   `json:"summary"`
}

type methodSetKey struct {
	dir      string
	typeName string
}

// Analyze computes structural metrics for every type definition in the index,
// parsing each source file once and matching each type symbol to its AST subtree.
func Analyze(idx *model.Index, root string, graph xref.Graph) (*Report, error) {
	if idx == nil {
		return &Report{}, nil
	}

	// Build a package/directory-scoped lookup: (dir, typeName) -> method count.
	methodSetLookup := buildMethodSetLookup(graph)

	fileResults := make([][]TypeMetrics, len(idx.Files))
	workerCount := min(defaultTypeWorkers, runtime.GOMAXPROCS(0), len(idx.Files))
	if workerCount < 1 {
		workerCount = 1
	}

	jobs := make(chan int, workerCount)
	var workers sync.WaitGroup
	for range workerCount {
		workers.Add(1)
		go func() {
			defer workers.Done()
			parserCache := map[*gotreesitter.Language]*gotreesitter.Parser{}
			for fileIdx := range jobs {
				fileResults[fileIdx] = analyzeTypeFile(idx.Files[fileIdx], root, methodSetLookup, parserCache, defaultTypeParseTimeout)
			}
		}()
	}
	for i := range idx.Files {
		jobs <- i
	}
	close(jobs)
	workers.Wait()

	types := make([]TypeMetrics, 0, 64)
	for _, fr := range fileResults {
		types = append(types, fr...)
	}

	summary := computeSummary(types)

	return &Report{
		Types:   types,
		Summary: summary,
	}, nil
}

func analyzeTypeFile(
	file model.FileSummary,
	root string,
	methodSetLookup map[methodSetKey]int,
	parserCache map[*gotreesitter.Language]*gotreesitter.Parser,
	parseTimeout time.Duration,
) []TypeMetrics {
	entry := grammars.DetectLanguage(file.Path)
	if entry == nil {
		return nil
	}

	hasType := false
	for _, sym := range file.Symbols {
		if isTypeSymbol(sym.Kind) {
			hasType = true
			break
		}
	}
	if !hasType {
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

	var (
		tree     *gotreesitter.Tree
		parseErr error
	)
	if entry.TokenSourceFactory != nil {
		ts := entry.TokenSourceFactory(source, lang)
		if ts != nil {
			tree, parseErr = parser.ParseWithTokenSource(source, ts)
		}
	}
	if tree == nil && parseErr == nil {
		tree, parseErr = parser.Parse(source)
	}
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

	pkgDir := packageDirKey(file.Path)
	out := make([]TypeMetrics, 0, len(file.Symbols))
	for _, sym := range file.Symbols {
		if !isTypeSymbol(sym.Kind) {
			continue
		}
		body := extractBodyWithOffsets(source, lineOffsets, sym.StartLine, sym.EndLine)
		if len(body) == 0 {
			continue
		}

		typeNode := findTypeNode(rootNode, lang, sym.StartLine, sym.EndLine, sym.Name, source)
		if typeNode == nil {
			continue
		}

		kind := detectTypeKind(sym.Kind, sym.Signature, typeNode, lang, body)
		fields := countFields(typeNode, lang)
		ifaceWidth := 0
		if kind == "interface" || kind == "trait" || kind == "protocol" {
			ifaceWidth = countInterfaceMethods(typeNode, lang)
		}
		nestingDepth := computeNestingDepth(typeNode, lang)
		methodSet := methodSetLookup[methodSetKey{dir: pkgDir, typeName: stripGenericArgs(sym.Name)}]

		out = append(out, TypeMetrics{
			File:           file.Path,
			Name:           sym.Name,
			Kind:           kind,
			Language:       entry.Name,
			StartLine:      sym.StartLine,
			EndLine:        sym.EndLine,
			Fields:         fields,
			InterfaceWidth: ifaceWidth,
			MethodSetSize:  methodSet,
			NestingDepth:   nestingDepth,
		})
	}
	return out
}

// isTypeSymbol returns true for type definition symbol kinds across languages.
func isTypeSymbol(kind string) bool {
	switch kind {
	case "type_definition",
		"class_definition",
		"interface_definition",
		"struct_definition",
		"enum_definition",
		"trait_definition",
		"protocol_definition",
		"record_definition",
		"object_definition":
		return true
	default:
		return strings.Contains(kind, "type_definition")
	}
}

func isTypeASTNode(nodeType string) bool {
	switch nodeType {
	case "type_spec",
		"type_alias",
		"type_declaration",
		"type_definition",
		"type_alias_declaration",
		"typealias_declaration",
		"type_item",
		"struct_type",
		"interface_type",
		"struct_declaration",
		"struct_item",
		"struct_specifier",
		"union_specifier",
		"union_item",
		"interface_declaration",
		"class_declaration",
		"abstract_class_declaration",
		"class_definition",
		"class_specifier",
		"class",
		"enum_declaration",
		"enum_item",
		"enum_specifier",
		"enum_definition",
		"trait_item",
		"trait_declaration",
		"trait_definition",
		"protocol_declaration",
		"record_declaration",
		"object_declaration",
		"object_definition",
		"annotation_type_declaration":
		return true
	default:
		return false
	}
}

func isTypeWrapperASTNode(nodeType string) bool {
	switch nodeType {
	case "decorated_definition", "export_statement", "ambient_declaration", "type_declaration":
		return true
	default:
		return false
	}
}

// findTypeNode locates the AST subtree corresponding to a type symbol spanning
// 1-based inclusive lines [startLine..endLine] inside a whole-file parse tree.
func findTypeNode(root *gotreesitter.Node, lang *gotreesitter.Language, startLine, endLine int, symName string, source []byte) *gotreesitter.Node {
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
		if nEnd < targetStart || nStart > targetEnd {
			return
		}

		nodeType := n.Type(lang)
		isType := isTypeASTNode(nodeType)
		isDeclWrapper := nodeType == "type_declaration" || nodeType == "decorated_definition" || nodeType == "export_statement"
		tier := 99
		switch {
		case isType && !isDeclWrapper && nStart == targetStart && nEnd == targetEnd:
			tier = 1
		case isType && isDeclWrapper && nStart == targetStart && nEnd == targetEnd:
			tier = 2
		case isType && !isDeclWrapper && ((nStart == targetStart && nEnd >= targetEnd) || (nStart <= targetStart && nEnd == targetEnd)):
			tier = 3
		case isType && nStart <= targetStart && nEnd >= targetEnd:
			tier = 4
		case n != root && nStart == targetStart && nEnd == targetEnd:
			tier = 5
		}

		if tier < 99 {
			rowSpan := nEnd - nStart
			byteSpan := n.EndByte() - n.StartByte()
			nameMatch := symName != "" && typeNodeHasName(n, lang, source, symName)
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
	// Unwrap outer wrappers (decorated_definition, export_statement, type_declaration)
	// to the specific type node when one exists.
	if isTypeWrapperASTNode(best.Type(lang)) {
		if inner := unwrapTypeNode(best, lang, symName, source); inner != nil {
			return inner
		}
	}
	return best
}

func unwrapTypeNode(n *gotreesitter.Node, lang *gotreesitter.Language, symName string, source []byte) *gotreesitter.Node {
	var fallback *gotreesitter.Node
	for i := 0; i < n.NamedChildCount(); i++ {
		c := n.NamedChild(i)
		t := c.Type(lang)
		if isTypeASTNode(t) && !isTypeWrapperASTNode(t) {
			if symName == "" || typeNodeHasName(c, lang, source, symName) {
				return c
			}
			if fallback == nil {
				fallback = c
			}
		} else if isTypeWrapperASTNode(t) {
			if inner := unwrapTypeNode(c, lang, symName, source); inner != nil {
				return inner
			}
		}
	}
	return fallback
}

func typeNodeHasName(n *gotreesitter.Node, lang *gotreesitter.Language, source []byte, want string) bool {
	if n == nil || want == "" {
		return false
	}
	if nameNode := n.ChildByFieldName("name", lang); nameNode != nil {
		if strings.TrimSpace(nameNode.Text(source)) == want {
			return true
		}
	}
	for i := 0; i < n.NamedChildCount(); i++ {
		c := n.NamedChild(i)
		switch c.Type(lang) {
		case "type_identifier", "identifier", "constant", "simple_identifier", "name":
			if strings.TrimSpace(c.Text(source)) == want {
				return true
			}
		}
	}
	return false
}

// detectTypeKind determines whether the type is a struct, interface, class,
// enum, trait, protocol, record, object, or generic type.
func detectTypeKind(symKind, signature string, typeNode *gotreesitter.Node, lang *gotreesitter.Language, body []byte) string {
	// 1. Inspect direct AST structure first (handles Go type_spec -> struct_type/interface_type cleanly).
	if typeNode != nil && lang != nil {
		nodeType := typeNode.Type(lang)
		switch nodeType {
		case "struct_type", "struct_item", "struct_declaration", "struct_specifier":
			return "struct"
		case "interface_type", "interface_declaration":
			return "interface"
		case "enum_declaration", "enum_item", "enum_specifier", "enum_definition":
			return "enum"
		case "trait_item", "trait_declaration", "trait_definition":
			return "trait"
		case "protocol_declaration":
			return "protocol"
		case "record_declaration":
			return "record"
		case "object_declaration", "object_definition":
			return "object"
		case "class_definition", "abstract_class_declaration", "class_specifier", "class":
			return "class"
		case "type_spec":
			for i := 0; i < typeNode.NamedChildCount(); i++ {
				switch typeNode.NamedChild(i).Type(lang) {
				case "struct_type":
					return "struct"
				case "interface_type":
					return "interface"
				}
			}
		case "class_declaration":
			// Swift and Kotlin reuse class_declaration for struct/enum/interface/class.
			if k := kindFromSymbolOrHeader(symKind, signature, body); k != "" {
				return k
			}
			return "class"
		}
	}

	if k := kindFromSymbolOrHeader(symKind, signature, body); k != "" {
		return k
	}

	return "type"
}

func kindFromSymbolOrHeader(symKind, signature string, body []byte) string {
	switch symKind {
	case "interface_definition":
		return "interface"
	case "struct_definition":
		return "struct"
	case "enum_definition":
		return "enum"
	case "trait_definition":
		return "trait"
	case "protocol_definition":
		return "protocol"
	case "record_definition":
		return "record"
	case "object_definition":
		return "object"
	}

	header := strings.ToLower(signature)
	if header == "" {
		// Fall back to first line of body only, avoiding keywords inside method bodies.
		line := string(body)
		if nl := strings.IndexByte(line, '\n'); nl >= 0 {
			line = line[:nl]
		}
		header = strings.ToLower(line)
	}
	for _, kw := range []string{"interface", "struct", "protocol", "trait", "record", "enum", "object", "class"} {
		if containsWord(header, kw) {
			return kw
		}
	}
	if symKind == "class_definition" {
		return "class"
	}
	return ""
}

func containsWord(s, word string) bool {
	idx := 0
	for {
		pos := strings.Index(s[idx:], word)
		if pos < 0 {
			return false
		}
		start := idx + pos
		end := start + len(word)
		leftOK := start == 0 || !isIdentRune(s[start-1])
		rightOK := end == len(s) || !isIdentRune(s[end])
		if leftOK && rightOK {
			return true
		}
		idx = start + len(word)
	}
}

func isIdentRune(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9') || b == '_'
}

// countFields counts direct field/property declarations belonging to root
// without recursing into method bodies or nested type declarations.
func countFields(root *gotreesitter.Node, lang *gotreesitter.Language) int {
	if root == nil {
		return 0
	}
	isPyClass := root.Type(lang) == "class_definition"
	count := 0
	var walk func(node *gotreesitter.Node, isRoot bool, inPyClassBlock bool)
	walk = func(node *gotreesitter.Node, isRoot bool, inPyClassBlock bool) {
		if node == nil {
			return
		}
		nodeType := node.Type(lang)
		if !isRoot {
			if isFieldNode(nodeType) {
				count += fieldCountForNode(node, nodeType, lang)
				return // Don't recurse into field children (e.g. inline nested structs).
			}
			// Python class-level attribute annotations/assignments directly inside class block.
			if inPyClassBlock {
				if nodeType == "assignment" && isPythonClassAssignment(node, lang) {
					count++
					return
				}
				if nodeType == "expression_statement" && isPythonClassFieldStmt(node, lang) {
					count++
					return
				}
			}
			// Never descend into method/function bodies or nested type definitions.
			if isMethodOrFunctionNode(nodeType) || isNestedTypeNode(nodeType) {
				if !(root.Type(lang) == "type_spec" && (nodeType == "struct_type" || nodeType == "interface_type")) {
					return
				}
			}
		}
		childInPyBlock := isRoot && isPyClass && nodeType == "class_definition"
		nextInPyBlock := false
		if inPyClassBlock {
			// Children of an expression_statement inside block are not themselves direct block children.
			nextInPyBlock = false
		}
		for i := 0; i < node.ChildCount(); i++ {
			c := node.Child(i)
			enterPyBlock := nextInPyBlock
			if childInPyBlock && c.Type(lang) == "block" {
				// Direct children of this block are class body statements.
				for j := 0; j < c.ChildCount(); j++ {
					walk(c.Child(j), false, true)
				}
				continue
			}
			walk(c, false, enterPyBlock)
		}
	}
	walk(root, true, false)
	return count
}

func fieldCountForNode(node *gotreesitter.Node, nodeType string, lang *gotreesitter.Language) int {
	if nodeType == "field_declaration" {
		// Go grouped fields (`A, B int`) have multiple field_identifier children.
		fieldIDs := 0
		varDecls := 0
		for i := 0; i < node.NamedChildCount(); i++ {
			switch node.NamedChild(i).Type(lang) {
			case "field_identifier":
				fieldIDs++
			case "variable_declarator":
				varDecls++
			}
		}
		if fieldIDs > 1 {
			return fieldIDs
		}
		if varDecls > 1 {
			return varDecls
		}
	}
	return 1
}

func isPythonClassAssignment(node *gotreesitter.Node, lang *gotreesitter.Language) bool {
	if node == nil {
		return false
	}
	if left := node.ChildByFieldName("left", lang); left != nil {
		return left.Type(lang) == "identifier"
	}
	return node.NamedChildCount() > 0 && node.NamedChild(0).Type(lang) == "identifier"
}

func isPythonClassFieldStmt(exprStmt *gotreesitter.Node, lang *gotreesitter.Language) bool {
	if exprStmt.NamedChildCount() != 1 {
		return false
	}
	child := exprStmt.NamedChild(0)
	switch child.Type(lang) {
	case "assignment":
		return isPythonClassAssignment(child, lang)
	default:
		return false
	}
}

// isFieldNode returns true for AST node types representing struct/class fields.
func isFieldNode(nodeType string) bool {
	switch nodeType {
	case "field_declaration",
		"field_definition",
		"public_field_definition",
		"field",
		"property_declaration",
		"property_signature",
		"property_definition",
		"member_declaration",
		"record_component",
		"class_parameter",
		"val_definition",
		"var_definition":
		return true
	default:
		return false
	}
}

func isMethodOrFunctionNode(nodeType string) bool {
	switch nodeType {
	case "function_declaration",
		"function_definition",
		"function_item",
		"method_declaration",
		"method_definition",
		"method",
		"singleton_method",
		"constructor_declaration",
		"constructor_definition",
		"init_declaration",
		"secondary_constructor":
		return true
	default:
		return false
	}
}

// countInterfaceMethods counts method signatures inside an interface, trait, or
// protocol body.
func countInterfaceMethods(root *gotreesitter.Node, lang *gotreesitter.Language) int {
	if root == nil {
		return 0
	}
	count := 0
	var walk func(node *gotreesitter.Node, isRoot bool)
	walk = func(node *gotreesitter.Node, isRoot bool) {
		if node == nil {
			return
		}
		nodeType := node.Type(lang)
		if !isRoot {
			if isInterfaceMethodNode(nodeType) {
				count++
				return
			}
			if isNestedTypeNode(nodeType) {
				if !(root.Type(lang) == "type_spec" && nodeType == "interface_type") {
					return
				}
			}
		}
		for i := 0; i < node.ChildCount(); i++ {
			walk(node.Child(i), false)
		}
	}
	walk(root, true)
	return count
}

// isInterfaceMethodNode returns true for AST node types representing interface,
// trait, or protocol method declarations/signatures.
func isInterfaceMethodNode(nodeType string) bool {
	switch nodeType {
	case "method_spec",
		"method_elem",
		"method_signature",
		"abstract_method_declaration",
		"method_declaration",
		"function_signature_item",
		"function_item",
		"function_declaration",
		"protocol_function_declaration",
		"function_definition":
		return true
	default:
		return false
	}
}

// computeNestingDepth walks a type AST subtree and returns the maximum depth of
// nested type definitions inside it (0 for a non-nested type).
func computeNestingDepth(root *gotreesitter.Node, lang *gotreesitter.Language) int {
	if root == nil {
		return 0
	}
	maxDepth := 0
	var walk func(node *gotreesitter.Node, depth int)
	walk = func(node *gotreesitter.Node, depth int) {
		if node == nil {
			return
		}
		nodeType := node.Type(lang)
		if isNestedTypeNode(nodeType) {
			depth++
			if depth > maxDepth {
				maxDepth = depth
			}
		}
		for i := 0; i < node.ChildCount(); i++ {
			walk(node.Child(i), depth)
		}
	}
	// Start at -1 so the root type body itself increments to 0 and only inner
	// nested types contribute depth >= 1.
	walk(root, -1)
	if maxDepth < 0 {
		maxDepth = 0
	}
	return maxDepth
}

// isNestedTypeNode returns true for AST node types that represent a concrete
// type body/definition (excluding wrapper nodes like type_declaration/type_spec
// so flat Go structs report nesting depth 0).
func isNestedTypeNode(nodeType string) bool {
	switch nodeType {
	case "struct_type",
		"interface_type",
		"class_declaration",
		"abstract_class_declaration",
		"class_definition",
		"class_specifier",
		"class",
		"interface_declaration",
		"struct_declaration",
		"struct_item",
		"struct_specifier",
		"enum_declaration",
		"enum_item",
		"enum_specifier",
		"enum_definition",
		"trait_item",
		"trait_declaration",
		"trait_definition",
		"protocol_declaration",
		"record_declaration",
		"object_declaration",
		"object_definition":
		return true
	default:
		return false
	}
}

// buildMethodSetLookup builds a package/directory-scoped map from
// (dir, typeName) to count of methods with that type as receiver.
func buildMethodSetLookup(graph xref.Graph) map[methodSetKey]int {
	lookup := map[methodSetKey]int{}
	for _, def := range graph.Definitions {
		if def.Receiver == "" {
			continue
		}
		if def.Kind != "method_definition" && def.Kind != "function_definition" {
			continue
		}
		typeName := extractReceiverType(def.Receiver)
		if typeName == "" {
			continue
		}
		key := methodSetKey{
			dir:      packageDirKey(def.File),
			typeName: typeName,
		}
		lookup[key]++
	}
	return lookup
}

func packageDirKey(filePath string) string {
	cleaned := filepath.ToSlash(filepath.Clean(filePath))
	return filepath.ToSlash(filepath.Dir(cleaned))
}

// extractReceiverType extracts the base type name from a receiver expression.
// Examples:
//   - "s *Server"         -> "Server"
//   - "b *Box[T]"         -> "Box"
//   - "m *Map[K, V]"      -> "Map"
//   - "Box<T>"            -> "Box"
//   - "*Server"           -> "Server"
func extractReceiverType(receiver string) string {
	receiver = strings.TrimSpace(receiver)
	if receiver == "" {
		return ""
	}
	// Strip generic parameter lists ([...] or <...>) before splitting whitespace
	// so multi-parameter generics like "m *Map[K, V]" stay intact.
	receiver = stripGenericArgs(receiver)
	parts := strings.Fields(receiver)
	if len(parts) == 0 {
		return ""
	}
	last := parts[len(parts)-1]
	return strings.TrimLeft(last, "*&")
}

func stripGenericArgs(s string) string {
	s = strings.TrimSpace(s)
	if idx := strings.IndexAny(s, "[<"); idx >= 0 {
		s = strings.TrimSpace(s[:idx])
	}
	return s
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

// extractBody returns the source bytes between startLine and endLine
// (1-indexed, inclusive).
func extractBody(source []byte, startLine, endLine int) []byte {
	return extractBodyWithOffsets(source, buildLineOffsets(source), startLine, endLine)
}

// computeSummary calculates aggregate statistics for the type metrics.
func computeSummary(types []TypeMetrics) TypeSummary {
	n := len(types)
	if n == 0 {
		return TypeSummary{}
	}

	var sumFields, sumIfaceWidth, sumMethodSet int
	maxFields, maxIfaceWidth, maxMethodSet := 0, 0, 0

	for _, t := range types {
		sumFields += t.Fields
		sumIfaceWidth += t.InterfaceWidth
		sumMethodSet += t.MethodSetSize

		if t.Fields > maxFields {
			maxFields = t.Fields
		}
		if t.InterfaceWidth > maxIfaceWidth {
			maxIfaceWidth = t.InterfaceWidth
		}
		if t.MethodSetSize > maxMethodSet {
			maxMethodSet = t.MethodSetSize
		}
	}

	return TypeSummary{
		Count:             n,
		AvgFields:         float64(sumFields) / float64(n),
		MaxFields:         maxFields,
		AvgInterfaceWidth: float64(sumIfaceWidth) / float64(n),
		MaxInterfaceWidth: maxIfaceWidth,
		AvgMethodSet:      float64(sumMethodSet) / float64(n),
		MaxMethodSet:      maxMethodSet,
	}
}
