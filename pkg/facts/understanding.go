package facts

import (
	"strings"

	gotreesitter "github.com/odvcencio/gotreesitter"
	"m31labs.dev/canopy/pkg/facts/internal/declarationfacts"
	"m31labs.dev/canopy/pkg/facts/internal/syntaxfacts"
)

// DefinitionSpan is a compact language-neutral declaration span extracted from
// a syntax tree. Each declared name has its own NameStartByte/NameEndByte.
// Names from one construct can share StartByte/EndByte: those equal ranges
// mean siblings, not a conflict or a parent/child relationship.
type DefinitionSpan struct {
	Lang          string
	Kind          string
	Name          string
	NodeType      string
	StartByte     uint32
	EndByte       uint32
	NameStartByte uint32
	NameEndByte   uint32
}

// DeclarationFact is an opt-in grammar-owned declaration, emitted only into
// FactSet.Declarations. It includes the definition/name byte ranges plus Shape
// ("struct", "interface", "alias", or empty for other defined types) and Container,
// ContainerStartByte, and ContainerEndByte for named members. Kind remains "type"
// on type facts. Embedded marks struct embeddings; their name is the base type
// identifier. Interface embeddings use Kind "embed"; type-set unions,
// approximations and predeclared constraint terms are omitted.
//
// Container is a dotted syntax-owner path for anonymous nested members. Its
// range covers the direct owning type_spec, type_alias, field_declaration or
// package-level var_spec, rather than an ancestor's larger range.
// With AllowAnonymousContainer, Container can be empty while ContainerStartByte
// and ContainerEndByte still identify the enclosing anonymous type.
//
// Type is the explicit source type selected by the declaration rule. Its
// half-open byte range excludes the annotation wrapper. An absent annotation
// leaves Type empty and TypeStartByte and TypeEndByte zero.
//
// Equal StartByte/EndByte ranges from one construct mean sibling declarations,
// not conflicts or a parent/child relationship. Each name keeps its own range.
// Zero metadata means not applicable and is omitted from JSON.
type DeclarationFact = declarationfacts.Fact

// ModifierFact holds the source text and byte range of one explicit modifier.
type ModifierFact = syntaxfacts.ModifierFact

// SignatureFact is an opt-in declared function or method signature. It excludes
// unbound function literals and function types. Named function values can have
// grammar-owned binding rows. Container names a method's receiver base
// type (without pointer or type arguments), or an interface's syntax owner.
// Modifiers lists the modifiers selected by the grammar in source order.
type SignatureFact = syntaxfacts.SignatureFact

// ParameterFact holds one name (empty when unnamed), its exact source type and
// the declaration, name and type ranges. Grouped names share type/declaration
// ranges. Type excludes a variadic ellipsis; Variadic records it. Pointer applies
// only to receivers. An unnamed entry's name range is zero. A parameter with
// no written type has empty Type and zero type ranges. Optional is set for a
// parameter the source marks optional with "?" (TypeScript), never for defaults.
type ParameterFact = syntaxfacts.ParameterFact

// CallArgumentFact holds an argument in source order. CallStartByte/CallEndByte
// join CallRef's range for ordinary calls, independently of FactCalls. JavaScript,
// TypeScript and TSX constructor arguments instead use the new_expression range
// and join a CallRef when FactConstructorCalls is selected. Spread includes the ellipsis
// in its range and retains the wrapper NodeType while Kind describes its operand.
// Calls with no arguments produce no entries.
type CallArgumentFact = syntaxfacts.CallArgumentFact

// CallRef is a compact language-neutral call-site reference extracted from a
// syntax tree. Kind "constructor" denotes an ECMAScript new expression. Dynamic
// constructors retain the site range with an empty name, receiver and name range.
type CallRef struct {
	Lang          string
	Kind          string
	Name          string
	Receiver      string
	NodeType      string
	StartByte     uint32
	EndByte       uint32
	NameStartByte uint32
	NameEndByte   uint32
}

// HeritageRef is a language-neutral inheritance/base-class reference.
// Parent is the written source text of the parent type or expression,
// including any type arguments, any comments inside it and, in Java, type
// annotations such as @B. Java reports the extends and implements lists of
// classes, interfaces, records and enums; it does not report permits.
// ParentNodeType identifies its syntax (e.g. a call); it does not identify
// a resolved symbol. Java leaves ParentNodeType empty.
// HeritageRef is a language-neutral inheritance/base-class reference.
// Parent is the written source text of the parent type or expression,
// including any type arguments, any comments inside it and, in Java, type
// annotations such as @B. ParentName is the clean qualified name chain with
// type arguments and Java annotations stripped (for example Base<T> gives
// Base and pkg.Outer<A>.Inner<B> gives pkg.Outer.Inner); it is empty when
// the parent is not a name chain (for example a Python or JS mixin call).
// ParentNameStartByte and ParentNameEndByte delimit the final identifier
// segment of ParentName, or are zero when ParentName is empty. Existing
// Parent, ParentStartByte and ParentEndByte are unchanged.
// Java reports the extends and implements lists of classes, interfaces,
// records and enums; it does not report permits.
// ParentNodeType identifies its syntax (e.g. a call); it does not identify
// a resolved symbol. Java leaves ParentNodeType empty.
type HeritageRef struct {
	Lang                string
	Kind                string
	Name                string
	Parent              string
	NodeType            string
	StartByte           uint32
	EndByte             uint32
	ParentStartByte     uint32
	ParentEndByte       uint32
	ParentName          string `json:",omitempty"`
	ParentNameStartByte uint32 `json:",omitempty"`
	ParentNameEndByte   uint32 `json:",omitempty"`
	ParentNodeType      string `json:",omitempty"`
}

// ExtractDefinitionSpans returns language-neutral declaration spans for common
// code-understanding workflows. The extractor is intentionally conservative:
// unsupported languages or declaration shapes are skipped rather than guessed.
func ExtractDefinitionSpans(tree *gotreesitter.Tree) []DefinitionSpan {
	if tree == nil || tree.RootNode() == nil || tree.Language() == nil {
		return nil
	}
	lang := tree.Language()
	source := tree.Source()
	var spans []DefinitionSpan
	walkTree(tree.RootNode(), lang, func(n *gotreesitter.Node) bool {
		if span, ok := definitionSpanForNode(n, lang, source); ok {
			spans = append(spans, span)
		}
		return true
	})
	return spans
}

// ExtractCalls returns language-neutral call-site references for common
// code-understanding workflows.
func ExtractCalls(tree *gotreesitter.Tree) []CallRef {
	if tree == nil || tree.RootNode() == nil || tree.Language() == nil {
		return nil
	}
	lang := tree.Language()
	source := tree.Source()
	var refs []CallRef
	walkTree(tree.RootNode(), lang, func(n *gotreesitter.Node) bool {
		if ref, ok := callRefForNode(n, lang, source); ok {
			refs = append(refs, ref)
		}
		return true
	})
	return refs
}

// ExtractHeritage returns language-neutral inheritance/base-class references
// for common code-understanding workflows.
func ExtractHeritage(tree *gotreesitter.Tree) []HeritageRef {
	if tree == nil || tree.RootNode() == nil || tree.Language() == nil {
		return nil
	}
	lang := tree.Language()
	source := tree.Source()
	var refs []HeritageRef
	walkTree(tree.RootNode(), lang, func(n *gotreesitter.Node) bool {
		appendHeritageForNode(n, lang, source, &refs)
		return true
	})
	return refs
}

// EnclosingDefinition returns the nearest definition node that contains
// byteOffset. It uses NodeAtByte and parent links instead of scanning every
// definition span.
func EnclosingDefinition(tree *gotreesitter.Tree, byteOffset uint32) (DefinitionSpan, bool) {
	if tree == nil || tree.Language() == nil {
		return DefinitionSpan{}, false
	}
	lang := tree.Language()
	source := tree.Source()
	for n := tree.NamedNodeAtByte(byteOffset); n != nil; n = n.Parent() {
		if span, ok := definitionSpanForNode(n, lang, source); ok {
			return span, true
		}
	}
	return DefinitionSpan{}, false
}

// EnclosingDefinition returns the nearest definition node that contains
// byteOffset.
func definitionSpanForNode(n *gotreesitter.Node, lang *gotreesitter.Language, source []byte) (DefinitionSpan, bool) {
	if n == nil || lang == nil {
		return DefinitionSpan{}, false
	}
	nodeType := n.Type(lang)
	kind := definitionKind(lang.Name, nodeType)
	if kind == "" {
		return DefinitionSpan{}, false
	}
	nameNode := definitionNameNode(n, lang)
	if nameNode == nil {
		return DefinitionSpan{}, false
	}
	name := strings.TrimSpace(nameNode.Text(source))
	if name == "" {
		return DefinitionSpan{}, false
	}
	return DefinitionSpan{
		Lang:          lang.Name,
		Kind:          kind,
		Name:          name,
		NodeType:      nodeType,
		StartByte:     n.StartByte(),
		EndByte:       n.EndByte(),
		NameStartByte: nameNode.StartByte(),
		NameEndByte:   nameNode.EndByte(),
	}, true
}

func definitionKind(langName, nodeType string) string {
	switch langName {
	case "go":
		switch nodeType {
		case "function_declaration":
			return "function"
		case "method_declaration":
			return "method"
		case "type_spec":
			return "type"
		}
	case "java":
		switch nodeType {
		case "class_declaration":
			return "class"
		case "interface_declaration":
			return "interface"
		case "enum_declaration":
			return "enum"
		case "record_declaration":
			return "record"
		case "method_declaration":
			return "method"
		case "constructor_declaration":
			return "constructor"
		}
	case "kotlin":
		switch nodeType {
		case "class_declaration", "object_declaration":
			return "class"
		case "function_declaration":
			return "function"
		case "type_alias":
			return "type"
		}
	case "rust":
		switch nodeType {
		case "function_item", "function_signature_item":
			return "function"
		case "struct_item", "type_item", "union_item":
			return "type"
		case "enum_item":
			return "enum"
		case "trait_item":
			return "interface"
		}
	case "python", "starlark":
		switch nodeType {
		case "function_definition":
			return "function"
		case "class_definition":
			return "class"
		}
	case "javascript", "typescript", "tsx":
		switch nodeType {
		case "function_declaration":
			return "function"
		case "method_definition":
			return "method"
		case "class_declaration", "abstract_class_declaration":
			return "class"
		case "interface_declaration":
			return "interface"
		}
	}
	return ""
}

func definitionNameNode(n *gotreesitter.Node, lang *gotreesitter.Language) *gotreesitter.Node {
	if child := n.ChildByFieldName("name", lang); child != nil {
		return child
	}
	if lang != nil && lang.Name == "kotlin" {
		for i := 0; i < n.ChildCount(); i++ {
			child := n.Child(i)
			if child == nil {
				continue
			}
			switch child.Type(lang) {
			case "type_identifier", "simple_identifier", "identifier", "field_identifier", "property_identifier":
				return child
			}
		}
	}
	return firstDescendantByType(n, lang,
		"type_identifier",
		"identifier",
		"field_identifier",
		"property_identifier",
		"simple_identifier",
	)
}

func callRefForNode(n *gotreesitter.Node, lang *gotreesitter.Language, source []byte) (CallRef, bool) {
	if n == nil || lang == nil {
		return CallRef{}, false
	}
	nodeType := n.Type(lang)
	if !isCallCandidate(lang.Name, nodeType) {
		return CallRef{}, false
	}
	var target *gotreesitter.Node
	if lang.Name == "go" {
		n, target = goCallNodes(n, nodeType,
			func(k *gotreesitter.Node) string { return k.Type(lang) },
			func(k *gotreesitter.Node, field string) *gotreesitter.Node { return k.ChildByFieldName(field, lang) },
			(*gotreesitter.Node).NamedChild)
		if target == nil {
			return CallRef{}, false
		}
		nodeType = n.Type(lang)
	} else {
		target = callTargetNode(n, lang)
		if lang.Name == "rust" && target != nil && target.Type(lang) == "generic_function" {
			target = target.ChildByFieldName("function", lang)
		}
	}
	name, receiver, nameStart, nameEnd := expressionName(target, lang, source)
	if name == "" {
		return CallRef{}, false
	}
	return CallRef{
		Lang:          lang.Name,
		Kind:          "call",
		Name:          name,
		Receiver:      receiver,
		NodeType:      nodeType,
		StartByte:     n.StartByte(),
		EndByte:       n.EndByte(),
		NameStartByte: nameStart,
		NameEndByte:   nameEnd,
	}, true
}

// constructorRef records the site even when its target is computed at runtime.
func constructorRef(n *gotreesitter.Node, lang *gotreesitter.Language, source []byte) CallRef {
	ref := CallRef{Lang: lang.Name, Kind: "constructor", NodeType: "new_expression", StartByte: n.StartByte(), EndByte: n.EndByte()}
	target := n.ChildByFieldName("constructor", lang)
	if target == nil {
		return ref
	}
	name := target
	switch target.Type(lang) {
	case "identifier":
	case "member_expression":
		name = target.ChildByFieldName("property", lang)
		object := target.ChildByFieldName("object", lang)
		if name == nil || name.Type(lang) != "property_identifier" || object == nil {
			return ref
		}
		base := object
		for base != nil && base.Type(lang) == "member_expression" {
			base = base.ChildByFieldName("object", lang)
		}
		if base == nil {
			return ref
		}
		switch base.Type(lang) {
		case "identifier", "this", "super":
		default:
			return ref
		}
		ref.Receiver = object.Text(source)
	default:
		return ref
	}
	ref.Name, ref.NameStartByte, ref.NameEndByte = name.Text(source), name.StartByte(), name.EndByte()
	return ref
}

func isCallCandidate(langName, nodeType string) bool {
	if langName == "go" {
		switch nodeType {
		case "expression_statement", "go_statement", "defer_statement":
			return true
		}
	}
	return isCallNode(langName, nodeType)
}

// goCallNodes returns the call site and the expression that supplies its name.
// The Go grammar can parse F[T](x) as a conversion. Go permits calls but
// forbids conversions as expression statements and as go/defer operands.
// In value position the distinction requires name resolution.
func goCallNodes[N comparable](n N, nodeType string, kind func(N) string, field func(N, string) N, namedChild func(N, int) N) (N, N) {
	var zero N
	if nodeType == "call_expression" {
		target := field(n, "function")
		if target != zero && kind(target) == "index_expression" {
			target = field(target, "operand")
		}
		return n, target
	}
	for i := 0; ; i++ {
		expr := namedChild(n, i)
		if expr == zero {
			return zero, zero
		}
		switch kind(expr) {
		case "comment":
			continue
		case "type_conversion_expression":
			typ := field(expr, "type")
			if typ != zero && kind(typ) == "generic_type" {
				return expr, field(typ, "type")
			}
		}
		return zero, zero
	}
}

func isCallNode(langName, nodeType string) bool {
	switch langName {
	case "go", "javascript", "typescript", "tsx", "rust", "kotlin":
		return nodeType == "call_expression"
	case "java":
		switch nodeType {
		case "method_invocation", "constructor_invocation", "super_constructor_invocation", "explicit_constructor_invocation":
			return true
		}
	case "python", "starlark":
		return nodeType == "call"
	}
	return false
}

func callTargetNode(n *gotreesitter.Node, lang *gotreesitter.Language) *gotreesitter.Node {
	for _, field := range []string{"function", "name", "constructor"} {
		if child := n.ChildByFieldName(field, lang); child != nil {
			return child
		}
	}
	for i := 0; i < n.ChildCount(); i++ {
		child := n.Child(i)
		if child == nil {
			continue
		}
		switch child.Type(lang) {
		case "argument_list", "arguments", "type_arguments", "call_suffix":
			continue
		case "(", ")":
			continue
		}
		return child
	}
	return nil
}

func cleanCallReceiver(raw string) string {
	r := strings.TrimSpace(raw)
	r = strings.TrimSuffix(r, "?.")
	r = strings.TrimSuffix(r, "::")
	r = strings.TrimRight(r, ".")
	return strings.TrimSpace(r)
}

func lastCallNameSegment(text string) string {
	text = strings.TrimSpace(text)
	if idx := strings.LastIndex(text, "::"); idx >= 0 && idx+2 < len(text) {
		text = text[idx+2:]
	}
	return lastDottedName(text)
}

func expressionName(n *gotreesitter.Node, lang *gotreesitter.Language, source []byte) (name, receiver string, nameStart, nameEnd uint32) {
	if n == nil {
		return "", "", 0, 0
	}
	if child := expressionNameNode(n, lang); child != nil {
		name = strings.TrimSpace(child.Text(source))
		nameStart = child.StartByte()
		nameEnd = child.EndByte()
		if nameStart > n.StartByte() && int(nameStart) <= len(source) {
			receiver = cleanCallReceiver(string(source[n.StartByte():nameStart]))
		}
		return name, receiver, nameStart, nameEnd
	}
	text := strings.TrimSpace(n.Text(source))
	if text == "" {
		return "", "", 0, 0
	}
	name = lastCallNameSegment(text)
	if name == "" {
		return "", "", 0, 0
	}
	if idx := strings.LastIndex(text, name); idx >= 0 {
		nameStart = n.StartByte() + uint32(idx)
		nameEnd = nameStart + uint32(len(name))
		receiver = cleanCallReceiver(text[:idx])
	}
	return name, receiver, nameStart, nameEnd
}

func expressionNameNode(n *gotreesitter.Node, lang *gotreesitter.Language) *gotreesitter.Node {
	for _, field := range []string{"name", "field", "attribute", "property"} {
		if child := n.ChildByFieldName(field, lang); child != nil {
			return child
		}
	}
	return lastDescendantByType(n, lang,
		"field_identifier",
		"property_identifier",
		"identifier",
		"type_identifier",
		"simple_identifier",
	)
}

func appendHeritageForNode(n *gotreesitter.Node, lang *gotreesitter.Language, source []byte, refs *[]HeritageRef) {
	if lang != nil && lang.Name == "rust" && n != nil && n.Type(lang) == "impl_item" {
		appendRustImplHeritage(n, lang, source, refs)
		return
	}
	span, ok := definitionSpanForNode(n, lang, source)
	if !ok {
		return
	}
	appendHeritageForNodeWithSpan(span, n, lang, source, refs)
}

func appendHeritageForNodeWithSpan(span DefinitionSpan, n *gotreesitter.Node, lang *gotreesitter.Language, source []byte, refs *[]HeritageRef) {
	switch lang.Name {
	case "java":
		appendJavaHeritage(span, n, lang, source, refs)
	case "kotlin":
		appendKotlinHeritage(span, n, lang, source, refs)
	case "python":
		appendPythonHeritage(span, n, lang, source, refs)
	case "javascript", "typescript", "tsx":
		appendECMAHeritage(span, n, lang, source, refs)
	case "rust":
		appendRustHeritage(span, n, lang, source, refs)
	}
}

// appendJavaHeritage reads the declaration's superclass, super_interfaces and
// extends_interfaces children, so comments, annotation arguments and
// type-parameter bounds never become parents.
func appendJavaHeritage(span DefinitionSpan, n *gotreesitter.Node, lang *gotreesitter.Language, source []byte, refs *[]HeritageRef) {
	if span.Kind != "class" && span.Kind != "interface" && span.Kind != "record" && span.Kind != "enum" {
		return
	}
	for i := 0; i < n.NamedChildCount(); i++ {
		clause := n.NamedChild(i)
		kind := javaHeritageKind(clause.Type(lang))
		if kind == "" {
			continue
		}
		for j := 0; j < clause.NamedChildCount(); j++ {
			part := clause.NamedChild(j)
			if part.Type(lang) != "type_list" {
				appendJavaHeritageType(span, kind, part, lang, source, refs)
				continue
			}
			for k := 0; k < part.NamedChildCount(); k++ {
				appendJavaHeritageType(span, kind, part.NamedChild(k), lang, source, refs)
			}
		}
	}
}

// javaHeritageKind returns the row kind of a Java heritage clause, or "".
func javaHeritageKind(clauseType string) string {
	switch clauseType {
	case "superclass", "extends_interfaces":
		return "extends"
	case "super_interfaces":
		return "implements"
	}
	return ""
}

// appendJavaHeritageType appends one parent type. Java rows keep
// ParentNodeType empty, as HeritageRef documents.
func appendJavaHeritageType(span DefinitionSpan, kind string, base *gotreesitter.Node, lang *gotreesitter.Language, source []byte, refs *[]HeritageRef) {
	before := len(*refs)
	appendHeritageExpression(span, kind, base, base, lang, source, refs)
	if len(*refs) > before {
		(*refs)[before].ParentNodeType = ""
	}
}

func appendPythonHeritage(span DefinitionSpan, n *gotreesitter.Node, lang *gotreesitter.Language, source []byte, refs *[]HeritageRef) {
	bases := n.ChildByFieldName("superclasses", lang)
	if bases == nil {
		return
	}
	for i := 0; i < bases.NamedChildCount(); i++ {
		base := bases.NamedChild(i)
		switch base.Type(lang) {
		case "keyword_argument", "dictionary_splat":
			continue
		}
		appendHeritageExpression(span, "base", base, base, lang, source, refs)
	}
}

func appendECMAHeritage(span DefinitionSpan, n *gotreesitter.Node, lang *gotreesitter.Language, source []byte, refs *[]HeritageRef) {
	for i := 0; i < n.NamedChildCount(); i++ {
		clause := n.NamedChild(i)
		switch clause.Type(lang) {
		case "extends_type_clause":
			appendHeritageList(span, "extends", clause, lang, source, refs)
		case "class_heritage":
			for j := 0; j < clause.NamedChildCount(); j++ {
				part := clause.NamedChild(j)
				switch part.Type(lang) {
				case "extends_clause":
					base := part.ChildByFieldName("value", lang)
					end := part.ChildByFieldName("type_arguments", lang)
					if end == nil {
						end = base
					}
					appendHeritageExpression(span, "extends", base, end, lang, source, refs)
				case "implements_clause":
					appendHeritageList(span, "implements", part, lang, source, refs)
				default:
					// JavaScript puts its extends expression directly in class_heritage.
					appendHeritageExpression(span, "extends", part, part, lang, source, refs)
				}
			}
		}
	}
}

func appendHeritageList(span DefinitionSpan, kind string, clause *gotreesitter.Node, lang *gotreesitter.Language, source []byte, refs *[]HeritageRef) {
	for i := 0; i < clause.NamedChildCount(); i++ {
		base := clause.NamedChild(i)
		appendHeritageExpression(span, kind, base, base, lang, source, refs)
	}
}

func appendHeritageExpression(span DefinitionSpan, kind string, base, end *gotreesitter.Node, lang *gotreesitter.Language, source []byte, refs *[]HeritageRef) {
	if base == nil || end == nil || base.IsExtra() || base.IsError() || base.IsMissing() || end.IsMissing() {
		return
	}
	startByte, endByte := base.StartByte(), end.EndByte()
	if startByte > endByte || uint64(endByte) > uint64(len(source)) {
		return
	}
	parentName, parentNameStartByte, parentNameEndByte := deriveParentName(base, lang, source)
	*refs = append(*refs, HeritageRef{
		Lang: span.Lang, Kind: kind, Name: span.Name, NodeType: span.NodeType,
		StartByte: span.StartByte, EndByte: span.EndByte,
		Parent: string(source[startByte:endByte]), ParentNodeType: base.Type(lang),
		ParentStartByte: startByte, ParentEndByte: endByte,
		ParentName: parentName, ParentNameStartByte: parentNameStartByte, ParentNameEndByte: parentNameEndByte,
	})
}

// appendKotlinHeritage reads only the declaration's direct delegation_specifier
// children (the fwcd/tree-sitter-kotlin grammar verified for this extractor
// places them directly under class_declaration/object_declaration, with no
// delegation_specifiers wrapper; a wrapper, if a grammar revision adds one,
// is also accepted as a direct child). It never descends into a
// secondary_constructor or class_body: a nested class in the body is visited
// as its own definition. Each delegation_specifier wraps a user_type
// directly, a constructor_invocation (user_type plus value_arguments), or an
// explicit_delegation (user_type plus "by" plus the delegate expression).
// The parent is the user_type alone, without constructor arguments or the
// delegate expression. Kotlin syntax does not distinguish class from
// interface heritage here, so every row is Kind "base", like Python.
func appendKotlinHeritage(span DefinitionSpan, n *gotreesitter.Node, lang *gotreesitter.Language, source []byte, refs *[]HeritageRef) {
	if span.Kind != "class" {
		return
	}
	for i := 0; i < n.NamedChildCount(); i++ {
		clause := n.NamedChild(i)
		switch clause.Type(lang) {
		case "delegation_specifier":
			appendKotlinDelegationSpecifier(span, clause, lang, source, refs)
		case "delegation_specifiers":
			for j := 0; j < clause.NamedChildCount(); j++ {
				specifier := clause.NamedChild(j)
				if specifier.Type(lang) == "delegation_specifier" {
					appendKotlinDelegationSpecifier(span, specifier, lang, source, refs)
				}
			}
		}
	}
}

func appendKotlinDelegationSpecifier(span DefinitionSpan, specifier *gotreesitter.Node, lang *gotreesitter.Language, source []byte, refs *[]HeritageRef) {
	parent := kotlinDelegationParentType(specifier, lang)
	if parent == nil {
		return
	}
	appendHeritageExpression(span, "base", parent, parent, lang, source, refs)
}

// kotlinDelegationParentType returns the user_type carried by one
// delegation_specifier: the specifier's child itself for a plain user_type,
// or the first named child of a constructor_invocation/explicit_delegation.
func kotlinDelegationParentType(specifier *gotreesitter.Node, lang *gotreesitter.Language) *gotreesitter.Node {
	if specifier == nil || specifier.NamedChildCount() == 0 {
		return nil
	}
	child := specifier.NamedChild(0)
	switch child.Type(lang) {
	case "user_type", "simple_user_type":
		return child
	case "constructor_invocation", "explicit_delegation":
		if child.NamedChildCount() == 0 {
			return nil
		}
		parent := child.NamedChild(0)
		switch parent.Type(lang) {
		case "user_type", "simple_user_type":
			return parent
		}
	}
	return nil
}

// deriveParentName returns the clean qualified name chain of a heritage
// parent node with type arguments and Java annotations stripped, together
// with the exact byte span of its final identifier segment. It returns
// "", 0, 0 when the parent is not a name chain (calls, splats, and other
// computed expressions). Parent/ParentStartByte/ParentEndByte, computed by
// the caller from the original node range, are unaffected.
// appendRustHeritage extracts explicit supertrait bounds from a Rust trait_item
// (`trait Child: Super + pkg::Other`), skipping lifetimes and negative bounds
// such as `?Sized`.
func appendRustHeritage(span DefinitionSpan, n *gotreesitter.Node, lang *gotreesitter.Language, source []byte, refs *[]HeritageRef) {
	if n.Type(lang) != "trait_item" {
		return
	}
	bounds := n.ChildByFieldName("bounds", lang)
	if bounds == nil {
		for i := 0; i < n.NamedChildCount(); i++ {
			if child := n.NamedChild(i); child.Type(lang) == "trait_bounds" {
				bounds = child
				break
			}
		}
	}
	if bounds == nil {
		return
	}
	for i := 0; i < bounds.NamedChildCount(); i++ {
		bound := bounds.NamedChild(i)
		switch bound.Type(lang) {
		case "lifetime", "removed_trait_bound", "use_bounds":
			continue
		case "higher_ranked_trait_bound":
			appendHeritageExpression(span, "extends", bound, bound, lang, source, refs)
			continue
		}
		appendHeritageExpression(span, "extends", bound, bound, lang, source, refs)
	}
}

// appendRustImplHeritage extracts trait implementations (`impl Trait for Type`)
// with Kind "implements". Inherent `impl Type {}` blocks have no `trait` field
// and emit nothing.
func appendRustImplHeritage(n *gotreesitter.Node, lang *gotreesitter.Language, source []byte, refs *[]HeritageRef) {
	if n == nil || n.Type(lang) != "impl_item" {
		return
	}
	traitNode := n.ChildByFieldName("trait", lang)
	typeNode := n.ChildByFieldName("type", lang)
	if traitNode == nil || typeNode == nil {
		return
	}
	childName, _, _ := deriveParentName(typeNode, lang, source)
	if childName == "" {
		return
	}
	if idx := strings.LastIndex(childName, "::"); idx >= 0 {
		childName = childName[idx+2:]
	}
	span := DefinitionSpan{
		Lang:      lang.Name,
		Kind:      "impl",
		Name:      childName,
		NodeType:  "impl_item",
		StartByte: n.StartByte(),
		EndByte:   n.EndByte(),
	}
	appendHeritageExpression(span, "implements", traitNode, traitNode, lang, source, refs)
}

func deriveParentName(parentNode *gotreesitter.Node, lang *gotreesitter.Language, source []byte) (string, uint32, uint32) {
	if parentNode == nil || lang == nil {
		return "", 0, 0
	}
	name, startByte, endByte := deriveParentNameNode(parentNode, lang, source)
	if name == "" {
		return "", 0, 0
	}
	segment := name
	if idx := strings.LastIndex(name, "."); idx >= 0 {
		segment = name[idx+1:]
	}
	if idx := strings.LastIndex(segment, "::"); idx >= 0 {
		segment = segment[idx+2:]
	}
	if segment == "" || startByte > endByte || uint64(endByte) > uint64(len(source)) || string(source[startByte:endByte]) != segment {
		return "", 0, 0
	}
	return name, startByte, endByte
}

func deriveParentNameNode(n *gotreesitter.Node, lang *gotreesitter.Language, source []byte) (string, uint32, uint32) {
	if n == nil {
		return "", 0, 0
	}
	switch n.Type(lang) {
	case "type_identifier", "identifier", "property_identifier", "field_identifier", "simple_identifier":
		text := strings.TrimSpace(n.Text(source))
		if text == "" {
			return "", 0, 0
		}
		return text, n.StartByte(), n.EndByte()
	case "crate", "self", "super":
		if lang.Name == "rust" {
			text := strings.TrimSpace(n.Text(source))
			if text != "" {
				return text, n.StartByte(), n.EndByte()
			}
		}
		return "", 0, 0
	case "annotated_type":
		// Java: annotations first, the wrapped type last.
		for i := n.NamedChildCount() - 1; i >= 0; i-- {
			child := n.NamedChild(i)
			switch child.Type(lang) {
			case "annotation", "marker_annotation":
				continue
			}
			return deriveParentNameNode(child, lang, source)
		}
		return "", 0, 0
	case "higher_ranked_trait_bound":
		if inner := n.ChildByFieldName("type", lang); inner != nil {
			return deriveParentNameNode(inner, lang, source)
		}
		return "", 0, 0
	case "function_type":
		if lang.Name == "rust" {
			if trait := n.ChildByFieldName("trait", lang); trait != nil {
				return deriveParentNameNode(trait, lang, source)
			}
		}
		return "", 0, 0
	case "generic_type", "generic_type_with_turbofish":
		// Java generic_type has no name field (name child, then
		// type_arguments); TS generic_type carries the name field;
		// Rust generic_type carries the type field.
		for _, field := range []string{"name", "type"} {
			if name := n.ChildByFieldName(field, lang); name != nil {
				return deriveParentNameNode(name, lang, source)
			}
		}
		for i := 0; i < n.NamedChildCount(); i++ {
			child := n.NamedChild(i)
			if child.Type(lang) == "type_arguments" {
				continue
			}
			return deriveParentNameNode(child, lang, source)
		}
		return "", 0, 0
	case "scoped_type_identifier", "nested_type_identifier", "nested_identifier", "scoped_identifier":
		sep := "."
		if lang.Name == "rust" {
			sep = "::"
		}
		return joinDerivedParentNamesWithSep(n, lang, source, sep)
	case "member_expression":
		object := n.ChildByFieldName("object", lang)
		property := n.ChildByFieldName("property", lang)
		if object != nil && property != nil {
			left, _, _ := deriveParentNameNode(object, lang, source)
			right, startByte, endByte := deriveParentNameNode(property, lang, source)
			if left == "" || right == "" {
				return "", 0, 0
			}
			return left + "." + right, startByte, endByte
		}
		return joinDerivedParentNamesWithSep(n, lang, source, ".")
	case "attribute":
		object := n.ChildByFieldName("object", lang)
		attribute := n.ChildByFieldName("attribute", lang)
		if object != nil && attribute != nil {
			left, _, _ := deriveParentNameNode(object, lang, source)
			right, startByte, endByte := deriveParentNameNode(attribute, lang, source)
			if left == "" || right == "" {
				return "", 0, 0
			}
			return left + "." + right, startByte, endByte
		}
		return joinDerivedParentNamesWithSep(n, lang, source, ".")
	case "subscript":
		// Python Generic[T] / pkg.Generic[T]: the value before '['.
		value := n.ChildByFieldName("value", lang)
		if value == nil && n.NamedChildCount() > 0 {
			value = n.NamedChild(0)
		}
		if value == nil {
			return "", 0, 0
		}
		return deriveParentNameNode(value, lang, source)
	case "user_type", "simple_user_type":
		return deriveUserTypeParentName(n, lang, source)
	}
	return "", 0, 0
}

// joinDerivedParentNamesWithSep joins the clean names of a node's named children
// with sep, skipping type_arguments and annotations. Any child that is not
// itself a name chain breaks the chain and yields "".
func joinDerivedParentNamesWithSep(n *gotreesitter.Node, lang *gotreesitter.Language, source []byte, sep string) (string, uint32, uint32) {
	var parts []string
	var startByte, endByte uint32
	for i := 0; i < n.NamedChildCount(); i++ {
		child := n.NamedChild(i)
		switch child.Type(lang) {
		case "type_arguments", "annotation", "marker_annotation":
			continue
		}
		part, partStart, partEnd := deriveParentNameNode(child, lang, source)
		if part == "" {
			return "", 0, 0
		}
		parts = append(parts, part)
		startByte, endByte = partStart, partEnd
	}
	if len(parts) == 0 {
		return "", 0, 0
	}
	return strings.Join(parts, sep), startByte, endByte
}

// deriveUserTypeParentName handles Kotlin user_type. The verified
// fwcd/tree-sitter-kotlin shape is flat: type_identifier segments separated
// by "." with an optional type_arguments after a segment (for example
// pkg.Outer<A>.Inner<B>). simple_user_type (and a nested user_type) segments
// are handled by the same direct-child walk; type_arguments subtrees, whose
// identifiers must not become segments, are skipped.
func deriveUserTypeParentName(n *gotreesitter.Node, lang *gotreesitter.Language, source []byte) (string, uint32, uint32) {
	var parts []string
	var startByte, endByte uint32
	for i := 0; i < n.NamedChildCount(); i++ {
		child := n.NamedChild(i)
		switch child.Type(lang) {
		case "type_arguments", "annotation", "marker_annotation":
			continue
		}
		part, partStart, partEnd := deriveParentNameNode(child, lang, source)
		if part == "" {
			return "", 0, 0
		}
		parts = append(parts, part)
		startByte, endByte = partStart, partEnd
	}
	if len(parts) == 0 {
		return "", 0, 0
	}
	return strings.Join(parts, "."), startByte, endByte
}

func lastDescendantByType(n *gotreesitter.Node, lang *gotreesitter.Language, types ...string) *gotreesitter.Node {
	var found *gotreesitter.Node
	var walk func(*gotreesitter.Node)
	walk = func(cur *gotreesitter.Node) {
		if cur == nil {
			return
		}
		typ := cur.Type(lang)
		for _, want := range types {
			if typ == want {
				found = cur
				break
			}
		}
		for i := 0; i < cur.ChildCount(); i++ {
			walk(cur.Child(i))
		}
	}
	walk(n)
	return found
}
