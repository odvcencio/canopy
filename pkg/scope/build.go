package scope

import (
	"embed"
	"fmt"
	"sort"
	"strings"
	"sync"

	"github.com/odvcencio/gotreesitter"
	"m31labs.dev/canopy/pkg/facts"
)

//go:embed rules/*.scm
var rulesFS embed.FS

// Rules holds a compiled scope query for a language.
type Rules struct {
	Language string
	Query    *gotreesitter.Query
}

// rulesCacheKey identifies a compiled query by language name and grammar
// instance, so distinct *Language values for the same name never share a
// query compiled against a different grammar.
type rulesCacheKey struct {
	langName string
	lang     *gotreesitter.Language
}

var (
	// rulesCache holds compiled .scm queries shared across files and
	// BuildFromIndex calls, keyed by rulesCacheKey.
	rulesCache sync.Map // map[rulesCacheKey]*Rules
	// factProgramCache holds compiled heritage/import extractors, keyed by
	// the exact *gotreesitter.Language the program was compiled against
	// (FactProgram.Extract rejects trees built with any other instance).
	factProgramCache sync.Map // map[*gotreesitter.Language]*facts.FactProgram
)

// LoadRules loads and compiles the .scm scope rules for a language.
// Successful compiles are cached (per language name and grammar instance)
// in a sync.Map, so repeated calls for the same language — one per file in
// BuildFromIndex / the parser feed — reuse a single compiled query instead
// of recompiling it. The returned *Rules is shared and must be treated as
// read-only; gotreesitter.Query.Exec creates a fresh cursor per call.
func LoadRules(langName string, lang *gotreesitter.Language) (*Rules, error) {
	key := rulesCacheKey{langName: langName, lang: lang}
	if cached, ok := rulesCache.Load(key); ok {
		return cached.(*Rules), nil
	}
	data, err := rulesFS.ReadFile("rules/" + langName + ".scm")
	if err != nil {
		return nil, fmt.Errorf("scope rules not found for %s: %w", langName, err)
	}
	q, err := gotreesitter.NewQuery(string(data), lang)
	if err != nil {
		return nil, fmt.Errorf("compile scope rules for %s: %w", langName, err)
	}
	rules := &Rules{Language: langName, Query: q}
	if actual, loaded := rulesCache.LoadOrStore(key, rules); loaded {
		return actual.(*Rules), nil
	}
	return rules, nil
}

// cachedFactProgram returns the shared FactProgram compiled for
// FactHeritage|FactImports against lang, compiling and caching it on first
// use. It returns nil when lang is nil or compilation fails, in which case
// BuildFileScope simply keeps its .scm-only results. FactProgram.Extract
// only reads the compiled program, so concurrent extractions with separate
// destinations are safe.
func cachedFactProgram(lang *gotreesitter.Language) *facts.FactProgram {
	if lang == nil {
		return nil
	}
	if cached, ok := factProgramCache.Load(lang); ok {
		return cached.(*facts.FactProgram)
	}
	program, err := facts.NewFactProgram(lang, facts.FactHeritage|facts.FactImports)
	if err != nil {
		return nil
	}
	if actual, loaded := factProgramCache.LoadOrStore(lang, program); loaded {
		return actual.(*facts.FactProgram)
	}
	return program
}

// defKey identifies a definition by name and position, used to deduplicate
// overlapping query patterns that match the same AST node.
type defKey struct {
	name     string
	startRow uint32
	startCol uint32
}

// BuildFileScope constructs a scope tree from a parse tree using scope rules.
//
// Besides the .scm captures, the cached facts.FactProgram for
// FactHeritage|FactImports runs on the same tree and its results are merged
// into the scope: heritage rows populate Definition.BaseClasses (joined to
// the child definition by declaration span/name) and import rows enrich the
// DefImport definitions captured by the .scm rules. The fact program is
// cached per language (see cachedFactProgram), so files of a language that
// has already been seen pay no recompilation cost. When rules is nil the
// .scm pass is skipped but heritage/import facts are still merged.
func BuildFileScope(
	tree *gotreesitter.Tree,
	lang *gotreesitter.Language,
	src []byte,
	rules *Rules,
	path string,
) *Scope {
	root := NewScope(ScopeFile, nil)
	if tree == nil {
		return root
	}

	if rules != nil && rules.Query != nil && tree.RootNode() != nil {
		seen := make(map[defKey]bool)

		cursor := rules.Query.Exec(tree.RootNode(), effectiveLang(tree, lang), src)
		for {
			match, ok := cursor.NextMatch()
			if !ok {
				break
			}
			processMatch(match, root, src, path, seen)
		}
	}

	mergeFactSet(root, tree, lang, src, path)
	return root
}

// effectiveLang returns the language the tree was built with, preferring
// the explicit lang argument when present.
func effectiveLang(tree *gotreesitter.Tree, lang *gotreesitter.Language) *gotreesitter.Language {
	if lang != nil {
		return lang
	}
	if tree != nil {
		return tree.Language()
	}
	return nil
}

// mergeFactSet runs the cached heritage/import fact program on tree and
// merges the results into root. src is the source the scope locations were
// built from (normally tree.Source()); byte offsets from facts are mapped
// through it to join heritage rows to definitions. A nil/incompatible tree
// or a language with no fact operations leaves root unchanged.
func mergeFactSet(root *Scope, tree *gotreesitter.Tree, lang *gotreesitter.Language, src []byte, path string) {
	if root == nil || tree == nil || tree.RootNode() == nil {
		return
	}
	effLang := effectiveLang(tree, lang)
	if effLang == nil {
		return
	}
	program := cachedFactProgram(effLang)
	if program == nil {
		return
	}
	set := program.Extract(tree)
	if len(set.Heritage) == 0 && len(set.Imports) == 0 {
		return
	}
	effSrc := src
	if len(effSrc) == 0 {
		effSrc = tree.Source()
	}
	offsets := lineStartOffsets(effSrc)
	mergeHeritage(root, set.Heritage, effSrc, offsets, path)
	mergeImports(root, set.Imports, offsets)
}

// lineStartOffsets returns the byte offset at which each 1-based line of
// src starts: offsets[line-1] is the start of line.
func lineStartOffsets(src []byte) []uint32 {
	offsets := []uint32{0}
	for i, b := range src {
		if b == '\n' {
			offsets = append(offsets, uint32(i+1))
		}
	}
	return offsets
}

// byteOffsetOf converts a 1-based line / byte-column location (as stored
// in Definition.Loc by nodeLocation) back to a byte offset in src.
// ok is false when the location falls outside offsets/src.
func byteOffsetOf(offsets []uint32, loc Location) (uint32, bool) {
	if loc.StartLine < 1 || loc.StartLine > len(offsets) || loc.StartCol < 0 {
		return 0, false
	}
	off := offsets[loc.StartLine-1] + uint32(loc.StartCol)
	// offsets only ever grow by line length; a column past the next line
	// start (or past EOF on the last line) means the loc did not come
	// from this source.
	if loc.StartLine < len(offsets) && off >= offsets[loc.StartLine] {
		return 0, false
	}
	return off, true
}

// locationOfByte converts a byte offset in src to a Location, inverting
// byteOffsetOf: lines are 1-based and columns are byte columns.
func locationOfByte(offsets []uint32, src []byte, off uint32, path string) Location {
	if off > uint32(len(src)) {
		off = uint32(len(src))
	}
	// First line start greater than off, minus one, is off's line.
	line := sort.Search(len(offsets), func(i int) bool { return offsets[i] > off })
	if line == 0 {
		line = 1
	}
	return Location{
		File:      path,
		StartLine: line,
		EndLine:   line,
		StartCol:  int(off - offsets[line-1]),
		EndCol:    int(off - offsets[line-1]),
	}
}

// addDefDedup adds a definition to the scope, deduplicating by name and position.
// Imports get one extra merge: a plain import pattern and an aliased import
// pattern can both match the same specifier (same location and path,
// different captured names). They must collapse to a single DefImport whose
// name is the alias when an alias was captured.
func addDefDedup(fileScope *Scope, def Definition, seen map[defKey]bool) {
	if def.Kind == DefImport {
		for i := range fileScope.Defs {
			existing := &fileScope.Defs[i]
			if existing.Kind != DefImport {
				continue
			}
			if existing.Loc.StartLine != def.Loc.StartLine || existing.Loc.StartCol != def.Loc.StartCol {
				continue
			}
			if existing.ImportPath != "" && def.ImportPath != "" && existing.ImportPath != def.ImportPath {
				continue
			}
			// Same import specifier seen again: keep the alias name and
			// any structured import metadata from the aliased capture.
			if alias, ok := GetMeta[string](&def, "import.alias"); ok && alias != "" {
				existing.Name = alias
				SetMeta(existing, "import.alias", alias)
			}
			if existing.ImportPath == "" {
				existing.ImportPath = def.ImportPath
			}
			return
		}
	}
	sp := defKey{
		name:     def.Name,
		startRow: uint32(def.Loc.StartLine),
		startCol: uint32(def.Loc.StartCol),
	}
	if seen[sp] {
		return
	}
	seen[sp] = true
	fileScope.AddDef(def)
}

// capData holds the extracted string data from a single capture,
// decoupled from tree-sitter nodes so tests can construct them directly.
type capData struct {
	name string
	text string
	loc  Location
}

func processMatch(
	match gotreesitter.QueryMatch,
	fileScope *Scope,
	src []byte,
	path string,
	seen map[defKey]bool,
) {
	// Extract capture data from tree-sitter nodes into plain structs.
	caps := make([]capData, len(match.Captures))
	for i, cap := range match.Captures {
		caps[i] = capData{
			name: cap.Name,
			text: cap.Node.Text(src),
			loc:  nodeLocation(cap.Node, path),
		}
	}
	processCaptures(fileScope, caps, seen)
}

// processCaptures handles all capture logic using plain string data,
// allowing both real tree-sitter matches and test-constructed data.
//
// "Attach to the most recent def" captures (return types, parameter and
// field types, base classes, ref members) are deferred until every def
// capture in the same match has been processed, then applied to the
// def named by their sibling capture in that match when present, else
// to the most recent def of the expected kind. Capture order within a
// match is not guaranteed by the query engine, so immediate attachment
// could run before the def capture it belongs to.
func processCaptures(fileScope *Scope, caps []capData, seen map[defKey]bool) {
	type deferredAttach struct {
		kind    string
		text    string
		sibling *capData
	}
	var deferred []deferredAttach
	deferAttach := func(kind, text string, siblingNames ...string) {
		var sib *capData
		for i := range caps {
			for _, sn := range siblingNames {
				if caps[i].name == sn {
					sib = &caps[i]
					break
				}
			}
			if sib != nil {
				break
			}
		}
		deferred = append(deferred, deferredAttach{kind: kind, text: text, sibling: sib})
	}

	for _, c := range caps {
		name := c.name
		text := c.text
		loc := c.loc

		switch {
		case name == "def.function":
			addDefDedup(fileScope, Definition{
				Name: text,
				Kind: DefFunction,
				Loc:  loc,
			}, seen)

		case name == "def.method":
			addDefDedup(fileScope, Definition{
				Name: text,
				Kind: DefMethod,
				Loc:  loc,
			}, seen)

		case name == "def.variable" || name == "def.variable.notype":
			addDefDedup(fileScope, Definition{
				Name: text,
				Kind: DefVariable,
				Loc:  loc,
			}, seen)

		case name == "def.variable.type":
			deferAttach(name, text, "def.variable", "def.variable.notype")

		case name == "def.constant":
			addDefDedup(fileScope, Definition{
				Name: text,
				Kind: DefConstant,
				Loc:  loc,
			}, seen)

		case name == "def.type":
			addDefDedup(fileScope, Definition{
				Name: text,
				Kind: DefType,
				Loc:  loc,
			}, seen)

		case name == "def.class":
			addDefDedup(fileScope, Definition{
				Name: text,
				Kind: DefClass,
				Loc:  loc,
			}, seen)

		case name == "def.interface":
			addDefDedup(fileScope, Definition{
				Name: text,
				Kind: DefInterface,
				Loc:  loc,
			}, seen)

		case name == "def.import":
			addDefDedup(fileScope, Definition{
				Name: text,
				Kind: DefImport,
				Loc:  loc,
			}, seen)

		case name == "def.param":
			addDefDedup(fileScope, Definition{
				Name: text,
				Kind: DefParam,
				Loc:  loc,
			}, seen)

		case name == "def.import.path":
			// An aliased-import pattern may capture the alias alongside
			// the path in the same match; the alias is the local name.
			impName := importName(text)
			var impMeta map[string]any
			for _, sibling := range caps {
				if sibling.name == "def.import.alias" && sibling.text != "" {
					impName = sibling.text
					impMeta = map[string]any{"import.alias": sibling.text}
					break
				}
			}
			addDefDedup(fileScope, Definition{
				Name:       impName,
				Kind:       DefImport,
				ImportPath: text,
				Loc:        loc,
				Metadata:   impMeta,
			}, seen)

		case name == "def.import.alias":
			// Will be followed by def.import.aliased.path in same match

		case name == "def.import.aliased.path":
			// Find the alias capture in this same match
			alias := ""
			for _, sibling := range caps {
				if sibling.name == "def.import.alias" {
					alias = sibling.text
					break
				}
			}
			def := Definition{
				Name:       alias,
				Kind:       DefImport,
				ImportPath: text,
				Loc:        loc,
			}
			if alias != "" {
				SetMeta(&def, "import.alias", alias)
			}
			addDefDedup(fileScope, def, seen)

		case name == "def.function.return":
			deferAttach(name, text, "def.function", "def.method")

		case name == "def.method.receiver":
			deferAttach(name, text, "def.method")

		case name == "def.class.extends" || name == "def.interface.extends" || name == "def.type.extends":
			// BaseClasses from .scm are stored cleaned (annotations,
			// type arguments and constructor arguments stripped) so
			// they compare equal to facts ParentName values merged in
			// BuildFileScope, which is authoritative when the
			// most-recent-def heuristic misses.
			deferAttach(name, cleanBaseName(text), "def.class", "def.interface", "def.type")

		case name == "def.field":
			addDefDedup(fileScope, Definition{
				Name: text,
				Kind: DefField,
				Loc:  loc,
			}, seen)

		case name == "def.field.type":
			deferAttach(name, text, "def.field")

		case name == "def.param.type":
			deferAttach(name, text, "def.param")

		case name == "ref.operand":
			fileScope.AddRef(Ref{
				Name: text,
				Loc:  loc,
			})

		case name == "ref.member":
			deferAttach(name, text)

		case name == "ref.call" || name == "ref":
			fileScope.AddRef(Ref{
				Name: text,
				Loc:  loc,
			})
		}
	}

	for _, att := range deferred {
		applyDeferredAttach(fileScope, att.kind, att.text, att.sibling)
	}
}

// applyDeferredAttach applies one deferred "attach to def" capture after
// its match's def captures have been processed. The sibling capture (the
// def name in the same match) identifies the target by name+location
// when present; otherwise the most recent def of an expected kind wins.
func applyDeferredAttach(fileScope *Scope, kind, text string, sibling *capData) {
	targetFor := func(fallbackKinds ...string) *Definition {
		if sibling != nil {
			if d := defForSibling(fileScope, sibling); d != nil {
				return d
			}
		}
		return lastDefOfKinds(fileScope, fallbackKinds...)
	}
	switch kind {
	case "def.function.return":
		if d := targetFor(DefFunction, DefMethod); d != nil && (d.Kind == DefFunction || d.Kind == DefMethod) {
			d.ReturnType = text
		}
	case "def.method.receiver":
		if d := targetFor(DefMethod); d != nil && d.Kind == DefMethod {
			d.Receiver = text
		}
	case "def.variable.type":
		if d := targetFor(DefVariable); d != nil && d.Kind == DefVariable {
			d.TypeAnnot = text
		}
	case "def.field.type":
		if d := targetFor(DefField); d != nil && d.Kind == DefField {
			d.TypeAnnot = text
		}
	case "def.param.type":
		if d := targetFor(DefParam); d != nil && d.Kind == DefParam {
			d.TypeAnnot = text
		}
	case "def.class.extends", "def.interface.extends", "def.type.extends":
		if d := targetFor(DefClass, DefInterface, DefType); d != nil &&
			(d.Kind == DefClass || d.Kind == DefInterface || d.Kind == DefType) {
			addBaseClass(d, text)
		}
	case "ref.member":
		if len(fileScope.Refs) > 0 {
			fileScope.Refs[len(fileScope.Refs)-1].Member = text
		}
	}
}

// defForSibling finds the definition created for a sibling def capture
// in the same match, by name and start location.
func defForSibling(fileScope *Scope, sibling *capData) *Definition {
	if sibling == nil {
		return nil
	}
	for i := range fileScope.Defs {
		d := &fileScope.Defs[i]
		if d.Name == sibling.text &&
			d.Loc.StartLine == sibling.loc.StartLine &&
			d.Loc.StartCol == sibling.loc.StartCol {
			return d
		}
	}
	return nil
}

// lastDefOfKinds returns the most recently added definition whose kind
// is one of kinds, or nil.
func lastDefOfKinds(fileScope *Scope, kinds ...string) *Definition {
	for i := len(fileScope.Defs) - 1; i >= 0; i-- {
		for _, k := range kinds {
			if fileScope.Defs[i].Kind == k {
				return &fileScope.Defs[i]
			}
		}
	}
	return nil
}

func nodeLocation(node *gotreesitter.Node, path string) Location {
	sp := node.StartPoint()
	ep := node.EndPoint()
	return Location{
		File:      path,
		StartLine: int(sp.Row) + 1,
		EndLine:   int(ep.Row) + 1,
		StartCol:  int(sp.Column),
		EndCol:    int(ep.Column),
	}
}

// importName extracts the local package name from an import path like
// `"fmt"`, "example.com/foo" or "kotlin.collections.List": the last
// path segment, with any dotted prefix stripped. A trailing wildcard
// ("pkg.*") names the segment before the star.
func importName(path string) string {
	path = strings.TrimSpace(strings.Trim(path, "\"'`"))
	path = strings.TrimSuffix(path, ".*")
	if i := strings.LastIndex(path, "/"); i >= 0 {
		path = path[i+1:]
	}
	if i := strings.LastIndex(path, "."); i >= 0 && i+1 < len(path) {
		path = path[i+1:]
	}
	return path
}

// cleanBaseName reduces a written base/super type to its clean qualified
// name chain: leading annotations (with arguments) are dropped, type
// arguments are stripped at every nesting level, constructor-call
// arguments and Kotlin `by` delegate expressions are cut off, comments
// are removed, and whitespace around segment dots is normalized away.
// Examples: "@NonNull pkg.Base<String>" -> "pkg.Base",
// "pkg.Outer<A>.Inner<B>(x)" -> "pkg.Outer.Inner", "Base(x)" -> "Base",
// "I by impl" -> "I". It returns "" when nothing name-like remains.
func cleanBaseName(text string) string {
	s := strings.TrimSpace(text)
	if s == "" {
		return ""
	}
	s = stripBlockComments(s)
	// Drop leading annotations: @Name, @pkg.Name, @Name(args), repeatedly.
	for strings.HasPrefix(s, "@") {
		i := 1
		for i < len(s) && (s[i] == '.' || s[i] == '_' || s[i] >= '0' && s[i] <= '9' ||
			s[i] >= 'a' && s[i] <= 'z' || s[i] >= 'A' && s[i] <= 'Z' || s[i] >= 0x80) {
			i++
		}
		s = strings.TrimSpace(s[i:])
		if strings.HasPrefix(s, "(") {
			if end := balancedEnd(s, '('); end > 0 {
				s = strings.TrimSpace(s[end:])
				continue
			}
			break
		}
	}
	// Cut constructor arguments, function-type arrows and Kotlin
	// explicit delegation ("I by impl") at the first top-level marker.
	if idx := indexTopLevel(s, '('); idx >= 0 {
		s = s[:idx]
	}
	if idx := strings.Index(s, "->"); idx >= 0 {
		s = strings.TrimSpace(s[:idx])
	}
	if idx := indexDelegationBy(s); idx >= 0 {
		s = strings.TrimSpace(s[:idx])
	}
	// Strip type arguments at every level.
	s = stripTypeArguments(s)
	s = strings.TrimSpace(s)
	s = strings.TrimLeft(s, "*[]")
	// Normalize whitespace around segment dots ("pkg . Outer . Inner"),
	// then keep only the first whitespace-delimited token chain: any
	// remaining separated word is not part of the type name.
	for {
		prev := s
		s = strings.ReplaceAll(s, " .", ".")
		s = strings.ReplaceAll(s, ". ", ".")
		s = strings.ReplaceAll(s, "\t.", ".")
		s = strings.ReplaceAll(s, ".\t", ".")
		if s == prev {
			break
		}
	}
	if fields := strings.Fields(s); len(fields) > 0 {
		s = fields[0]
	} else {
		s = ""
	}
	parts := strings.Split(s, ".")
	clean := parts[:0]
	for _, part := range parts {
		part = strings.TrimSpace(part)
		part = strings.TrimSuffix(part, "[]")
		part = strings.TrimLeft(part, "*")
		if part != "" {
			clean = append(clean, part)
		}
	}
	return strings.Join(clean, ".")
}

// stripBlockComments removes /* ... */ spans (replaced by a space so
// neighbouring tokens stay separated).
func stripBlockComments(s string) string {
	if !strings.Contains(s, "/*") {
		return s
	}
	var b strings.Builder
	for {
		i := strings.Index(s, "/*")
		if i < 0 {
			b.WriteString(s)
			break
		}
		b.WriteString(s[:i])
		b.WriteByte(' ')
		j := strings.Index(s[i+2:], "*/")
		if j < 0 {
			break
		}
		s = s[i+2+j+2:]
	}
	return b.String()
}

// balancedEnd returns the index just past the bracket matching the opener
// at s[0], or -1 when unbalanced.
func balancedEnd(s string, open byte) int {
	closeByte := byte(')')
	if open == '<' {
		closeByte = '>'
	} else if open == '[' {
		closeByte = ']'
	} else if open == '{' {
		closeByte = '}'
	}
	depth := 0
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case open:
			depth++
		case closeByte:
			depth--
			if depth == 0 {
				return i + 1
			}
		}
	}
	return -1
}

// indexTopLevel returns the index of the first occurrence of marker that
// is not nested inside <...>, (...) or [...], or -1.
func indexTopLevel(s string, marker byte) int {
	angle, paren, bracket := 0, 0, 0
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '<':
			angle++
		case '>':
			if angle > 0 {
				angle--
			}
		case '(':
			if marker == '(' && angle == 0 && paren == 0 && bracket == 0 {
				return i
			}
			paren++
		case ')':
			if paren > 0 {
				paren--
			}
		case '[':
			bracket++
		case ']':
			if bracket > 0 {
				bracket--
			}
		}
	}
	return -1
}

// indexDelegationBy returns the index of a top-level Kotlin "by" keyword
// (whitespace-delimited) in s, or -1.
func indexDelegationBy(s string) int {
	for i := 1; i+1 < len(s); i++ {
		if s[i] == 'b' && s[i+1] == 'y' &&
			(s[i-1] == ' ' || s[i-1] == '\t') &&
			(i+2 >= len(s) || s[i+2] == ' ' || s[i+2] == '\t') {
			return i - 1
		}
	}
	return -1
}

// stripTypeArguments removes every balanced <...> span.
func stripTypeArguments(s string) string {
	if !strings.Contains(s, "<") {
		return s
	}
	var b strings.Builder
	for i := 0; i < len(s); {
		if s[i] == '<' {
			if end := balancedEnd(s[i:], '<'); end > 0 {
				i += end
				continue
			}
		}
		b.WriteByte(s[i])
		i++
	}
	return b.String()
}

// addBaseClass appends base to def.BaseClasses unless an entry that
// cleans to the same qualified name (ignoring annotations, type
// arguments and call arguments) is already present. The entry is stored
// as given; callers pass the cleaned facts ParentName or clean .scm
// captures first.
func addBaseClass(def *Definition, base string) {
	base = strings.TrimSpace(base)
	if def == nil || base == "" {
		return
	}
	norm := cleanBaseName(base)
	if norm == "" {
		norm = base
	}
	for _, existing := range def.BaseClasses {
		if cleanBaseName(existing) == norm {
			return
		}
	}
	def.BaseClasses = append(def.BaseClasses, base)
}

// mergeHeritage populates Definition.BaseClasses from facts heritage
// rows. Each row's parent is HeritageRef.ParentName when present (the
// clean qualified chain without type arguments or annotations),
// falling back to the raw Parent text. Rows are joined to the child
// definition whose name lies inside the row's declaration span
// [StartByte, EndByte) and matches the row name, falling back to the
// first definition with that name; when the .scm pass produced no
// definition for the child at all, one is created from the row span.
func mergeHeritage(root *Scope, refs []facts.HeritageRef, src []byte, offsets []uint32, path string) {
	for _, h := range refs {
		base := strings.TrimSpace(h.ParentName)
		if base == "" {
			base = strings.TrimSpace(h.Parent)
		}
		if base == "" || h.Name == "" {
			continue
		}
		def := findHeritageChild(root, h, offsets)
		if def == nil {
			if h.NodeType == "impl_item" {
				// Do not synthesize a local type definition for `impl Trait for ExternalType`.
				continue
			}
			def = createHeritageChild(root, h, src, offsets, path)
			if def == nil {
				continue
			}
		}
		addBaseClass(def, base)
	}
}

// findHeritageChild locates the definition a heritage row belongs to:
// the first definition (in source order) named h.Name whose name starts
// inside the row's declaration span. Nested declarations with the same
// name are disambiguated by the span: an outer row's span starts before
// the inner name, so the outer (earliest contained) name wins, while an
// inner row's span starts after the outer name and only matches inner.
func findHeritageChild(root *Scope, h facts.HeritageRef, offsets []uint32) *Definition {
	bestIdx := -1
	var bestOff uint32
	for i := range root.Defs {
		if root.Defs[i].Name != h.Name {
			continue
		}
		off, ok := byteOffsetOf(offsets, root.Defs[i].Loc)
		if !ok {
			continue
		}
		if off < h.StartByte || off >= h.EndByte {
			continue
		}
		if bestIdx < 0 || off < bestOff {
			bestIdx, bestOff = i, off
		}
	}
	if bestIdx >= 0 {
		return &root.Defs[bestIdx]
	}
	// Fall back to the first definition with the row's name (covers
	// locations that could not be mapped back to byte offsets).
	for i := range root.Defs {
		if root.Defs[i].Name == h.Name &&
			(root.Defs[i].Kind == DefClass || root.Defs[i].Kind == DefInterface || root.Defs[i].Kind == DefType) {
			return &root.Defs[i]
		}
	}
	for i := range root.Defs {
		if root.Defs[i].Name == h.Name {
			return &root.Defs[i]
		}
	}
	return nil
}

// createHeritageChild synthesizes a definition for a heritage row whose
// child declaration the .scm pass did not capture (for example a Java
// record or a TypeScript abstract class), placing it at the child name
// found inside the row's declaration span.
func createHeritageChild(root *Scope, h facts.HeritageRef, src []byte, offsets []uint32, path string) *Definition {
	kind := DefClass
	switch h.NodeType {
	case "interface_declaration", "trait_item":
		kind = DefInterface
	case "enum_declaration", "record_declaration":
		kind = DefType
	}
	loc := locationOfByte(offsets, src, h.StartByte, path)
	if nameOff := indexNameInSpan(src, h.Name, h.StartByte, h.EndByte); nameOff >= 0 {
		loc = locationOfByte(offsets, src, uint32(nameOff), path)
		loc.EndCol = loc.StartCol + len(h.Name)
		loc.EndLine = loc.StartLine
	}
	root.AddDef(Definition{Name: h.Name, Kind: kind, Loc: loc})
	return &root.Defs[len(root.Defs)-1]
}

// indexNameInSpan returns the byte index of the first whole-word
// occurrence of name in src[start:end], or -1.
func indexNameInSpan(src []byte, name string, start, end uint32) int {
	if start > end || end > uint32(len(src)) || name == "" {
		return -1
	}
	span := string(src[start:end])
	for from := 0; ; {
		idx := strings.Index(span[from:], name)
		if idx < 0 {
			return -1
		}
		idx += from
		beforeOK := idx == 0 || !isIdentByteForName(span[idx-1])
		afterIdx := idx + len(name)
		afterOK := afterIdx >= len(span) || !isIdentByteForName(span[afterIdx])
		if beforeOK && afterOK {
			return int(start) + idx
		}
		from = idx + 1
	}
}

func isIdentByteForName(b byte) bool {
	return b == '_' || b >= '0' && b <= '9' || b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z' || b >= 0x80
}

// mergeImports enriches existing DefImport definitions from .scm passes
// with the structured path/alias facts for the same import. Existing
// fields are preserved unless empty: a Go .scm ImportPath keeps its
// quoted form, while e.g. a Java import gains its dotted path. The
// local name is only adjusted when it currently holds the full import
// path (renamed to the imported name) or the unaliased name of an
// aliased import (renamed to the alias). Package rows are skipped —
// they are not imports and have no .scm DefImport counterpart.
func mergeImports(root *Scope, refs []facts.ImportRef, offsets []uint32) {
	used := make(map[int]bool)
	for _, ref := range refs {
		if ref.Kind == "package" {
			continue
		}
		effective := ref.Alias
		if effective == "" {
			effective = ref.Name
		}
		idx := findImportDef(root, ref, effective, offsets, used)
		if idx < 0 {
			continue
		}
		used[idx] = true
		def := &root.Defs[idx]
		if def.ImportPath == "" && ref.Path != "" {
			def.ImportPath = ref.Path
		}
		if ref.Alias != "" {
			SetMeta(def, "import.alias", ref.Alias)
			if def.Name == ref.Name {
				def.Name = ref.Alias
			}
		}
		if ref.Path != "" {
			SetMeta(def, "import.path", ref.Path)
		}
		if ref.From != "" {
			SetMeta(def, "import.from", ref.From)
		}
		if ref.Static {
			SetMeta(def, "import.static", true)
		}
		if ref.Wildcard {
			SetMeta(def, "import.wildcard", true)
		}
		if !ref.Wildcard && ref.Name != "" && def.Name == ref.Path && ref.Path != "" {
			def.Name = ref.Name
		}
	}
}

// findImportDef scores DefImport candidates for one facts import row
// and returns the best unused index, or -1. Exact local-name matches
// win, then path matches, then span overlap (the definition's location
// inside the import declaration span).
func findImportDef(root *Scope, ref facts.ImportRef, effective string, offsets []uint32, used map[int]bool) int {
	cleanPath := strings.Trim(ref.Path, "\"'`")
	bestIdx, bestScore := -1, 0
	for i := range root.Defs {
		if used[i] {
			continue
		}
		def := &root.Defs[i]
		if def.Kind != DefImport {
			continue
		}
		score := 0
		if effective != "" && def.Name == effective {
			score += 4
		}
		if cleanPath != "" && (strings.Trim(def.ImportPath, "\"'`") == cleanPath || def.Name == cleanPath) {
			score += 3
		}
		if ref.Name != "" && def.Name == ref.Name {
			score += 2
		}
		if off, ok := byteOffsetOf(offsets, def.Loc); ok && off >= ref.StartByte && off < ref.EndByte {
			score += 2
		}
		if score > bestScore {
			bestIdx, bestScore = i, score
		}
	}
	return bestIdx
}
