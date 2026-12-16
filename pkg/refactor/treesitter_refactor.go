package refactor

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/odvcencio/gotreesitter"
	"github.com/odvcencio/gotreesitter/grammars"

	treesitter "m31labs.dev/canopy/pkg/lang/treesitter"
	"m31labs.dev/canopy/pkg/model"
	"m31labs.dev/canopy/pkg/query"
)

const defaultRefactorParseTimeout = 2 * time.Second

type renameTarget struct {
	symbol     model.Symbol
	file       string
	dir        string
	moduleStem string
	dirBase    string
	language   string
	receiver   string
}

// renameTargets holds the context collected during the target-matching phase.
type renameTargets struct {
	byFile                map[string][]renameTarget
	byName                map[string][]renameTarget
	dirs                  map[string]bool
	languages             map[string]bool
	nonTargetMethodOwners map[string]map[string]bool // name -> set of "dir|receiver"
	nonTargetFuncFiles    map[string]map[string]bool // name -> set of relPath
	allDeclsByFile        map[string][]model.Symbol
}

func renameDeclarationsTreeSitter(idx *model.Index, selector query.Selector, newName string, opts Options) (Report, error) {
	report := Report{
		Root:                  idx.Root,
		Selector:              selector.Raw,
		NewName:               newName,
		Engine:                "treesitter",
		Write:                 opts.Write,
		UpdateCallsites:       opts.UpdateCallsites,
		CrossPackageCallsites: opts.CrossPackageCallsites,
	}

	targets := collectRenameTargets(idx, selector, newName, &report)
	if len(targets.byFile) == 0 {
		return report, nil
	}

	plannedByFile, absByFile, sourceByFile, targetMatched, err := planRenameEdits(idx, targets, newName, opts, &report)
	if err != nil {
		return report, err
	}

	appendUnmatchedTargets(targets, targetMatched, newName, &report)

	if err := applyPlannedEdits(idx.Root, plannedByFile, absByFile, sourceByFile, opts, &report); err != nil {
		return report, err
	}

	sortReportEdits(&report)
	return report, nil
}

func collectRenameTargets(idx *model.Index, selector query.Selector, newName string, report *Report) renameTargets {
	targets := renameTargets{
		byFile:                map[string][]renameTarget{},
		byName:                map[string][]renameTarget{},
		dirs:                  map[string]bool{},
		languages:             map[string]bool{},
		nonTargetMethodOwners: map[string]map[string]bool{},
		nonTargetFuncFiles:    map[string]map[string]bool{},
		allDeclsByFile:        map[string][]model.Symbol{},
	}

	selectedKeys := map[string]bool{}
	for _, file := range idx.Files {
		relPath := filepath.ToSlash(filepath.Clean(file.Path))
		targets.allDeclsByFile[relPath] = file.Symbols
		for _, symbol := range file.Symbols {
			if !selector.Match(symbol) {
				continue
			}
			report.MatchCount++
			if !supportsDeclarationRename(symbol.Kind) {
				report.Edits = append(report.Edits, Edit{
					File:     symbol.File,
					Kind:     symbol.Kind,
					Category: "declaration",
					OldName:  symbol.Name,
					NewName:  newName,
					Line:     symbol.StartLine,
					Column:   1,
					Skipped:  true,
					SkipNote: "unsupported kind for declaration rename",
				})
				continue
			}
			if symbol.Name == newName {
				report.Edits = append(report.Edits, Edit{
					File:     symbol.File,
					Kind:     symbol.Kind,
					Category: "declaration",
					OldName:  symbol.Name,
					NewName:  newName,
					Line:     symbol.StartLine,
					Column:   1,
					Skipped:  true,
					SkipNote: "already has target name",
				})
				continue
			}
			dir := packageFromFilePath(relPath)
			dirBase := ""
			if dir != "." && dir != "" {
				dirBase = filepath.Base(dir)
			}
			t := renameTarget{
				symbol:     symbol,
				file:       relPath,
				dir:        dir,
				moduleStem: fileModuleStem(relPath),
				dirBase:    dirBase,
				language:   canonicalRefactorLang(file.Language),
				receiver:   normalizeRefactorReceiver(symbol.Receiver),
			}
			targets.byFile[relPath] = append(targets.byFile[relPath], t)
			targets.byName[symbol.Name] = append(targets.byName[symbol.Name], t)
			targets.dirs[dir] = true
			if t.language != "" {
				targets.languages[t.language] = true
			}
			selectedKeys[targetMatchKey(symbol)] = true
		}
	}

	// Record non-target declarations with matching names so callsite verification
	// never confuses unrelated types or functions sharing a common identifier
	// (such as Run, Close, New, Handle).
	for _, file := range idx.Files {
		relPath := filepath.ToSlash(filepath.Clean(file.Path))
		dir := packageFromFilePath(relPath)
		for _, sym := range file.Symbols {
			if len(targets.byName[sym.Name]) == 0 {
				continue
			}
			if selectedKeys[targetMatchKey(sym)] {
				continue
			}
			recv := normalizeRefactorReceiver(sym.Receiver)
			if sym.Kind == "method_definition" || recv != "" {
				if targets.nonTargetMethodOwners[sym.Name] == nil {
					targets.nonTargetMethodOwners[sym.Name] = map[string]bool{}
				}
				targets.nonTargetMethodOwners[sym.Name][dir+"|"+recv] = true
			} else if sym.Kind == "function_definition" {
				if targets.nonTargetFuncFiles[sym.Name] == nil {
					targets.nonTargetFuncFiles[sym.Name] = map[string]bool{}
				}
				targets.nonTargetFuncFiles[sym.Name][relPath] = true
			}
		}
	}

	return targets
}

func planRenameEdits(idx *model.Index, targets renameTargets, newName string, opts Options, report *Report) (map[string][]Edit, map[string]string, map[string][]byte, map[string]bool, error) {
	entriesByExt := languageEntriesByExt()
	taggerByLanguage := map[string]*gotreesitter.Tagger{}
	parserByLanguage := map[string]*gotreesitter.Parser{}

	plannedByFile := map[string][]Edit{}
	absByFile := map[string]string{}
	sourceByFile := map[string][]byte{}
	seen := map[string]bool{}
	targetMatched := map[string]bool{}

	for _, file := range idx.Files {
		relPath := filepath.ToSlash(filepath.Clean(file.Path))
		fileLang := canonicalRefactorLang(file.Language)
		hasTargets := len(targets.byFile[relPath]) > 0
		inTargetDir := targets.dirs[packageFromFilePath(relPath)]
		if !hasTargets {
			if !opts.UpdateCallsites {
				continue
			}
			if !opts.CrossPackageCallsites && !inTargetDir {
				continue
			}
			if len(targets.languages) > 0 && fileLang != "" && !targets.languages[fileLang] {
				continue
			}
		}

		entry, ok := entriesByExt[strings.ToLower(filepath.Ext(relPath))]
		if !ok {
			continue
		}
		entry.TagsQuery = treesitter.ResolveTagsQuery(entry)
		if strings.TrimSpace(entry.TagsQuery) == "" {
			continue
		}

		absPath, err := resolveIndexAbsPath(idx.Root, relPath)
		if err != nil {
			return nil, nil, nil, nil, err
		}
		source, err := os.ReadFile(absPath)
		if err != nil {
			return nil, nil, nil, nil, err
		}
		absByFile[relPath] = absPath
		sourceByFile[relPath] = source

		tagger, err := treeSitterTagger(entry, taggerByLanguage)
		if err != nil {
			continue
		}

		var (
			tree *gotreesitter.Tree
			lang *gotreesitter.Language
		)
		if opts.UpdateCallsites {
			lang = entry.Language()
			if lang != nil {
				parser, ok := parserByLanguage[entry.Name]
				if !ok {
					parser = gotreesitter.NewParser(lang)
					parser.SetTimeoutMicros(uint64(defaultRefactorParseTimeout / time.Microsecond))
					parserByLanguage[entry.Name] = parser
				}
				var parseErr error
				if entry.TokenSourceFactory != nil {
					if ts := entry.TokenSourceFactory(source, lang); ts != nil {
						tree, parseErr = parser.ParseWithTokenSource(source, ts)
					}
				}
				if tree == nil && parseErr == nil {
					tree, parseErr = parser.Parse(source)
				}
				if parseErr != nil || (tree != nil && tree.ParseStoppedEarly()) {
					if tree != nil {
						tree.Release()
						tree = nil
					}
				}
			}
		}

		var root *gotreesitter.Node
		if tree != nil {
			root = tree.RootNode()
		}
		imports := parseFileImportBindings(file, fileLang, source)

		collectTagEdits(
			tagger.Tag(source),
			file,
			relPath,
			fileLang,
			source,
			root,
			lang,
			imports,
			hasTargets,
			targets,
			newName,
			opts,
			plannedByFile,
			seen,
			targetMatched,
			report,
		)
		if tree != nil {
			tree.Release()
		}
	}

	return plannedByFile, absByFile, sourceByFile, targetMatched, nil
}

func collectTagEdits(
	tags []gotreesitter.Tag,
	file model.FileSummary,
	relPath string,
	fileLang string,
	source []byte,
	root *gotreesitter.Node,
	lang *gotreesitter.Language,
	imports fileImportBindings,
	hasTargets bool,
	targets renameTargets,
	newName string,
	opts Options,
	plannedByFile map[string][]Edit,
	seen map[string]bool,
	targetMatched map[string]bool,
	report *Report,
) {
	for _, tag := range tags {
		if tag.NameRange.StartByte >= tag.NameRange.EndByte {
			continue
		}
		name := strings.TrimSpace(tag.Name)
		if name == "" || name == newName {
			continue
		}

		line := int(tag.NameRange.StartPoint.Row) + 1
		column := int(tag.NameRange.StartPoint.Column) + 1
		offset := int(tag.NameRange.StartByte)

		if kind, ok := declarationKindFromTag(tag.Kind); ok {
			if !hasTargets {
				continue
			}
			for _, target := range targets.byFile[relPath] {
				if !declarationKindMatches(target.symbol.Kind, kind) || target.symbol.Name != name {
					continue
				}
				if line < target.symbol.StartLine || line > target.symbol.EndLine {
					continue
				}
				edit := Edit{
					File:     relPath,
					Kind:     target.symbol.Kind,
					Category: "declaration",
					OldName:  name,
					NewName:  newName,
					Line:     line,
					Column:   column,
					Offset:   offset,
				}
				if appendPlannedEdit(plannedByFile, seen, edit) {
					report.PlannedDeclEdits++
				}
				targetMatched[targetMatchKey(target.symbol)] = true
			}
			continue
		}

		if !opts.UpdateCallsites || !strings.HasPrefix(tag.Kind, "reference.") {
			continue
		}
		cands := targets.byName[name]
		if len(cands) == 0 {
			continue
		}

		refCtx := inspectReferenceContext(root, lang, source, tag.NameRange)
		matchedTarget, ok := matchReferenceToTarget(relPath, fileLang, refCtx, imports, cands, targets, opts)
		if !ok {
			continue
		}

		category := "callsite"
		if packageFromFilePath(relPath) != matchedTarget.dir {
			category = "callsite_cross_package"
		}
		edit := Edit{
			File:     relPath,
			Kind:     matchedTarget.symbol.Kind,
			Category: category,
			OldName:  name,
			NewName:  newName,
			Line:     line,
			Column:   column,
			Offset:   offset,
		}
		if appendPlannedEdit(plannedByFile, seen, edit) {
			report.PlannedUseEdits++
		}
	}
}

type referenceContext struct {
	isQualified    bool
	qualifier      string
	qualifierType  string
	isSelf         bool
	enclosingClass string
}

type fileImportBindings struct {
	rawImports    []string
	moduleAliases map[string]string   // alias -> import specifier
	directSymbols map[string][]string // imported symbol -> import specifiers
}

func inspectReferenceContext(root *gotreesitter.Node, lang *gotreesitter.Language, source []byte, nameRange gotreesitter.Range) referenceContext {
	if root == nil || lang == nil {
		return referenceContext{}
	}
	chain := findNodeChainForByteRange(root, nameRange.StartByte, nameRange.EndByte)
	if len(chain) == 0 {
		return referenceContext{}
	}
	leaf := chain[len(chain)-1]

	var ctx referenceContext
	var enclosingFunc *gotreesitter.Node
	goRecvVar := ""

	// Walk upward through ancestor chain to collect enclosing class, enclosing
	// function/method, and direct member/selector qualifier.
	for i := len(chain) - 2; i >= 0; i-- {
		parent := chain[i]
		pType := parent.Type(lang)

		if !ctx.isQualified && i == len(chain)-2 {
			if qual, ok := extractMemberQualifier(parent, leaf, lang, source); ok {
				ctx.isQualified = true
				ctx.qualifier = qual
			}
		} else if !ctx.isQualified && i == len(chain)-3 {
			// Handle wrapper nodes (e.g. Go selector_expression -> field_identifier).
			if qual, ok := extractMemberQualifier(parent, chain[i+1], lang, source); ok {
				ctx.isQualified = true
				ctx.qualifier = qual
			}
		}

		if enclosingFunc == nil && isRefactorFuncNode(pType) {
			enclosingFunc = parent
			if pType == "method_declaration" {
				if recv := parent.ChildByFieldName("receiver", lang); recv != nil {
					rVar, rType := extractGoReceiverVarAndType(recv.Text(source))
					goRecvVar = rVar
					if ctx.enclosingClass == "" {
						ctx.enclosingClass = rType
					}
				}
			}
		}

		if ctx.enclosingClass == "" && isRefactorClassNode(pType) {
			ctx.enclosingClass = extractContainerTypeName(parent, lang, source)
		}
	}

	if ctx.isQualified {
		q := strings.TrimSpace(ctx.qualifier)
		switch {
		case q == "self" || q == "this" || q == "cls" || (goRecvVar != "" && q == goRecvVar):
			ctx.isSelf = true
			ctx.qualifierType = ctx.enclosingClass
		default:
			ctx.qualifierType = inferQualifierType(q, enclosingFunc, root, lang, source, nameRange.StartByte)
		}
	}
	return ctx
}

func findNodeChainForByteRange(root *gotreesitter.Node, startByte, endByte uint32) []*gotreesitter.Node {
	if root == nil || root.StartByte() > startByte || root.EndByte() < endByte {
		return nil
	}
	chain := []*gotreesitter.Node{root}
	cur := root
	for {
		var next *gotreesitter.Node
		for i := 0; i < cur.ChildCount(); i++ {
			c := cur.Child(i)
			if c.StartByte() <= startByte && c.EndByte() >= endByte {
				if next == nil || (c.EndByte()-c.StartByte()) < (next.EndByte()-next.StartByte()) {
					next = c
				}
			}
		}
		if next == nil || next == cur {
			break
		}
		chain = append(chain, next)
		cur = next
		if cur.StartByte() == startByte && cur.EndByte() == endByte && cur.ChildCount() == 0 {
			break
		}
	}
	return chain
}

func extractMemberQualifier(parent, child *gotreesitter.Node, lang *gotreesitter.Language, source []byte) (string, bool) {
	if parent == nil || child == nil {
		return "", false
	}
	pType := parent.Type(lang)
	switch pType {
	case "selector_expression",
		"member_expression",
		"attribute",
		"field_expression",
		"member_access_expression",
		"scoped_identifier",
		"navigation_expression",
		"member_call_expression",
		"method_invocation",
		"call":
		// Verify child is the right-hand member/field/name (not the object/receiver itself).
		var obj *gotreesitter.Node
		for _, field := range []string{"operand", "object", "value", "argument", "receiver", "expression", "scope", "path"} {
			if n := parent.ChildByFieldName(field, lang); n != nil {
				obj = n
				break
			}
		}
		if obj == nil && parent.NamedChildCount() >= 2 {
			first := parent.NamedChild(0)
			last := parent.NamedChild(parent.NamedChildCount() - 1)
			if last == child && first != child {
				obj = first
			}
		}
		if obj == nil || obj == child || (obj.StartByte() <= child.StartByte() && obj.EndByte() >= child.EndByte()) {
			return "", false
		}
		// Only treat it as qualified if the child comes AFTER the object (i.e. `obj.child`, not `child(obj)`).
		if child.StartByte() <= obj.EndByte() {
			return "", false
		}
		text := strings.TrimSpace(obj.Text(source))
		// Strip trailing calls/subscripts if simple, or keep simple identifier/dotted receiver.
		return text, text != ""
	default:
		return "", false
	}
}

func isRefactorFuncNode(nodeType string) bool {
	switch nodeType {
	case "function_declaration",
		"function_definition",
		"function_item",
		"method_declaration",
		"method_definition",
		"method",
		"singleton_method",
		"constructor_declaration",
		"arrow_function",
		"function_expression":
		return true
	default:
		return false
	}
}

func isRefactorClassNode(nodeType string) bool {
	switch nodeType {
	case "class_declaration",
		"abstract_class_declaration",
		"class_definition",
		"class_specifier",
		"class",
		"impl_item",
		"struct_declaration",
		"struct_specifier":
		return true
	default:
		return false
	}
}

func extractContainerTypeName(node *gotreesitter.Node, lang *gotreesitter.Language, source []byte) string {
	if node == nil {
		return ""
	}
	if node.Type(lang) == "impl_item" {
		if typ := node.ChildByFieldName("type", lang); typ != nil {
			return normalizeRefactorReceiver(typ.Text(source))
		}
	}
	if nameNode := node.ChildByFieldName("name", lang); nameNode != nil {
		return normalizeRefactorReceiver(nameNode.Text(source))
	}
	for i := 0; i < node.NamedChildCount(); i++ {
		c := node.NamedChild(i)
		switch c.Type(lang) {
		case "type_identifier", "identifier", "constant", "simple_identifier":
			return normalizeRefactorReceiver(c.Text(source))
		}
	}
	return ""
}

func extractGoReceiverVarAndType(recvText string) (string, string) {
	trimmed := strings.TrimSpace(recvText)
	trimmed = strings.TrimPrefix(trimmed, "(")
	trimmed = strings.TrimSuffix(trimmed, ")")
	trimmed = strings.TrimSpace(trimmed)
	if trimmed == "" {
		return "", ""
	}
	typ := normalizeRefactorReceiver(trimmed)
	parts := strings.Fields(trimmed)
	if len(parts) >= 2 {
		return parts[0], typ
	}
	return "", typ
}

var (
	reTypedParamGo    = regexp.MustCompile(`\b([A-Za-z_][A-Za-z0-9_]*)\s+\*?([A-Z][A-Za-z0-9_]*)(?:\[[^\]]*\])?\b`)
	reTypedColon      = regexp.MustCompile(`\b([A-Za-z_][A-Za-z0-9_]*)\s*:\s*(?:&(?:mut\s+)?)?([A-Z][A-Za-z0-9_]*)(?:<[^>]*>|\[[^\]]*\])?`)
	reTypedJavaCSharp = regexp.MustCompile(`\b([A-Z][A-Za-z0-9_]*)(?:<[^>]*>)?\s+([a-z_][A-Za-z0-9_]*)\s*(?:=|;|,|\))`)
	reNewCtorAssign   = regexp.MustCompile(`\b(?:const|let|var)?\s*([A-Za-z_][A-Za-z0-9_]*)\s*:?=\s*(?:new\s+|&)?([A-Z][A-Za-z0-9_]*)(?:<[^>]*>|\[[^\]]*\])?\s*(?:\(|\{|::new\s*\()`)
	reVarDeclGo       = regexp.MustCompile(`\bvar\s+([A-Za-z_][A-Za-z0-9_]*)\s+\*?([A-Z][A-Za-z0-9_]*)(?:\[[^\]]*\])?`)
)

// inferQualifierType attempts to resolve the static type of qualifier from
// enclosing function parameters and local/module bindings before refStart.
func inferQualifierType(qualifier string, enclosingFunc, root *gotreesitter.Node, lang *gotreesitter.Language, source []byte, refStart uint32) string {
	qualifier = strings.TrimSpace(qualifier)
	if qualifier == "" {
		return ""
	}
	// Static/class receiver call such as `Worker.Run()` or `Worker::run()`.
	if len(qualifier) > 0 && qualifier[0] >= 'A' && qualifier[0] <= 'Z' && !strings.ContainsAny(qualifier, ".()") {
		return qualifier
	}

	var scopeText string
	if enclosingFunc != nil && enclosingFunc.StartByte() < refStart {
		end := min(int(refStart), len(source))
		start := int(enclosingFunc.StartByte())
		if start >= 0 && start < end {
			scopeText = string(source[start:end])
		}
	} else if root != nil && int(refStart) <= len(source) {
		scopeText = string(source[:refStart])
	}
	if scopeText == "" {
		return ""
	}

	// Scan bindings in reverse order (nearest binding wins).
	if typ := findLastBindingType(scopeText, qualifier); typ != "" {
		return typ
	}
	return ""
}

func findLastBindingType(scopeText, varName string) string {
	bestPos := -1
	bestType := ""
	check := func(re *regexp.Regexp, varGroup, typeGroup int) {
		for _, m := range re.FindAllStringSubmatchIndex(scopeText, -1) {
			if len(m) <= max(varGroup, typeGroup)*2+1 {
				continue
			}
			v := scopeText[m[varGroup*2]:m[varGroup*2+1]]
			if v != varName {
				continue
			}
			if m[0] > bestPos {
				bestPos = m[0]
				bestType = scopeText[m[typeGroup*2]:m[typeGroup*2+1]]
			}
		}
	}
	check(reNewCtorAssign, 1, 2)
	check(reTypedColon, 1, 2)
	check(reVarDeclGo, 1, 2)
	check(reTypedJavaCSharp, 2, 1)
	check(reTypedParamGo, 1, 2)
	return bestType
}

var (
	reJSNamedImport = regexp.MustCompile(`import\s*\{([^}]+)\}\s*from\s*["']([^"']+)["']`)
	reJSNSImport    = regexp.MustCompile(`import\s+\*\s+as\s+([A-Za-z_][A-Za-z0-9_]*)\s+from\s+["']([^"']+)["']`)
	reJSDefImport   = regexp.MustCompile(`import\s+([A-Za-z_][A-Za-z0-9_]*)\s+from\s+["']([^"']+)["']`)
	rePyFromImport  = regexp.MustCompile(`(?m)^\s*from\s+([A-Za-z0-9_.]+)\s+import\s+([^\n#]+)`)
	rePyModImport   = regexp.MustCompile(`(?m)^\s*import\s+([A-Za-z0-9_.]+)(?:\s+as\s+([A-Za-z_][A-Za-z0-9_]*))?`)
	reGoImportLine  = regexp.MustCompile(`(?m)(?:^|\s)(?:([A-Za-z_][A-Za-z0-9_]*)\s+)?"([^"]+)"`)
)

func parseFileImportBindings(file model.FileSummary, fileLang string, source []byte) fileImportBindings {
	b := fileImportBindings{
		rawImports:    file.Imports,
		moduleAliases: map[string]string{},
		directSymbols: map[string][]string{},
	}
	text := string(source)

	for _, imp := range file.Imports {
		imp = strings.TrimSpace(imp)
		if imp == "" {
			continue
		}
		alias := lastPathSegment(imp)
		if alias != "" {
			b.moduleAliases[alias] = imp
		}
	}

	switch fileLang {
	case "javascript", "typescript":
		for _, m := range reJSNamedImport.FindAllStringSubmatch(text, -1) {
			mod := strings.TrimSpace(m[2])
			for _, part := range strings.Split(m[1], ",") {
				part = strings.TrimSpace(part)
				if part == "" {
					continue
				}
				fields := strings.Fields(part)
				sym := fields[0]
				if len(fields) >= 3 && fields[1] == "as" {
					sym = fields[2]
				}
				b.directSymbols[sym] = append(b.directSymbols[sym], mod)
			}
		}
		for _, m := range reJSNSImport.FindAllStringSubmatch(text, -1) {
			b.moduleAliases[strings.TrimSpace(m[1])] = strings.TrimSpace(m[2])
		}
		for _, m := range reJSDefImport.FindAllStringSubmatch(text, -1) {
			name := strings.TrimSpace(m[1])
			mod := strings.TrimSpace(m[2])
			b.moduleAliases[name] = mod
			b.directSymbols[name] = append(b.directSymbols[name], mod)
		}
	case "python":
		for _, m := range rePyFromImport.FindAllStringSubmatch(text, -1) {
			mod := strings.TrimSpace(m[1])
			rawList := strings.Trim(strings.TrimSpace(m[2]), "()")
			for _, part := range strings.Split(rawList, ",") {
				part = strings.TrimSpace(part)
				if part == "" {
					continue
				}
				fields := strings.Fields(part)
				sym := fields[0]
				if len(fields) >= 3 && fields[1] == "as" {
					sym = fields[2]
				}
				b.directSymbols[sym] = append(b.directSymbols[sym], mod)
			}
		}
		for _, m := range rePyModImport.FindAllStringSubmatch(text, -1) {
			mod := strings.TrimSpace(m[1])
			alias := strings.TrimSpace(m[2])
			if alias == "" {
				alias = lastPathSegment(strings.ReplaceAll(mod, ".", "/"))
			}
			if alias != "" {
				b.moduleAliases[alias] = mod
			}
		}
	case "go":
		for _, m := range reGoImportLine.FindAllStringSubmatch(text, -1) {
			alias := strings.TrimSpace(m[1])
			imp := strings.TrimSpace(m[2])
			if alias == "" {
				alias = lastPathSegment(imp)
			}
			if alias != "" && alias != "_" && alias != "." {
				b.moduleAliases[alias] = imp
			}
		}
	}
	return b
}

func matchReferenceToTarget(
	relPath string,
	fileLang string,
	refCtx referenceContext,
	imports fileImportBindings,
	cands []renameTarget,
	targets renameTargets,
	opts Options,
) (renameTarget, bool) {
	fileDir := packageFromFilePath(relPath)

	var matched []renameTarget
	for _, target := range cands {
		if target.language != "" && fileLang != "" && target.language != fileLang {
			continue
		}
		sameFile := relPath == target.file
		sameDir := fileDir == target.dir
		if !sameDir && !opts.CrossPackageCallsites {
			continue
		}

		switch {
		case target.symbol.Kind == "method_definition" || target.receiver != "":
			if !matchMethodReference(relPath, fileDir, sameFile, sameDir, refCtx, imports, target, targets) {
				continue
			}
		default:
			if !matchFunctionOrTypeReference(relPath, fileLang, fileDir, sameFile, sameDir, refCtx, imports, target, targets) {
				continue
			}
		}
		matched = append(matched, target)
	}

	if len(matched) == 1 {
		return matched[0], true
	}
	// If multiple targets matched (e.g. selector intentionally matched multiple
	// declarations with the same name), prefer same-file then same-dir.
	if len(matched) > 1 {
		for _, t := range matched {
			if t.file == relPath {
				return t, true
			}
		}
		for _, t := range matched {
			if t.dir == fileDir {
				return t, true
			}
		}
		return matched[0], true
	}
	return renameTarget{}, false
}

func matchMethodReference(
	relPath, fileDir string,
	sameFile, sameDir bool,
	refCtx referenceContext,
	imports fileImportBindings,
	target renameTarget,
	targets renameTargets,
) bool {
	// If target has a receiver/owner class, verify receiver/qualifier ownership.
	if target.receiver != "" {
		if refCtx.isSelf {
			return refCtx.enclosingClass == target.receiver && (sameFile || sameDir)
		}
		if refCtx.isQualified {
			if refCtx.qualifierType != "" {
				if normalizeRefactorReceiver(refCtx.qualifierType) != target.receiver {
					return false
				}
				return sameFile || sameDir || fileImportsTarget(imports, target)
			}
			// Qualifier is a known imported module/package alias -> package function call, not a method call.
			if _, isModAlias := imports.moduleAliases[refCtx.qualifier]; isModAlias {
				return false
			}
			// Dynamic/untyped receiver (e.g. untyped `x.Run()`): fail safe whenever any
			// other type also defines a method with the same name or the file is outside
			// the target's defining package/module.
			if len(targets.nonTargetMethodOwners[target.symbol.Name]) > 0 {
				return false
			}
			return sameFile || (sameDir && fileImportsOrMentionsType(imports, target))
		}
		// Unqualified bare call `Run()` is only a method call when inside the owning class
		// and not shadowed by a standalone function of the same name.
		if refCtx.enclosingClass != target.receiver {
			return false
		}
		if targets.nonTargetFuncFiles[target.symbol.Name][relPath] {
			return false
		}
		return sameFile || sameDir
	}

	// Method without an inferred receiver: require qualified access in same file/dir
	// and fail safe if another owner defines the same method name.
	if !refCtx.isQualified {
		return false
	}
	if len(targets.nonTargetMethodOwners[target.symbol.Name]) > 0 {
		return false
	}
	return sameFile || sameDir
}

func matchFunctionOrTypeReference(
	relPath, fileLang, fileDir string,
	sameFile, sameDir bool,
	refCtx referenceContext,
	imports fileImportBindings,
	target renameTarget,
	targets renameTargets,
) bool {
	if refCtx.isQualified {
		// Qualified reference `qual.Name`: ONLY match when `qual` is a verified
		// import alias pointing to target's package/module. This prevents blind
		// renaming of unrelated method calls like `worker.Run()` or `f.Close()`.
		modSpec, ok := imports.moduleAliases[refCtx.qualifier]
		if !ok {
			return false
		}
		return importMatchesTarget(modSpec, target)
	}

	// Unqualified reference `Name()` or `Name`.
	if sameFile {
		// Check if shadowed inside an unrelated class method if target is standalone.
		return true
	}

	// Different file: never match if this file defines its own non-target function/type
	// with the same name.
	if targets.nonTargetFuncFiles[target.symbol.Name][relPath] {
		return false
	}

	if sameDir && isDirectoryScopedLanguage(fileLang) {
		return true
	}

	// Module-per-file languages (JS/TS/Python/Rust/Ruby/PHP) or cross-package calls:
	// require an explicit direct import of the target symbol from target's module.
	specs := imports.directSymbols[target.symbol.Name]
	for _, spec := range specs {
		if importMatchesTarget(spec, target) {
			return true
		}
	}
	return false
}

func isDirectoryScopedLanguage(lang string) bool {
	switch lang {
	case "go", "java", "c_sharp", "kotlin", "swift", "scala":
		return true
	default:
		return false
	}
}

func fileImportsTarget(imports fileImportBindings, target renameTarget) bool {
	for _, imp := range imports.rawImports {
		if importMatchesTarget(imp, target) {
			return true
		}
	}
	for _, mod := range imports.moduleAliases {
		if importMatchesTarget(mod, target) {
			return true
		}
	}
	for _, specs := range imports.directSymbols {
		for _, spec := range specs {
			if importMatchesTarget(spec, target) {
				return true
			}
		}
	}
	return false
}

func fileImportsOrMentionsType(imports fileImportBindings, target renameTarget) bool {
	if specs := imports.directSymbols[target.receiver]; len(specs) > 0 {
		return true
	}
	return fileImportsTarget(imports, target)
}

func importMatchesTarget(spec string, target renameTarget) bool {
	normSpec := strings.ToLower(strings.TrimSpace(strings.ReplaceAll(spec, "\\", "/")))
	normSpec = strings.Trim(normSpec, `"'`)
	if normSpec == "" {
		return false
	}
	// Strip known source extension if present.
	for _, ext := range []string{".ts", ".tsx", ".js", ".jsx", ".mjs", ".cjs", ".py"} {
		normSpec = strings.TrimSuffix(normSpec, ext)
	}
	// Normalize Python dot-separated module paths (e.g. pkg.worker -> pkg/worker).
	dotAsSlash := strings.ReplaceAll(strings.TrimLeft(normSpec, "."), ".", "/")
	dotAsSlash = strings.TrimLeft(dotAsSlash, "/")

	targetNoExt := strings.ToLower(strings.TrimSuffix(target.file, filepath.Ext(target.file)))
	targetDir := strings.ToLower(target.dir)
	targetStem := strings.ToLower(target.moduleStem)
	targetDirBase := strings.ToLower(target.dirBase)

	if normSpec == targetNoExt || dotAsSlash == targetNoExt {
		return true
	}
	if targetDir != "." && targetDir != "" {
		if normSpec == targetDir || dotAsSlash == targetDir ||
			strings.HasSuffix(normSpec, "/"+targetDir) || strings.HasSuffix(dotAsSlash, "/"+targetDir) {
			return true
		}
		if strings.HasSuffix(normSpec, "/"+targetNoExt) || strings.HasSuffix(dotAsSlash, "/"+targetNoExt) {
			return true
		}
	}
	lastSeg := lastPathSegment(dotAsSlash)
	if lastSeg == "" {
		lastSeg = lastPathSegment(normSpec)
	}
	if targetStem != "" && lastSeg == targetStem {
		return true
	}
	if targetDirBase != "" && lastSeg == targetDirBase {
		return true
	}
	return false
}

func lastPathSegment(p string) string {
	p = strings.TrimSpace(strings.ReplaceAll(p, "\\", "/"))
	p = strings.TrimRight(p, "/")
	if p == "" {
		return ""
	}
	if idx := strings.LastIndex(p, "/"); idx >= 0 {
		return p[idx+1:]
	}
	return p
}

func fileModuleStem(relPath string) string {
	base := filepath.Base(relPath)
	ext := filepath.Ext(base)
	return strings.TrimSuffix(base, ext)
}

func canonicalRefactorLang(lang string) string {
	switch strings.ToLower(strings.TrimSpace(lang)) {
	case "tsx", "ts":
		return "typescript"
	case "jsx", "js":
		return "javascript"
	default:
		return strings.ToLower(strings.TrimSpace(lang))
	}
}

func normalizeRefactorReceiver(receiver string) string {
	s := strings.TrimSpace(receiver)
	if s == "" {
		return ""
	}
	if idx := strings.IndexAny(s, "[<"); idx >= 0 {
		s = strings.TrimSpace(s[:idx])
	}
	parts := strings.Fields(s)
	if len(parts) == 0 {
		return ""
	}
	return strings.TrimLeft(parts[len(parts)-1], "*&")
}

func declarationKindMatches(symKind, tagKind string) bool {
	if symKind == tagKind {
		return true
	}
	if tagKind == "type_definition" {
		switch symKind {
		case "class_definition", "interface_definition", "struct_definition", "enum_definition", "trait_definition", "type_definition":
			return true
		}
	}
	return false
}

func appendUnmatchedTargets(targets renameTargets, targetMatched map[string]bool, newName string, report *Report) {
	for _, tgts := range targets.byFile {
		for _, target := range tgts {
			if targetMatched[targetMatchKey(target.symbol)] {
				continue
			}
			report.Edits = append(report.Edits, Edit{
				File:     target.symbol.File,
				Kind:     target.symbol.Kind,
				Category: "declaration",
				OldName:  target.symbol.Name,
				NewName:  newName,
				Line:     target.symbol.StartLine,
				Column:   1,
				Skipped:  true,
				SkipNote: "declaration tag not found in source",
			})
		}
	}
}

func applyPlannedEdits(root string, plannedByFile map[string][]Edit, absByFile map[string]string, sourceByFile map[string][]byte, opts Options, report *Report) error {
	report.PlannedEdits = report.PlannedDeclEdits + report.PlannedUseEdits
	fileKeys := make([]string, 0, len(plannedByFile))
	for file := range plannedByFile {
		fileKeys = append(fileKeys, file)
	}
	sort.Strings(fileKeys)

	editIndexesByFile := map[string][]int{}
	for _, relPath := range fileKeys {
		edits := append([]Edit(nil), plannedByFile[relPath]...)
		sort.Slice(edits, func(i, j int) bool {
			if edits[i].Offset == edits[j].Offset {
				return edits[i].Category < edits[j].Category
			}
			return edits[i].Offset < edits[j].Offset
		})

		for _, edit := range edits {
			report.Edits = append(report.Edits, edit)
			editIndexesByFile[relPath] = append(editIndexesByFile[relPath], len(report.Edits)-1)
		}

		if len(edits) == 0 {
			continue
		}
		updated, applied, err := applySourceEdits(sourceByFile[relPath], edits)
		if err != nil {
			return err
		}
		if applied == 0 {
			continue
		}
		if diff, ok := buildFileDiff(relPath, sourceByFile[relPath], updated); ok {
			report.Diffs = append(report.Diffs, diff)
		}
		if !opts.Write {
			continue
		}
		if err := writeFileAtomicPreserveMode(root, absByFile[relPath], updated); err != nil {
			return err
		}
		report.ChangedFiles++
		report.AppliedEdits += applied
		for _, idx := range editIndexesByFile[relPath] {
			report.Edits[idx].Applied = true
		}
	}
	return nil
}

func sortReportEdits(report *Report) {
	sort.Slice(report.Edits, func(i, j int) bool {
		if report.Edits[i].File == report.Edits[j].File {
			if report.Edits[i].Line == report.Edits[j].Line {
				if report.Edits[i].Column == report.Edits[j].Column {
					return report.Edits[i].Category < report.Edits[j].Category
				}
				return report.Edits[i].Column < report.Edits[j].Column
			}
			return report.Edits[i].Line < report.Edits[j].Line
		}
		return report.Edits[i].File < report.Edits[j].File
	})
}

func treeSitterTagger(entry grammars.LangEntry, cache map[string]*gotreesitter.Tagger) (*gotreesitter.Tagger, error) {
	if tg, ok := cache[entry.Name]; ok {
		return tg, nil
	}
	if entry.Language == nil {
		return nil, fmt.Errorf("language loader unavailable for %s", entry.Name)
	}
	lang := entry.Language()
	if lang == nil {
		return nil, fmt.Errorf("language unavailable for %s", entry.Name)
	}

	var options []gotreesitter.TaggerOption
	if entry.TokenSourceFactory != nil {
		factory := entry.TokenSourceFactory
		options = append(options, gotreesitter.WithTaggerTokenSourceFactory(func(source []byte) gotreesitter.TokenSource {
			return factory(source, lang)
		}))
	}

	tagger, err := gotreesitter.NewTagger(lang, entry.TagsQuery, options...)
	if err != nil {
		return nil, err
	}
	cache[entry.Name] = tagger
	return tagger, nil
}

func appendPlannedEdit(plannedByFile map[string][]Edit, seen map[string]bool, edit Edit) bool {
	key := editKey(edit)
	if seen[key] {
		return false
	}
	seen[key] = true
	plannedByFile[edit.File] = append(plannedByFile[edit.File], edit)
	return true
}

func declarationKindFromTag(tagKind string) (string, bool) {
	if !strings.HasPrefix(tagKind, "definition.") {
		return "", false
	}
	switch strings.TrimPrefix(tagKind, "definition.") {
	case "function", "constructor":
		return "function_definition", true
	case "method":
		return "method_definition", true
	default:
		return "type_definition", true
	}
}

func targetMatchKey(symbol model.Symbol) string {
	return symbol.File + "|" + symbol.Kind + "|" + symbol.Name + "|" + strconv.Itoa(symbol.StartLine)
}

func languageEntriesByExt() map[string]grammars.LangEntry {
	entries := grammars.AllLanguages()
	byExt := make(map[string]grammars.LangEntry, len(entries))
	for _, entry := range entries {
		if entry.Language == nil {
			continue
		}
		for _, ext := range entry.Extensions {
			normalized := strings.ToLower(strings.TrimSpace(ext))
			if normalized == "" {
				continue
			}
			if normalized[0] != '.' {
				normalized = "." + normalized
			}
			if _, exists := byExt[normalized]; exists {
				continue
			}
			byExt[normalized] = entry
		}
	}
	return byExt
}
