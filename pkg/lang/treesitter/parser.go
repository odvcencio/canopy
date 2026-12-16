// Package treesitter implements the lang.Parser interface using gotreesitter for multi-language structural parsing.
package treesitter

import (
	"bytes"
	"context"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"sync"

	"github.com/odvcencio/gotreesitter"
	"github.com/odvcencio/gotreesitter/grammars"

	"m31labs.dev/canopy/pkg/model"
)

type Parser struct {
	entry                 grammars.LangEntry
	lang                  *gotreesitter.Language
	fullParserPool        *gotreesitter.ParserPool
	incrementalParserPool sync.Pool
	tagsQuery             *gotreesitter.Query
	treeLocksMu           sync.Mutex
	treeLocks             map[*gotreesitter.Tree]*treeLockEntry
}

type treeLockEntry struct {
	mu   sync.Mutex
	refs int
}

// NewParser creates a Parser for the language described by the given LangEntry.
func NewParser(entry grammars.LangEntry) (*Parser, error) {
	if strings.TrimSpace(entry.Name) == "" {
		return nil, fmt.Errorf("language entry name is required")
	}
	if entry.Language == nil {
		return nil, fmt.Errorf("language loader is required for %q", entry.Name)
	}
	if strings.TrimSpace(entry.TagsQuery) == "" {
		entry.TagsQuery = ResolveTagsQuery(entry)
	}
	if strings.TrimSpace(entry.TagsQuery) == "" {
		return nil, fmt.Errorf("tags query is required for %q", entry.Name)
	}

	lang := entry.Language()
	if lang == nil {
		return nil, fmt.Errorf("language loader returned nil for %q", entry.Name)
	}

	tagsQuery, err := gotreesitter.NewQuery(entry.TagsQuery, lang)
	if err != nil {
		return nil, fmt.Errorf("compile tags query for %q: %w", entry.Name, err)
	}

	return &Parser{
		entry:          entry,
		lang:           lang,
		fullParserPool: gotreesitter.NewParserPool(lang),
		tagsQuery:      tagsQuery,
		treeLocks:      make(map[*gotreesitter.Tree]*treeLockEntry),
		incrementalParserPool: sync.Pool{
			New: func() any { return gotreesitter.NewParser(lang) },
		},
	}, nil
}

func (p *Parser) Language() string {
	return p.entry.Name
}

func (p *Parser) Parse(path string, src []byte) (model.FileSummary, error) {
	summary, tree, err := p.ParseWithTree(path, src)
	if tree != nil {
		tree.Release()
	}
	return summary, err
}

// ParseContext parses a source file with cooperative cancellation via
// LangEntry.ParseContext (leveraging ccore table-v1 and Go EOF recovery).
func (p *Parser) ParseContext(ctx context.Context, path string, src []byte) (model.FileSummary, error) {
	return p.parseWithContext(ctx, path, src, false)
}

// ParseStrict parses a source file with cooperative cancellation and reports
// early parser stops as errors via LangEntry.ParseStrict.
func (p *Parser) ParseStrict(ctx context.Context, path string, src []byte) (model.FileSummary, error) {
	return p.parseWithContext(ctx, path, src, true)
}

func (p *Parser) parseWithContext(ctx context.Context, path string, src []byte, strict bool) (model.FileSummary, error) {
	summary := model.FileSummary{
		Path:     path,
		Language: p.Language(),
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return summary, err
	}
	if len(src) == 0 {
		return summary, nil
	}
	tree, err := safeParseCall(p.Language(), func() (*gotreesitter.Tree, error) {
		if strict {
			return p.entry.ParseStrict(ctx, src)
		}
		return p.entry.ParseContext(ctx, src)
	})
	if tree != nil {
		defer tree.Release()
	}
	if err != nil {
		return summary, fmt.Errorf("parse %s: %w", path, err)
	}
	if tree == nil || tree.RootNode() == nil {
		return summary, nil
	}
	return p.buildSummaryFromTree(path, src, tree), nil
}

// ParseBoundTree builds a structural summary from an existing bound tree
// without reparsing the source.
func (p *Parser) ParseBoundTree(path string, tree *gotreesitter.BoundTree) (model.FileSummary, error) {
	summary := model.FileSummary{
		Path:     path,
		Language: p.Language(),
	}
	if tree == nil {
		return summary, nil
	}
	src := tree.Source()
	if tree.RootNode() == nil {
		summary.ParseCoverage = buildParseCoverage(nil, src, nil, p.lang)
		return summary, nil
	}
	return p.buildSummaryFromRoot(path, src, tree.RootNode()), nil
}

// ParseWithTree parses a source file and returns its structural summary along with the AST.
func (p *Parser) ParseWithTree(path string, src []byte) (model.FileSummary, *gotreesitter.Tree, error) {
	summary := model.FileSummary{
		Path:     path,
		Language: p.Language(),
	}
	if len(src) == 0 {
		summary.ParseCoverage = buildParseCoverage(nil, src, nil, p.lang)
		return summary, gotreesitter.NewTree(nil, src, p.lang), nil
	}

	tree, err := p.parseTree(src)
	if err != nil {
		return summary, nil, fmt.Errorf("parse %s: %w", path, err)
	}
	if tree == nil || tree.RootNode() == nil {
		summary.ParseCoverage = buildParseCoverage(nil, src, nil, p.lang)
		applyTreeStopReceipt(summary.ParseCoverage, tree)
		return summary, tree, nil
	}

	return p.buildSummaryFromTree(path, src, tree), tree, nil
}

// ParseIncrementalWithTree re-parses a source file incrementally using a previous tree and source.
func (p *Parser) ParseIncrementalWithTree(path string, src, oldSrc []byte, oldTree *gotreesitter.Tree) (model.FileSummary, *gotreesitter.Tree, error) {
	summary := model.FileSummary{
		Path:     path,
		Language: p.Language(),
	}
	if len(src) == 0 {
		summary.ParseCoverage = buildParseCoverage(nil, src, nil, p.lang)
		return summary, gotreesitter.NewTree(nil, src, p.lang), nil
	}

	if oldTree == nil || len(oldSrc) == 0 {
		return p.ParseWithTree(path, src)
	}

	unlock := p.lockTree(oldTree)
	defer unlock()

	if oldTree.RootNode() == nil {
		return p.ParseWithTree(path, src)
	}

	if bytes.Equal(src, oldSrc) {
		return p.buildSummaryFromTree(path, src, oldTree), oldTree, nil
	}

	if edit, ok := singleEdit(oldSrc, src); ok {
		oldTree.Edit(edit)
		summary, tree, err := p.parseIncrementalTree(path, src, oldTree)
		if err != nil {
			return model.FileSummary{}, nil, err
		}
		if tree == nil || tree.RootNode() == nil {
			return p.ParseWithTree(path, src)
		}
		return summary, tree, nil
	}

	return p.ParseWithTree(path, src)
}

func (p *Parser) parseIncrementalTree(path string, src []byte, oldTree *gotreesitter.Tree) (model.FileSummary, *gotreesitter.Tree, error) {
	summary := model.FileSummary{
		Path:     path,
		Language: p.Language(),
	}

	tree, err := p.parseTreeIncremental(src, oldTree)
	if err != nil {
		return summary, nil, fmt.Errorf("incremental parse %s: %w", path, err)
	}
	if tree == nil || tree.RootNode() == nil {
		summary.ParseCoverage = buildParseCoverage(nil, src, nil, p.lang)
		applyTreeStopReceipt(summary.ParseCoverage, tree)
		return summary, tree, nil
	}
	return p.buildSummaryFromTree(path, src, tree), tree, nil
}

func (p *Parser) buildSummaryFromTree(path string, src []byte, tree *gotreesitter.Tree) model.FileSummary {
	if tree == nil {
		return model.FileSummary{
			Path:     path,
			Language: p.Language(),
		}
	}
	summary := p.buildSummaryFromRoot(path, src, tree.RootNode())
	applyTreeStopReceipt(summary.ParseCoverage, tree)
	return summary
}

type extractedTag struct {
	tag      gotreesitter.Tag
	defNode  *gotreesitter.Node
	nameNode *gotreesitter.Node
}

func (p *Parser) buildSummaryFromRoot(path string, src []byte, root *gotreesitter.Node) model.FileSummary {
	summary := model.FileSummary{
		Path:     path,
		Language: p.Language(),
	}
	tags := p.extractTags(root, src)
	summary.Imports = p.extractImports(root, src)
	var defNameSpans map[[2]uint32]struct{}
	summary.Symbols, defNameSpans = p.extractSymbols(src, tags)
	summary.References = p.extractReferences(src, tags, defNameSpans)
	summary.ParseCoverage = buildParseCoverage(root, src, summary.Symbols, p.lang)
	return summary
}

func (p *Parser) extractTags(root *gotreesitter.Node, src []byte) []extractedTag {
	if root == nil || p.tagsQuery == nil {
		return nil
	}

	matches := p.tagsQuery.ExecuteNode(root, p.lang, src)
	if len(matches) == 0 {
		return nil
	}

	tags := make([]extractedTag, 0, len(matches))
	for _, match := range matches {
		var item extractedTag
		for _, capture := range match.Captures {
			if capture.Node == nil {
				continue
			}
			switch {
			case capture.Name == "name":
				item.tag.Name = capture.Node.Text(src)
				item.tag.NameRange = capture.Node.Range()
				item.nameNode = capture.Node
			case strings.HasPrefix(capture.Name, "definition."), strings.HasPrefix(capture.Name, "reference."):
				item.tag.Kind = capture.Name
				item.tag.Range = capture.Node.Range()
				item.defNode = capture.Node
			}
		}

		if item.tag.Kind == "" {
			continue
		}
		if item.tag.Name == "" {
			start := int(item.tag.Range.StartByte)
			end := int(item.tag.Range.EndByte)
			if start < 0 {
				start = 0
			}
			if end < start {
				end = start
			}
			if end > len(src) {
				end = len(src)
			}
			item.tag.Name = string(src[start:end])
			item.tag.NameRange = item.tag.Range
			if item.nameNode == nil {
				item.nameNode = item.defNode
			}
		}
		tags = append(tags, item)
	}

	if len(tags) == 0 {
		return nil
	}
	return tags
}

func (p *Parser) parseTree(src []byte) (*gotreesitter.Tree, error) {
	if p.entry.TokenSourceFactory != nil {
		ts := p.entry.TokenSourceFactory(src, p.lang)
		if ts != nil {
			tree, err := safeParseCall(p.Language(), func() (*gotreesitter.Tree, error) {
				return p.fullParserPool.ParseWithTokenSource(src, ts)
			})
			if err == nil && tree != nil && tree.RootNode() != nil && strings.TrimSpace(tree.RootNode().Type(p.lang)) != "" {
				return tree, nil
			}
			if tree != nil {
				tree.Release()
			}
		}
	}
	tree, err := safeParseCall(p.Language(), func() (*gotreesitter.Tree, error) {
		return p.fullParserPool.Parse(src)
	})
	if err == nil && p.entry.Name == "go" && len(src) > 0 && src[len(src)-1] != '\n' && tree != nil && tree.RootNode() != nil && tree.RootNode().HasError() {
		if recovered, rerr := safeParseCall(p.Language(), func() (*gotreesitter.Tree, error) {
			return p.entry.ParseContext(context.Background(), src)
		}); rerr == nil && recovered != nil && recovered.RootNode() != nil && !recovered.RootNode().HasError() {
			tree.Release()
			return recovered, nil
		} else if recovered != nil {
			recovered.Release()
		}
	}
	return tree, err
}

func (p *Parser) parseTreeIncremental(src []byte, oldTree *gotreesitter.Tree) (*gotreesitter.Tree, error) {
	if oldTree == nil {
		return p.parseTree(src)
	}

	parser := p.acquireParser()
	defer p.releaseParser(parser)

	if p.entry.TokenSourceFactory != nil {
		ts := p.entry.TokenSourceFactory(src, p.lang)
		if ts != nil {
			tree, err := safeParseCall(p.Language(), func() (*gotreesitter.Tree, error) {
				return parser.ParseIncrementalWithTokenSource(src, oldTree, ts)
			})
			if err == nil && tree != nil && tree.RootNode() != nil && strings.TrimSpace(tree.RootNode().Type(p.lang)) != "" {
				return tree, nil
			}
			if tree != nil {
				tree.Release()
			}
		}
	}
	return safeParseCall(p.Language(), func() (*gotreesitter.Tree, error) {
		return parser.ParseIncremental(src, oldTree)
	})
}

func safeParseCall(language string, fn func() (*gotreesitter.Tree, error)) (tree *gotreesitter.Tree, err error) {
	defer func() {
		if r := recover(); r != nil {
			if tree != nil {
				tree.Release()
				tree = nil
			}
			err = fmt.Errorf("gotreesitter panic in %s parser: %v", language, r)
		}
	}()
	return fn()
}

func (p *Parser) acquireParser() *gotreesitter.Parser {
	candidate := p.incrementalParserPool.Get()
	if parser, ok := candidate.(*gotreesitter.Parser); ok && parser != nil {
		return parser
	}
	return gotreesitter.NewParser(p.lang)
}

func (p *Parser) releaseParser(parser *gotreesitter.Parser) {
	if parser == nil {
		return
	}
	p.incrementalParserPool.Put(parser)
}

func (p *Parser) lockTree(tree *gotreesitter.Tree) func() {
	if tree == nil {
		return func() {}
	}

	p.treeLocksMu.Lock()
	entry, exists := p.treeLocks[tree]
	if !exists {
		entry = &treeLockEntry{}
		p.treeLocks[tree] = entry
	}
	entry.refs++
	p.treeLocksMu.Unlock()

	entry.mu.Lock()

	return func() {
		entry.mu.Unlock()

		p.treeLocksMu.Lock()
		entry.refs--
		if entry.refs == 0 {
			delete(p.treeLocks, tree)
		}
		p.treeLocksMu.Unlock()
	}
}

func (p *Parser) extractImports(root *gotreesitter.Node, src []byte) []string {
	if root == nil {
		return nil
	}

	imports := map[string]struct{}{}
	add := func(value string) {
		value = strings.TrimSpace(value)
		if value == "" {
			return
		}
		imports[value] = struct{}{}
	}

	gotreesitter.Walk(root, func(node *gotreesitter.Node, depth int) gotreesitter.WalkAction {
		if node == nil {
			return gotreesitter.WalkContinue
		}

		nodeType := node.Type(p.lang)
		if isImportNodeType(p.entry.Name, nodeType) {
			for _, imp := range extractImportsByLanguage(p.entry.Name, nodeType, strings.TrimSpace(node.Text(src)), node, p.lang, src) {
				add(imp)
			}
			return gotreesitter.WalkContinue
		}

		if p.entry.Name == "ruby" && nodeType == "call" {
			if imp := extractRubyRequireImport(strings.TrimSpace(node.Text(src))); imp != "" {
				add(imp)
			}
		}

		if (p.entry.Name == "javascript" || p.entry.Name == "typescript" || p.entry.Name == "tsx") && nodeType == "export_statement" {
			if len(grammars.ImportItems(node, p.lang)) > 0 {
				add(strings.TrimSpace(node.Text(src)))
			}
		}

		return gotreesitter.WalkContinue
	})

	if len(imports) == 0 {
		return nil
	}
	values := make([]string, 0, len(imports))
	for imp := range imports {
		values = append(values, imp)
	}
	sort.Strings(values)
	return values
}

func (p *Parser) extractSymbols(src []byte, tags []extractedTag) ([]model.Symbol, map[[2]uint32]struct{}) {
	if len(tags) == 0 {
		return nil, nil
	}

	symbols := make([]model.Symbol, 0, len(tags))
	seen := map[string]struct{}{}
	defNameSpans := map[[2]uint32]struct{}{}
	for _, item := range tags {
		symbol, ok := symbolFromTag(src, p.lang, p.entry.Name, item)
		if !ok {
			continue
		}

		defNameSpans[[2]uint32{item.tag.NameRange.StartByte, item.tag.NameRange.EndByte}] = struct{}{}

		key := symbol.Kind + "|" + symbol.Name + "|" + strconv.Itoa(symbol.StartLine) + "|" + strconv.Itoa(symbol.EndLine)
		if _, exists := seen[key]; exists {
			continue
		}
		seen[key] = struct{}{}
		symbols = append(symbols, symbol)
	}

	sort.Slice(symbols, func(i, j int) bool {
		if symbols[i].StartLine == symbols[j].StartLine {
			if symbols[i].EndLine == symbols[j].EndLine {
				if symbols[i].Kind == symbols[j].Kind {
					return symbols[i].Name < symbols[j].Name
				}
				return symbols[i].Kind < symbols[j].Kind
			}
			return symbols[i].EndLine < symbols[j].EndLine
		}
		return symbols[i].StartLine < symbols[j].StartLine
	})
	return symbols, defNameSpans
}

func (p *Parser) extractReferences(src []byte, tags []extractedTag, defNameSpans map[[2]uint32]struct{}) []model.Reference {
	if len(tags) == 0 {
		return nil
	}

	references := make([]model.Reference, 0, len(tags))
	seenIdx := map[string]int{}
	for _, item := range tags {
		if strings.HasPrefix(item.tag.Kind, "reference.call") && len(defNameSpans) > 0 {
			span := [2]uint32{item.tag.NameRange.StartByte, item.tag.NameRange.EndByte}
			if _, isDefName := defNameSpans[span]; isDefName {
				continue
			}
		}

		reference, ok := referenceFromTag(p.entry.Name, p.lang, src, item)
		if !ok {
			continue
		}

		key := reference.Kind + "|" + reference.Name + "|" + strconv.Itoa(reference.StartLine) + "|" + strconv.Itoa(reference.StartColumn)
		if existingIdx, exists := seenIdx[key]; exists {
			if references[existingIdx].Qualifier == "" && reference.Qualifier != "" {
				references[existingIdx].Qualifier = reference.Qualifier
			}
			continue
		}
		seenIdx[key] = len(references)
		references = append(references, reference)
	}

	sort.Slice(references, func(i, j int) bool {
		if references[i].StartLine == references[j].StartLine {
			if references[i].StartColumn == references[j].StartColumn {
				if references[i].Kind == references[j].Kind {
					return references[i].Name < references[j].Name
				}
				return references[i].Kind < references[j].Kind
			}
			return references[i].StartColumn < references[j].StartColumn
		}
		return references[i].StartLine < references[j].StartLine
	})
	return references
}

func symbolFromTag(src []byte, lang *gotreesitter.Language, language string, item extractedTag) (model.Symbol, bool) {
	tag := item.tag
	kind, ok := mapTagKind(tag.Kind)
	if !ok {
		return model.Symbol{}, false
	}

	name := strings.TrimSpace(tag.Name)
	if name == "" {
		return model.Symbol{}, false
	}

	start := int(tag.Range.StartPoint.Row) + 1
	end := int(tag.Range.EndPoint.Row) + 1
	if language == "dart" && item.defNode != nil {
		if bodyEnd := dartSiblingFunctionBodyEndLine(item.defNode, lang); bodyEnd > end {
			end = bodyEnd
		}
	}
	if end < start {
		end = start
	}

	signature := summarizeSignature(rawRangeText(src, tag.Range))
	receiver := inferReceiver(language, kind, signature, item.defNode, item.nameNode, lang, src)

	return model.Symbol{
		Kind:      kind,
		Name:      name,
		Signature: signature,
		Receiver:  receiver,
		StartLine: start,
		EndLine:   end,
	}, true
}

func dartSiblingFunctionBodyEndLine(defNode *gotreesitter.Node, lang *gotreesitter.Language) int {
	if defNode == nil || lang == nil {
		return 0
	}
	anchor := defNode
	if p := anchor.Parent(); p != nil && p.Type(lang) == "method_signature" {
		anchor = p
	}
	parent := anchor.Parent()
	if parent == nil {
		return 0
	}
	count := parent.NamedChildCount()
	for i := 0; i < count-1; i++ {
		if parent.NamedChild(i) == anchor {
			next := parent.NamedChild(i + 1)
			if next != nil && next.Type(lang) == "function_body" {
				return int(next.EndPoint().Row) + 1
			}
			break
		}
	}
	return 0
}

func referenceFromTag(language string, lang *gotreesitter.Language, src []byte, item extractedTag) (model.Reference, bool) {
	tag := item.tag
	if !strings.HasPrefix(tag.Kind, "reference.") {
		return model.Reference{}, false
	}

	name := strings.TrimSpace(tag.Name)
	if name == "" {
		return model.Reference{}, false
	}

	startLine := int(tag.NameRange.StartPoint.Row) + 1
	endLine := int(tag.NameRange.EndPoint.Row) + 1
	if endLine < startLine {
		endLine = startLine
	}
	startCol := int(tag.NameRange.StartPoint.Column) + 1
	endCol := int(tag.NameRange.EndPoint.Column) + 1
	if endCol < startCol {
		endCol = startCol
	}

	qualifier := ""
	if strings.HasPrefix(tag.Kind, "reference.call") {
		qualifier = extractCallQualifier(language, item.defNode, item.nameNode, lang, src)
	}

	return model.Reference{
		Kind:        tag.Kind,
		Name:        name,
		Qualifier:   qualifier,
		StartLine:   startLine,
		EndLine:     endLine,
		StartColumn: startCol,
		EndColumn:   endCol,
	}, true
}

func mapTagKind(tagKind string) (string, bool) {
	if !strings.HasPrefix(tagKind, "definition.") {
		return "", false
	}

	switch strings.TrimPrefix(tagKind, "definition.") {
	case "function":
		return "function_definition", true
	case "method":
		return "method_definition", true
	case "constructor":
		return "constructor_definition", true
	case "class":
		return "class_definition", true
	case "interface":
		return "interface_definition", true
	case "struct":
		return "struct_definition", true
	case "enum":
		return "enum_definition", true
	case "constant":
		return "constant_definition", true
	case "variable", "field", "property":
		return "variable_definition", true
	case "module", "namespace", "package":
		return "module_definition", true
	case "type", "typedef", "alias", "union":
		return "type_definition", true
	default:
		return "type_definition", true
	}
}

func rawRangeText(src []byte, rng gotreesitter.Range) string {
	if len(src) == 0 {
		return ""
	}

	start := int(rng.StartByte)
	end := int(rng.EndByte)
	if start < 0 {
		start = 0
	}
	if end < start {
		end = start
	}
	if start > len(src) {
		start = len(src)
	}
	if end > len(src) {
		end = len(src)
	}
	return string(src[start:end])
}

func summarizeSignature(text string) string {
	trimmed := strings.TrimSpace(text)
	if trimmed == "" {
		return ""
	}

	if idx := strings.Index(trimmed, "\n"); idx >= 0 {
		trimmed = strings.TrimSpace(trimmed[:idx])
	}
	if idx := strings.Index(trimmed, "{"); idx > 0 {
		trimmed = strings.TrimSpace(trimmed[:idx])
	}
	trimmed = strings.TrimSuffix(trimmed, ";")
	return strings.Join(strings.Fields(trimmed), " ")
}

func inferGoReceiver(signature string) string {
	const prefix = "func ("
	if !strings.HasPrefix(signature, prefix) {
		return ""
	}
	rest := signature[len(prefix):]
	closing := strings.Index(rest, ")")
	if closing <= 0 {
		return ""
	}
	return strings.TrimSpace(rest[:closing])
}

var enclosingContainerTypesByLang = map[string]map[string]bool{
	"python":     {"class_definition": true},
	"javascript": {"class_declaration": true, "class": true},
	"typescript": {"class_declaration": true, "class": true},
	"tsx":        {"class_declaration": true, "class": true},
	"java":       {"class_declaration": true, "interface_declaration": true, "enum_declaration": true, "record_declaration": true},
	"c_sharp":    {"class_declaration": true, "struct_declaration": true, "record_declaration": true, "interface_declaration": true},
	"cpp":        {"class_specifier": true, "struct_specifier": true},
	"swift":      {"class_declaration": true, "protocol_declaration": true},
	"kotlin":     {"class_declaration": true, "object_declaration": true},
	"ruby":       {"class": true, "module": true},
	"php":        {"class_declaration": true, "interface_declaration": true, "trait_declaration": true, "enum_declaration": true},
	"scala":      {"class_definition": true, "object_definition": true, "trait_definition": true, "enum_definition": true},
	"dart":       {"class_definition": true, "mixin_declaration": true, "extension_declaration": true},
	"objc":       {"class_implementation": true, "class_interface": true, "protocol_declaration": true},
	"solidity":   {"contract_declaration": true, "interface_declaration": true, "library_declaration": true},
	"fsharp":     {"type_definition": true},
	"crystal":    {"class_def": true, "struct_def": true, "module_def": true},
	"groovy":     {"class_definition": true},
	"d":          {"class_declaration": true, "struct_declaration": true, "interface_declaration": true},
}

var rustContainerTypes = map[string]bool{
	"impl_item":  true,
	"trait_item": true,
}

func inferReceiver(language, kind, signature string, defNode, nameNode *gotreesitter.Node, lang *gotreesitter.Language, src []byte) string {
	switch kind {
	case "method_definition", "function_definition", "constructor_definition":
	default:
		return ""
	}

	switch language {
	case "go":
		if kind == "method_definition" {
			return inferGoReceiver(signature)
		}
		return ""
	case "rust":
		container := findEnclosingContainerNode(defNode, lang, rustContainerTypes)
		if container == nil {
			return ""
		}
		if container.Type(lang) == "impl_item" {
			return extractRustImplReceiver(container.Text(src))
		}
		return extractContainerName(container, lang, src)
	case "cpp":
		if nameNode != nil {
			if p := nameNode.Parent(); p != nil && p.Type(lang) == "qualified_identifier" {
				if scope := p.ChildByFieldName("scope", lang); scope != nil {
					if cleaned := lastQualifierSegment(cleanQualifierText(scope.Text(src))); cleaned != "" {
						return cleaned
					}
				}
			}
		}
	case "lua", "luau":
		if nameNode != nil {
			if p := nameNode.Parent(); p != nil {
				pt := p.Type(lang)
				if pt == "dot_index_expression" || pt == "method_index_expression" {
					if tbl := p.ChildByFieldName("table", lang); tbl != nil {
						if cleaned := cleanQualifierText(tbl.Text(src)); cleaned != "" {
							return cleaned
						}
					}
				}
			}
		}
		return ""
	}

	if nodeTypes := enclosingContainerTypesByLang[language]; nodeTypes != nil {
		return findEnclosingContainerName(defNode, lang, src, nodeTypes)
	}
	return ""
}

func findEnclosingContainerName(node *gotreesitter.Node, lang *gotreesitter.Language, src []byte, nodeTypes map[string]bool) string {
	container := findEnclosingContainerNode(node, lang, nodeTypes)
	if container == nil {
		return ""
	}
	return extractContainerName(container, lang, src)
}

// findEnclosingContainerNode walks up node.Parent() in O(depth) time to find
// the innermost enclosing container whose type is in nodeTypes.
func findEnclosingContainerNode(node *gotreesitter.Node, lang *gotreesitter.Language, nodeTypes map[string]bool) *gotreesitter.Node {
	if node == nil || lang == nil || len(nodeTypes) == 0 {
		return nil
	}
	for cur := node.Parent(); cur != nil; cur = cur.Parent() {
		if nodeTypes[cur.Type(lang)] {
			return cur
		}
	}
	return nil
}

func extractContainerName(container *gotreesitter.Node, lang *gotreesitter.Language, src []byte) string {
	if container == nil || lang == nil {
		return ""
	}
	if nameField := container.ChildByFieldName("name", lang); nameField != nil {
		switch nameField.Type(lang) {
		case "scope_resolution":
			if inner := nameField.ChildByFieldName("name", lang); inner != nil {
				return strings.TrimSpace(inner.Text(src))
			}
		case "user_type":
			if text := firstIdentifierText(nameField, lang, src); text != "" {
				return text
			}
		}
		if NameIdentifierTypes[nameField.Type(lang)] {
			return strings.TrimSpace(nameField.Text(src))
		}
		if text := firstIdentifierText(nameField, lang, src); text != "" {
			return text
		}
	}
	return firstIdentifierText(container, lang, src)
}

func firstIdentifierText(node *gotreesitter.Node, lang *gotreesitter.Language, src []byte) string {
	if node == nil {
		return ""
	}
	for i := 0; i < node.NamedChildCount(); i++ {
		child := node.NamedChild(i)
		nodeType := child.Type(lang)
		if NameIdentifierTypes[nodeType] {
			return strings.TrimSpace(child.Text(src))
		}
		if nested := firstIdentifierText(child, lang, src); nested != "" {
			return nested
		}
	}
	return ""
}

func extractCallQualifier(language string, defNode, nameNode *gotreesitter.Node, lang *gotreesitter.Language, src []byte) string {
	if lang == nil || (defNode == nil && nameNode == nil) {
		return ""
	}

	if language == "dart" && defNode != nil {
		return extractDartCallQualifier(defNode, lang, src)
	}

	// Inspect the immediate parent chain of nameNode up to defNode (at most a
	// few hops) to find the enclosing member/selector/scope expression.
	for cur := nameNode; cur != nil; cur = cur.Parent() {
		switch cur.Type(lang) {
		case "selector_expression":
			if operand := cur.ChildByFieldName("operand", lang); operand != nil {
				return cleanQualifierText(operand.Text(src))
			}
			if cur.NamedChildCount() >= 2 && cur.NamedChild(0) != nameNode {
				return cleanQualifierText(cur.NamedChild(0).Text(src))
			}
		case "member_expression":
			if obj := cur.ChildByFieldName("object", lang); obj != nil {
				return cleanQualifierText(obj.Text(src))
			}
		case "attribute":
			if obj := cur.ChildByFieldName("object", lang); obj != nil {
				return cleanQualifierText(obj.Text(src))
			}
		case "field_expression":
			if arg := cur.ChildByFieldName("argument", lang); arg != nil {
				return cleanQualifierText(arg.Text(src))
			}
			if val := cur.ChildByFieldName("value", lang); val != nil {
				return cleanQualifierText(val.Text(src))
			}
			if cur.NamedChildCount() >= 2 && cur.NamedChild(0) != nameNode {
				return cleanQualifierText(cur.NamedChild(0).Text(src))
			}
		case "scoped_identifier":
			if path := cur.ChildByFieldName("path", lang); path != nil {
				return cleanQualifierText(path.Text(src))
			}
		case "qualified_identifier":
			if scope := cur.ChildByFieldName("scope", lang); scope != nil {
				return cleanQualifierText(scope.Text(src))
			}
		case "method_invocation":
			if obj := cur.ChildByFieldName("object", lang); obj != nil {
				return cleanQualifierText(obj.Text(src))
			}
		case "member_access_expression":
			if expr := cur.ChildByFieldName("expression", lang); expr != nil {
				return cleanQualifierText(expr.Text(src))
			}
		case "navigation_expression":
			if cur.NamedChildCount() >= 2 {
				return cleanQualifierText(cur.NamedChild(0).Text(src))
			}
		case "member_call_expression", "nullsafe_member_call_expression":
			if obj := cur.ChildByFieldName("object", lang); obj != nil {
				return cleanQualifierText(obj.Text(src))
			}
		case "scoped_call_expression":
			if scope := cur.ChildByFieldName("scope", lang); scope != nil {
				return cleanQualifierText(scope.Text(src))
			}
		case "qualified_name":
			return qualifierPrefixBeforeLastSegment(cur.Text(src), "\\")
		case "dot_index_expression", "method_index_expression":
			if tbl := cur.ChildByFieldName("table", lang); tbl != nil {
				return cleanQualifierText(tbl.Text(src))
			}
		case "call":
			if recv := cur.ChildByFieldName("receiver", lang); recv != nil {
				return cleanQualifierText(recv.Text(src))
			}
			if cur.Parent() != nil && cur.Parent().Type(lang) == "remote" {
				for i := 0; i < cur.Parent().NamedChildCount(); i++ {
					ch := cur.Parent().NamedChild(i)
					if ch.Type(lang) == "remote_module" {
						return cleanQualifierText(ch.Text(src))
					}
				}
			}
		case "dot":
			if cur.NamedChildCount() >= 2 && cur.NamedChild(0) != nameNode {
				return cleanQualifierText(cur.NamedChild(0).Text(src))
			}
		case "value_path":
			for i := 0; i < cur.NamedChildCount(); i++ {
				ch := cur.NamedChild(i)
				if ch.Type(lang) == "module_path" {
					return cleanQualifierText(ch.Text(src))
				}
			}
		case "dot_expression":
			if cur.NamedChildCount() >= 2 {
				return cleanQualifierText(cur.NamedChild(0).Text(src))
			}
		case "long_identifier":
			return qualifierPrefixBeforeLastSegment(cur.Text(src), ".")
		case "dotted_identifier":
			return qualifierPrefixBeforeLastSegment(cur.Text(src), ".")
		case "name_access_chain":
			return qualifierPrefixBeforeLastSegment(cur.Text(src), "::")
		case "message_expression":
			if recv := cur.ChildByFieldName("receiver", lang); recv != nil {
				return cleanQualifierText(recv.Text(src))
			}
			if cur.NamedChildCount() >= 2 && cur.NamedChild(0) != nameNode {
				return cleanQualifierText(cur.NamedChild(0).Text(src))
			}
		case "invokation_expression":
			if cur.NamedChildCount() >= 2 {
				return cleanQualifierText(cur.NamedChild(0).Text(src))
			}
		}
		if cur == defNode {
			break
		}
	}
	return ""
}

func extractDartCallQualifier(defNode *gotreesitter.Node, lang *gotreesitter.Language, src []byte) string {
	if defNode.Type(lang) != "selector" {
		return ""
	}
	parent := defNode.Parent()
	if parent == nil {
		return ""
	}
	count := parent.NamedChildCount()
	for i := 1; i < count; i++ {
		if parent.NamedChild(i) == defNode {
			prev := parent.NamedChild(i - 1)
			if prev != nil {
				return cleanQualifierText(prev.Text(src))
			}
			break
		}
	}
	return ""
}

func qualifierPrefixBeforeLastSegment(text, sep string) string {
	text = strings.TrimSpace(text)
	text = strings.TrimPrefix(text, sep)
	idx := strings.LastIndex(text, sep)
	if idx <= 0 {
		return ""
	}
	return cleanQualifierText(text[:idx])
}

func cleanQualifierText(raw string) string {
	text := strings.TrimSpace(raw)
	if text == "" {
		return ""
	}
	text = strings.TrimLeft(text, "$*&\\")
	text = strings.TrimRight(text, ":")
	text = strings.TrimSpace(text)
	if text == "" {
		return ""
	}
	if strings.ContainsAny(text, " \t\r\n()[]{};,\"'`") {
		return ""
	}
	return text
}

func lastQualifierSegment(qualifier string) string {
	qualifier = strings.TrimSpace(qualifier)
	if qualifier == "" {
		return ""
	}
	replacer := strings.NewReplacer("::", ".", "\\", ".", "->", ".", "?->", ".", "?.", ".")
	parts := strings.Split(replacer.Replace(qualifier), ".")
	for i := len(parts) - 1; i >= 0; i-- {
		if p := strings.TrimSpace(parts[i]); p != "" {
			return p
		}
	}
	return ""
}

func extractRustImplReceiver(text string) string {
	text = strings.TrimSpace(text)
	if !strings.HasPrefix(text, "impl") {
		return ""
	}
	text = strings.TrimSpace(strings.TrimPrefix(text, "impl"))
	if strings.HasPrefix(text, "<") {
		if idx := strings.Index(text, ">"); idx >= 0 && idx+1 < len(text) {
			text = strings.TrimSpace(text[idx+1:])
		}
	}
	if idx := strings.Index(text, "{"); idx >= 0 {
		text = strings.TrimSpace(text[:idx])
	}
	if idx := strings.Index(text, " where "); idx >= 0 {
		text = strings.TrimSpace(text[:idx])
	}
	if idx := strings.Index(text, " for "); idx >= 0 {
		text = strings.TrimSpace(text[idx+len(" for "):])
	}
	text = strings.TrimSpace(strings.Trim(text, "&*()"))
	if fields := strings.Fields(text); len(fields) > 0 {
		return strings.Trim(fields[0], ",")
	}
	return ""
}

func extractImportsByLanguage(language, nodeType, raw string, node *gotreesitter.Node, lang *gotreesitter.Language, src []byte) []string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil
	}
	switch language {
	case "go":
		if nodeType != "import_spec" {
			return nil
		}
		if node != nil {
			if importPath := importPathFromSpec(node, lang, src); importPath != "" {
				return []string{importPath}
			}
		}
	case "python":
		if nodeType == "import_statement" || nodeType == "import_from_statement" {
			return []string{raw}
		}
	case "javascript", "typescript", "tsx":
		if nodeType == "import_statement" {
			return []string{raw}
		}
	case "rust":
		if nodeType == "use_declaration" {
			return []string{raw}
		}
	case "java":
		if nodeType == "import_declaration" {
			return []string{raw}
		}
	case "c", "cpp":
		if nodeType == "preproc_include" {
			return []string{raw}
		}
	case "c_sharp":
		if nodeType == "using_directive" || nodeType == "global_using_directive" {
			return []string{raw}
		}
	case "php":
		if nodeType == "use_declaration" || nodeType == "namespace_use_declaration" {
			return []string{raw}
		}
	case "kotlin":
		if nodeType == "import_header" {
			return []string{raw}
		}
	}
	if ImportNodeTypes[nodeType] {
		return []string{raw}
	}
	return nil
}

func importPathFromSpec(node *gotreesitter.Node, lang *gotreesitter.Language, src []byte) string {
	if node == nil {
		return ""
	}
	for i := node.ChildCount() - 1; i >= 0; i-- {
		child := node.Child(i)
		typeName := child.Type(lang)
		if typeName != "interpreted_string_literal" && typeName != "raw_string_literal" {
			continue
		}
		text := strings.TrimSpace(child.Text(src))
		text = strings.Trim(text, "\"`")
		if text != "" {
			return text
		}
	}
	return ""
}

func extractQuotedStrings(raw string) []string {
	if raw == "" {
		return nil
	}
	var out []string
	for i := 0; i < len(raw); i++ {
		quote := raw[i]
		if quote != '\'' && quote != '"' && quote != '`' {
			continue
		}
		start := i + 1
		for j := start; j < len(raw); j++ {
			if raw[j] == '\\' {
				j++
				continue
			}
			if raw[j] == quote {
				out = append(out, raw[start:j])
				i = j
				break
			}
		}
	}
	return out
}

func extractRubyRequireImport(raw string) string {
	raw = strings.TrimSpace(raw)
	if !strings.HasPrefix(raw, "require") {
		return ""
	}
	quoted := extractQuotedStrings(raw)
	if len(quoted) == 0 {
		return ""
	}
	return quoted[0]
}

func singleEdit(oldSrc, newSrc []byte) (gotreesitter.InputEdit, bool) {
	if bytes.Equal(oldSrc, newSrc) {
		return gotreesitter.InputEdit{}, false
	}

	start := 0
	maxPrefix := len(oldSrc)
	if len(newSrc) < maxPrefix {
		maxPrefix = len(newSrc)
	}
	for start < maxPrefix && oldSrc[start] == newSrc[start] {
		start++
	}

	oldEnd := len(oldSrc)
	newEnd := len(newSrc)
	for oldEnd > start && newEnd > start && oldSrc[oldEnd-1] == newSrc[newEnd-1] {
		oldEnd--
		newEnd--
	}

	return gotreesitter.InputEdit{
		StartByte:   uint32(start),
		OldEndByte:  uint32(oldEnd),
		NewEndByte:  uint32(newEnd),
		StartPoint:  pointAtOffset(oldSrc, start),
		OldEndPoint: pointAtOffset(oldSrc, oldEnd),
		NewEndPoint: pointAtOffset(newSrc, newEnd),
	}, true
}

func pointAtOffset(src []byte, offset int) gotreesitter.Point {
	if offset < 0 {
		offset = 0
	}
	if offset > len(src) {
		offset = len(src)
	}
	prefix := src[:offset]
	row := uint32(bytes.Count(prefix, []byte{'\n'}))
	lastNL := bytes.LastIndexByte(prefix, '\n')
	col := uint32(offset - (lastNL + 1))
	return gotreesitter.Point{Row: row, Column: col}
}
