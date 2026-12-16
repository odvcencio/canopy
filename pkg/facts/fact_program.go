package facts

import (
	"fmt"
	"strings"

	gotreesitter "github.com/odvcencio/gotreesitter"
	"m31labs.dev/canopy/pkg/facts/internal/declarationfacts"
	"m31labs.dev/canopy/pkg/facts/internal/syntaxfacts"
)

// FactKind selects the outputs that a FactProgram emits.
type FactKind uint16

const (
	// FactDefinitions selects declaration spans.
	FactDefinitions FactKind = 1 << iota
	// FactCalls selects call-site references.
	FactCalls
	// FactHeritage selects inheritance and base-class references.
	FactHeritage
	// FactImports selects package and dependency declarations.
	FactImports

	// FactDeclarations selects grammar-owned declaration facts and type shapes.
	// It requires WithDeclarationRules and emits into FactSet.Declarations.
	// Combine it with FactDefinitions to retain ordinary function/method facts.
	FactDeclarations

	// FactSignatures selects grammar-owned function and method signatures.
	// It requires WithSignatureRules. Grammar rows may name bound function values;
	// unbound function literals and function types are excluded.
	FactSignatures
	// FactCallArguments selects direct call arguments, independently of FactCalls.
	// It requires WithCallArgumentRules. JavaScript, TypeScript and TSX constructor
	// arguments use the new_expression range, including when FactConstructorCalls is off.
	FactCallArguments
	// FactConstructorCalls emits JS, TS and TSX new expressions into Calls, independently of FactCalls.
	FactConstructorCalls
	// FactMemberReferences selects named member expressions independently of calls
	// across JS/TS/TSX, Go, Python, Rust, and Java.
	FactMemberReferences
	// FactTypeExpressions selects TypeScript and TSX type syntax independently of declarations.
	FactTypeExpressions

	// FactAll selects the original fact kinds. FactDeclarations is opt-in and
	// intentionally excluded to preserve existing results.
	FactAll = FactDefinitions | FactCalls | FactHeritage | FactImports
)

// FactSet contains the language-neutral facts emitted by a FactProgram.
type FactSet struct {
	Definitions []DefinitionSpan
	Calls       []CallRef
	Heritage    []HeritageRef
	Imports     []ImportRef
	// Declarations is opt-in and leaves Definitions unchanged.
	Declarations     []DeclarationFact    `json:",omitempty"`
	Signatures       []SignatureFact      `json:",omitempty"`
	CallArguments    []CallArgumentFact   `json:",omitempty"`
	MemberReferences []MemberRef          `json:",omitempty"`
	TypeExpressions  []TypeExpressionFact `json:",omitempty"`
}

// FactProgram is a compiled, reusable syntax-fact extractor.
//
// Each grammar symbol indexes one packed instruction. Extraction executes the
// ordinary selected operations during one tree traversal. A program only
// accepts trees built with the gotreesitter.Language value supplied to NewFactProgram.
// FactDeclarations is opt-in: attach grammar-owned rows with
// WithDeclarationRules to populate Declarations in a separate internal pass.
// Definitions stays unchanged even when both bits are selected. FactAll
// retains the original selection. Signatures and call arguments likewise require
// their bits and grammar-owned options. Disabled kinds add no traversal.
type FactProgram struct {
	language      *gotreesitter.Language
	kinds         FactKind
	code          []factInstruction
	fields        factProgramFields
	importer      factImporter
	hasOperations bool
	declarations  *declarationfacts.Program
	signatures    *syntaxfacts.Signatures
	arguments     *syntaxfacts.Arguments
}

type factInstruction uint16

const factDefinitionKindMask factInstruction = 0x000f

const (
	factOpCall factInstruction = 1 << (4 + iota)
	factOpHeritage
	factOpImport
	factRoleDefinitionName
	factRoleCallName
	factRoleCallTargetSkip
	factOpConstructor
	factOpMember
	factRoleJSXTag
	factOpTypeExpression
)

const factOperationMask = factDefinitionKindMask | factOpCall | factOpHeritage | factOpImport | factOpConstructor | factOpMember | factOpTypeExpression

type factDefinitionKind uint16

const (
	factDefinitionNone factDefinitionKind = iota
	factDefinitionFunction
	factDefinitionMethod
	factDefinitionType
	factDefinitionClass
	factDefinitionInterface
	factDefinitionEnum
	factDefinitionRecord
	factDefinitionConstructor
)

type factImporter uint8

const (
	factImporterNone factImporter = iota
	factImporterGo
	factImporterJava
	factImporterPython
	factImporterStarlark
	factImporterRust
	factImporterKotlin
	factImporterECMA
)

type factProgramFields struct {
	definitionName           gotreesitter.FieldID
	typeValue, typeArguments gotreesitter.FieldID
	callTarget               [3]gotreesitter.FieldID
	expressionName           [4]gotreesitter.FieldID

	function, constructor, property  gotreesitter.FieldID
	object, left, argument, operator gotreesitter.FieldID
	operand, field, attribute        gotreesitter.FieldID
	value, name                      gotreesitter.FieldID
}

// NewFactProgram compiles a reusable extractor with the original constructor
// signature. FactAll retains the original outputs. Use
// NewFactProgramWithOptions to attach opt-in grammar-owned declaration rules.
func NewFactProgram(lang *gotreesitter.Language, kinds FactKind) (*FactProgram, error) {
	return NewFactProgramWithOptions(lang, kinds)
}

// NewFactProgramWithOptions compiles selected facts and applies opts in order.
// FactDeclarations emits grammar-owned facts into FactSet.Declarations without
// changing Definitions. Attach rows with WithDeclarationRules; unsupported
// grammar data is dropped. Without the bit, no declaration program is compiled.
func NewFactProgramWithOptions(lang *gotreesitter.Language, kinds FactKind, opts ...FactProgramOption) (*FactProgram, error) {
	if lang == nil {
		return nil, fmt.Errorf("fact program: language is nil")
	}

	program := &FactProgram{
		language: lang,
		kinds:    kinds,
		code:     make([]factInstruction, len(lang.SymbolNames)),
		importer: factImporterForLanguage(lang.Name, kinds),
	}
	for _, opt := range opts {
		if opt != nil {
			opt(program)
		}
	}
	program.compileFields()
	program.compileInstructions()
	return program, nil
}

// DeclarationRule describes one declaration shape using grammar data only.
// By default, names must be direct children in NameField with exactly NameNodeType.
// Every nonblank name emits a sibling span covering the whole NodeType node.
// A rule never searches descendants for a guessed name. BaseName instead follows
// TypeNames through a direct BaseNameField (or one named child), emitting an
// embedding after stripping type wrappers. ExcludeNames omits constraint terms.
//
// Ancestors lists an exact parent chain, nearest first. ContainerNameField
// and ContainerNameNodeType select a single name on its last ancestor;
// ContainerTypeField must link that ancestor to the preceding ancestor.
// ContainerPath optionally replaces this fixed ownership with exact recursive
// paths, producing dotted names and retaining the direct owner's range.
// AllowAnonymousContainer retains the last ancestor's range with an empty
// name if no ContainerPath matches. It requires both Ancestors and ContainerPath.
// Without either container selection the rule has no container.
//
// TypeField/TypeNodeType optionally constrain the declaration's direct type
// child. Shape is set only on Kind "type". For several matching rules on one
// node, the first applicable rule wins. Missing grammar data fails closed.
// ParentChildField/ParentChildNodeType select a direct parent field child (for
// example the const/let keyword). NameSelf names the matched node; NameWrappers
// traverses all children of the specified wrappers. NamePaths follows one
// field or sole named child at a time and can select additional name leaves.
type DeclarationRule = declarationfacts.Rule

// FactProgramOption configures a FactProgram.
type FactProgramOption func(*FactProgram)

// WithDeclarationRules attaches grammar-owned declaration rules. A later
// option replaces earlier rules. The option has no effect unless
// FactDeclarations is selected; ordinary programs compile no extra operations
// and allocate no rule storage. NewFactProgramWithOptions owns the compiled data.
func WithDeclarationRules(rules []DeclarationRule) FactProgramOption {
	return func(p *FactProgram) {
		if p.kinds&FactDeclarations == 0 {
			return
		}
		p.declarations = declarationfacts.Compile(p.factGrammar(), rules)
	}
}

// Kinds returns the outputs selected when the program was compiled.
func (p *FactProgram) Kinds() FactKind {
	if p == nil {
		return 0
	}
	return p.kinds
}

// Extract emits ordinary facts in one traversal and, when enabled, declaration
// facts in a separate internal pass. It returns an empty set for a nil tree or
// a tree built with a different gotreesitter.Language value.
func (p *FactProgram) Extract(tree *gotreesitter.Tree) FactSet {
	if p == nil || tree == nil || tree.Language() != p.language || (!p.hasOperations && p.declarations == nil && p.signatures == nil && p.arguments == nil) {
		return FactSet{}
	}
	root := tree.RootNode()
	if root == nil {
		return FactSet{}
	}

	var facts FactSet
	p.extractTo(root, tree.Source(), &facts)
	return facts
}

// ExtractInto replaces dst with the selected facts and reuses its slice storage.
// It clears previous entries, including facts from kinds that this program excludes.
// A nil program, invalid tree, or language mismatch leaves dst empty with its capacity retained.
// A nil dst has no effect.
//
// Results share storage with dst. Clone the result slices before the next extraction to retain them.
// Use a separate destination for each concurrent extraction.
// Signature parameters, modifiers and type operands are freshly allocated.
// Only the outer Signatures and TypeExpressions slices are reused.
// Assign FactSet{} to *dst when its retained storage is no longer needed.
func (p *FactProgram) ExtractInto(tree *gotreesitter.Tree, dst *FactSet) {
	if dst == nil {
		return
	}
	clear(dst.TypeExpressions)
	clear(dst.MemberReferences)
	clear(dst.Signatures)
	clear(dst.CallArguments)
	clear(dst.Declarations)
	clear(dst.Definitions)
	clear(dst.Calls)
	clear(dst.Heritage)
	clear(dst.Imports)
	dst.TypeExpressions = dst.TypeExpressions[:0]
	dst.MemberReferences = dst.MemberReferences[:0]
	dst.Signatures = dst.Signatures[:0]
	dst.CallArguments = dst.CallArguments[:0]
	dst.Declarations = dst.Declarations[:0]
	dst.Definitions = dst.Definitions[:0]
	dst.Calls = dst.Calls[:0]
	dst.Heritage = dst.Heritage[:0]
	dst.Imports = dst.Imports[:0]

	if p == nil || tree == nil || tree.Language() != p.language || (!p.hasOperations && p.declarations == nil && p.signatures == nil && p.arguments == nil) {
		return
	}
	root := tree.RootNode()
	if root == nil {
		return
	}
	p.extractTo(root, tree.Source(), dst)
}

func (p *FactProgram) extractTo(root *gotreesitter.Node, source []byte, dst *FactSet) {
	if p.hasOperations {
		p.extractNode(root, source, p.importer != factImporterNone, dst)
	}
	reader := publicFactReader{lang: p.language}
	if p.declarations != nil {
		declarationfacts.Extract(p.declarations, reader, root, source, &dst.Declarations)
	}
	if p.signatures != nil {
		syntaxfacts.ExtractSignatures(p.signatures, reader, root, source, &dst.Signatures)
	}
	if p.arguments != nil {
		syntaxfacts.ExtractArguments(p.arguments, reader, root, source, p.acceptArgumentCall, &dst.CallArguments)
	}
}

// ExtractBound emits selected facts from a gotreesitter.BoundTree.
// It uses the same guards and traversal as Extract.
func (p *FactProgram) ExtractBound(tree *gotreesitter.BoundTree) FactSet {
	if p == nil || tree == nil || tree.Language() != p.language || (!p.hasOperations && p.declarations == nil && p.signatures == nil && p.arguments == nil) {
		return FactSet{}
	}
	root := tree.RootNode()
	if root == nil {
		return FactSet{}
	}
	var facts FactSet
	p.extractTo(root, tree.Source(), &facts)
	return facts
}

func (p *FactProgram) compileFields() {
	if p == nil || p.language == nil {
		return
	}
	if p.kinds&(FactDefinitions|FactHeritage|FactTypeExpressions) != 0 {
		p.fields.definitionName = factFieldByName(p.language, "name")
	}
	if p.kinds&FactTypeExpressions != 0 {
		p.fields.typeValue = factFieldByName(p.language, "value")
		p.fields.typeArguments = factFieldByName(p.language, "type_arguments")
	}
	if p.kinds&(FactCalls|FactCallArguments|FactMemberReferences) != 0 {
		p.fields.function = factFieldByName(p.language, "function")
		p.fields.constructor = factFieldByName(p.language, "constructor")
		p.fields.property = factFieldByName(p.language, "property")
	}
	if p.kinds&(FactCalls|FactCallArguments) != 0 {
		name := factFieldByName(p.language, "name")
		p.fields.callTarget = [3]gotreesitter.FieldID{p.fields.function, name, p.fields.constructor}
		p.fields.expressionName = [4]gotreesitter.FieldID{
			name,
			factFieldByName(p.language, "field"),
			factFieldByName(p.language, "attribute"),
			p.fields.property,
		}
	}
	if p.kinds&FactMemberReferences != 0 {
		p.fields.object = factFieldByName(p.language, "object")
		p.fields.left = factFieldByName(p.language, "left")
		p.fields.argument = factFieldByName(p.language, "argument")
		p.fields.operator = factFieldByName(p.language, "operator")
		p.fields.operand = factFieldByName(p.language, "operand")
		p.fields.field = factFieldByName(p.language, "field")
		p.fields.attribute = factFieldByName(p.language, "attribute")
		p.fields.value = factFieldByName(p.language, "value")
		p.fields.name = factFieldByName(p.language, "name")
	}
}

func factFieldByName(lang *gotreesitter.Language, name string) gotreesitter.FieldID {
	field, _ := lang.FieldByName(name)
	return field
}

func (p *FactProgram) compileInstructions() {
	for symbol, rawName := range p.language.SymbolNames {
		nodeType := unescapePunctuationSymbolName(rawName)
		instruction := p.compileInstruction(nodeType)
		p.code[symbol] = instruction
		if instruction&factOperationMask != 0 {
			p.hasOperations = true
		}
	}
}

func (p *FactProgram) compileInstruction(nodeType string) factInstruction {
	var instruction factInstruction
	if p.kinds&(FactDefinitions|FactHeritage) != 0 {
		kind := factDefinitionKindForName(definitionKind(p.language.Name, nodeType))
		instruction |= factInstruction(kind)
		if p.kinds&FactHeritage != 0 && (factDefinitionHasHeritage(p.language.Name, kind) || (p.language.Name == "rust" && nodeType == "impl_item")) {
			instruction |= factOpHeritage
		}
		if factDefinitionNameNodeType(nodeType) {
			instruction |= factRoleDefinitionName
		}
	}
	if p.kinds&(FactCalls|FactCallArguments) != 0 {
		if p.kinds&FactCalls != 0 && isCallCandidate(p.language.Name, nodeType) {
			instruction |= factOpCall
		}
		if factCallNameNodeType(nodeType) {
			instruction |= factRoleCallName
		}
		if factCallTargetSkipNodeType(nodeType) {
			instruction |= factRoleCallTargetSkip
		}
	}
	if p.kinds&FactTypeExpressions != 0 && (p.language.Name == "typescript" || p.language.Name == "tsx") {
		switch nodeType {
		case "type_alias_declaration", "generic_type", "union_type", "parenthesized_type", "type_annotation":
			instruction |= factOpTypeExpression
		}
	}
	if p.kinds&FactMemberReferences != 0 {
		switch p.language.Name {
		case "javascript", "typescript", "tsx":
			switch nodeType {
			case "member_expression":
				instruction |= factOpMember
			case "jsx_opening_element", "jsx_closing_element", "jsx_self_closing_element":
				instruction |= factRoleJSXTag
			}
		case "go":
			if nodeType == "selector_expression" {
				instruction |= factOpMember
			}
		case "python":
			if nodeType == "attribute" {
				instruction |= factOpMember
			}
		case "rust":
			if nodeType == "field_expression" {
				instruction |= factOpMember
			}
		case "java":
			if nodeType == "field_access" || nodeType == "method_invocation" {
				instruction |= factOpMember
			}
		}
	}
	if p.kinds&FactConstructorCalls != 0 && nodeType == "new_expression" {
		switch p.language.Name {
		case "javascript", "typescript", "tsx":
			instruction |= factOpConstructor
		}
	}
	if p.kinds&FactImports != 0 && factImportNodeType(p.importer, nodeType) {
		instruction |= factOpImport
	}
	return instruction
}

func factDefinitionKindForName(kind string) factDefinitionKind {
	switch kind {
	case "function":
		return factDefinitionFunction
	case "method":
		return factDefinitionMethod
	case "type":
		return factDefinitionType
	case "class":
		return factDefinitionClass
	case "interface":
		return factDefinitionInterface
	case "enum":
		return factDefinitionEnum
	case "record":
		return factDefinitionRecord
	case "constructor":
		return factDefinitionConstructor
	default:
		return factDefinitionNone
	}
}

// String returns the definition kind name, or "" for factDefinitionNone and unknown kinds.
func (k factDefinitionKind) String() string {
	switch k {
	case factDefinitionFunction:
		return "function"
	case factDefinitionMethod:
		return "method"
	case factDefinitionType:
		return "type"
	case factDefinitionClass:
		return "class"
	case factDefinitionInterface:
		return "interface"
	case factDefinitionEnum:
		return "enum"
	case factDefinitionRecord:
		return "record"
	case factDefinitionConstructor:
		return "constructor"
	default:
		return ""
	}
}

func factDefinitionHasHeritage(langName string, kind factDefinitionKind) bool {
	switch langName {
	case "java":
		return kind == factDefinitionClass || kind == factDefinitionInterface || kind == factDefinitionRecord || kind == factDefinitionEnum
	case "kotlin":
		return kind == factDefinitionClass
	case "python", "javascript", "typescript", "tsx":
		return kind == factDefinitionClass || kind == factDefinitionInterface
	case "rust":
		return kind == factDefinitionInterface
	default:
		return false
	}
}

func factDefinitionNameNodeType(nodeType string) bool {
	switch nodeType {
	case "type_identifier", "identifier", "field_identifier", "property_identifier", "simple_identifier":
		return true
	default:
		return false
	}
}

func factCallNameNodeType(nodeType string) bool {
	switch nodeType {
	case "field_identifier", "property_identifier", "identifier", "type_identifier", "simple_identifier":
		return true
	default:
		return false
	}
}

func factCallTargetSkipNodeType(nodeType string) bool {
	switch nodeType {
	case "argument_list", "arguments", "type_arguments", "call_suffix", "(", ")":
		return true
	default:
		return false
	}
}

func factImporterForLanguage(langName string, kinds FactKind) factImporter {
	if kinds&FactImports == 0 {
		return factImporterNone
	}
	switch langName {
	case "go":
		return factImporterGo
	case "java":
		return factImporterJava
	case "python":
		return factImporterPython
	case "starlark":
		return factImporterStarlark
	case "rust":
		return factImporterRust
	case "kotlin":
		return factImporterKotlin
	case "javascript", "typescript", "tsx":
		return factImporterECMA
	default:
		return factImporterNone
	}
}

func factImportNodeType(importer factImporter, nodeType string) bool {
	switch importer {
	case factImporterGo:
		return nodeType == "package_clause" || nodeType == "import_declaration"
	case factImporterJava:
		return nodeType == "package_declaration" || nodeType == "import_declaration"
	case factImporterPython:
		switch nodeType {
		case "import_statement", "import_from_statement", "future_import_statement":
			return true
		}
	case factImporterStarlark:
		return nodeType == "call"
	case factImporterRust:
		switch nodeType {
		case "use_declaration", "extern_crate_declaration", "mod_item":
			return true
		}
	case factImporterKotlin:
		return nodeType == "package_header" || nodeType == "import_header"
	case factImporterECMA:
		return nodeType == "import_statement" || nodeType == "export_statement"
	}
	return false
}

func (p *FactProgram) instruction(n *gotreesitter.Node) factInstruction {
	if n == nil {
		return 0
	}
	symbol := int(n.Symbol())
	if symbol >= len(p.code) {
		return 0
	}
	return p.code[symbol]
}

func (p *FactProgram) extractNode(n *gotreesitter.Node, source []byte, importsActive bool, facts *FactSet) {
	if n == nil {
		return
	}
	instruction := p.instruction(n)
	definitionKind := factDefinitionKind(instruction & factDefinitionKindMask)
	if definitionKind != factDefinitionNone {
		if span, ok := p.definitionSpan(n, definitionKind, source); ok {
			if p.kinds&FactDefinitions != 0 {
				facts.Definitions = append(facts.Definitions, span)
			}
			if instruction&factOpHeritage != 0 {
				appendHeritageForNodeWithSpan(span, n, p.language, source, &facts.Heritage)
			}
		}
	} else if instruction&factOpHeritage != 0 && p.language.Name == "rust" && n.Type(p.language) == "impl_item" {
		appendRustImplHeritage(n, p.language, source, &facts.Heritage)
	}
	if instruction&factOpTypeExpression != 0 {
		facts.TypeExpressions = append(facts.TypeExpressions, p.typeExpression(n, source))
	}
	if instruction&factOpMember != 0 {
		if ref, ok := p.memberRef(n, source); ok {
			facts.MemberReferences = append(facts.MemberReferences, ref)
		}
	}
	if instruction&factOpConstructor != 0 {
		facts.Calls = append(facts.Calls, constructorRef(n, p.language, source))
	}
	if instruction&factOpCall != 0 {
		if ref, ok := p.callRef(n, source); ok {
			facts.Calls = append(facts.Calls, ref)
		}
	}

	descendImports := importsActive
	if importsActive && instruction&factOpImport != 0 {
		descendImports = p.extractImportNode(n, source, &facts.Imports)
	}
	if !descendImports && p.kinds&^FactImports == 0 {
		return
	}

	childCount := n.ChildCount()
	for i := 0; i < childCount; i++ {
		// JSX tag names can be nested member expressions. Skip the entire
		// name while retaining value expressions in attributes and children.
		if instruction&factRoleJSXTag != 0 && n.FieldNameForChild(i, p.language) == "name" {
			continue
		}
		p.extractNode(n.Child(i), source, descendImports, facts)
	}
}

func (p *FactProgram) definitionSpan(n *gotreesitter.Node, kind factDefinitionKind, source []byte) (DefinitionSpan, bool) {
	nameNode := factChildByField(n, p.fields.definitionName, p.language)
	if nameNode == nil && p.language.Name == "kotlin" {
		nameNode = p.firstDirectChildWithRole(n, factRoleDefinitionName)
	}
	if nameNode == nil {
		nameNode = p.firstDescendantWithRole(n, factRoleDefinitionName)
	}
	if nameNode == nil {
		return DefinitionSpan{}, false
	}
	name := strings.TrimSpace(nameNode.Text(source))
	if name == "" {
		return DefinitionSpan{}, false
	}
	return DefinitionSpan{
		Lang:          p.language.Name,
		Kind:          kind.String(),
		Name:          name,
		NodeType:      n.Type(p.language),
		StartByte:     n.StartByte(),
		EndByte:       n.EndByte(),
		NameStartByte: nameNode.StartByte(),
		NameEndByte:   nameNode.EndByte(),
	}, true
}

func (p *FactProgram) callRef(n *gotreesitter.Node, source []byte) (CallRef, bool) {
	if p.language.Name == "go" && n.Type(p.language) != "call_expression" {
		return callRefForNode(n, p.language, source)
	}
	target := factChildByAnyField(n, p.fields.callTarget[:], p.language)
	if target == nil {
		childCount := n.ChildCount()
		for i := 0; i < childCount; i++ {
			child := n.Child(i)
			if child == nil || p.instruction(child)&factRoleCallTargetSkip != 0 {
				continue
			}
			target = child
			break
		}
	}
	if p.language.Name == "go" && target != nil && target.Type(p.language) == "index_expression" {
		target = target.ChildByFieldName("operand", p.language)
	}
	if p.language.Name == "rust" && target != nil && target.Type(p.language) == "generic_function" {
		target = target.ChildByFieldName("function", p.language)
	}
	name, receiver, nameStart, nameEnd := p.expressionName(target, source)
	if name == "" {
		return CallRef{}, false
	}
	return CallRef{
		Lang:          p.language.Name,
		Kind:          "call",
		Name:          name,
		Receiver:      receiver,
		NodeType:      n.Type(p.language),
		StartByte:     n.StartByte(),
		EndByte:       n.EndByte(),
		NameStartByte: nameStart,
		NameEndByte:   nameEnd,
	}, true
}

func (p *FactProgram) expressionName(n *gotreesitter.Node, source []byte) (name, receiver string, nameStart, nameEnd uint32) {
	if n == nil {
		return "", "", 0, 0
	}
	nameNode := factChildByAnyField(n, p.fields.expressionName[:], p.language)
	if nameNode == nil {
		nameNode = p.lastDescendantWithRole(n, factRoleCallName)
	}
	if nameNode != nil {
		name = strings.TrimSpace(nameNode.Text(source))
		nameStart = nameNode.StartByte()
		nameEnd = nameNode.EndByte()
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
	if index := strings.LastIndex(text, name); index >= 0 {
		nameStart = n.StartByte() + uint32(index)
		nameEnd = nameStart + uint32(len(name))
		receiver = cleanCallReceiver(text[:index])
	}
	return name, receiver, nameStart, nameEnd
}

func (p *FactProgram) firstDirectChildWithRole(n *gotreesitter.Node, role factInstruction) *gotreesitter.Node {
	if n == nil {
		return nil
	}
	childCount := n.ChildCount()
	for i := 0; i < childCount; i++ {
		child := n.Child(i)
		if child != nil && p.instruction(child)&role != 0 {
			return child
		}
	}
	return nil
}

func factChildByAnyField(n *gotreesitter.Node, fields []gotreesitter.FieldID, lang *gotreesitter.Language) *gotreesitter.Node {
	for _, field := range fields {
		if child := factChildByField(n, field, lang); child != nil {
			return child
		}
	}
	return nil
}

func factChildByField(n *gotreesitter.Node, field gotreesitter.FieldID, lang *gotreesitter.Language) *gotreesitter.Node {
	if n == nil || lang == nil || field == 0 || int(field) >= len(lang.FieldNames) {
		return nil
	}
	want := lang.FieldNames[field]
	if want == "" {
		return nil
	}
	childCount := n.ChildCount()
	for i := 0; i < childCount; i++ {
		if n.FieldNameForChild(i, lang) == want {
			return n.Child(i)
		}
	}
	return nil
}

func (p *FactProgram) firstDescendantWithRole(n *gotreesitter.Node, role factInstruction) *gotreesitter.Node {
	if n == nil {
		return nil
	}
	if p.instruction(n)&role != 0 {
		return n
	}
	childCount := n.ChildCount()
	for i := 0; i < childCount; i++ {
		if found := p.firstDescendantWithRole(n.Child(i), role); found != nil {
			return found
		}
	}
	return nil
}

func (p *FactProgram) lastDescendantWithRole(n *gotreesitter.Node, role factInstruction) *gotreesitter.Node {
	if n == nil {
		return nil
	}
	var found *gotreesitter.Node
	if p.instruction(n)&role != 0 {
		found = n
	}
	childCount := n.ChildCount()
	for i := 0; i < childCount; i++ {
		if childFound := p.lastDescendantWithRole(n.Child(i), role); childFound != nil {
			found = childFound
		}
	}
	return found
}

func (p *FactProgram) extractImportNode(n *gotreesitter.Node, source []byte, refs *[]ImportRef) bool {
	switch p.importer {
	case factImporterGo:
		return extractGoImportNode(n, p.language, source, refs)
	case factImporterJava:
		return extractJavaImportNode(n, p.language, source, refs)
	case factImporterPython:
		return extractPythonImportNode(n, p.language, source, refs)
	case factImporterStarlark:
		return extractStarlarkImportNode(n, p.language, source, refs)
	case factImporterRust:
		return extractRustImportNode(n, p.language, source, refs)
	case factImporterKotlin:
		return extractKotlinImportNode(n, p.language, source, refs)
	case factImporterECMA:
		return extractECMAImportNode(n, p.language, source, refs)
	default:
		return true
	}
}

// TypeNameRule selects a base type identifier through grammar-owned paths.
type TypeNameRule = declarationfacts.TypeNameRule

// ContainerRule describes exact, optionally recursive type-body ownership.
type ContainerRule = declarationfacts.ContainerRule

// SignatureRule describes a grammar-owned declared function or method.
type SignatureRule = syntaxfacts.SignatureRule

// ParameterRule describes one grouped or unnamed parameter declaration.
type ParameterRule = syntaxfacts.ParameterRule

// ExpressionKindRule maps a grammar node type to a normalized argument kind.
type ExpressionKindRule = syntaxfacts.ExpressionKindRule

// CallArgumentRule selects a call's direct argument list and expression kinds.
type CallArgumentRule = syntaxfacts.CallArgumentRule

// WithSignatureRules replaces signature rules when FactSignatures is selected.
// With the bit off, it retains no rows and compiles no instructions.
func WithSignatureRules(rules []SignatureRule) FactProgramOption {
	return func(p *FactProgram) {
		if p.kinds&FactSignatures != 0 {
			p.signatures = syntaxfacts.CompileSignatures(p.factGrammar(), rules)
		}
	}
}

// WithCallArgumentRules replaces argument rules when FactCallArguments is selected.
// Ordinary call ranges join Calls even when FactCalls is off. Standalone
// constructor arguments use the new_expression range and can join FactConstructorCalls. With
// the bit off, it retains no rows and adds no extraction pass.
func WithCallArgumentRules(rules []CallArgumentRule) FactProgramOption {
	return func(p *FactProgram) {
		if p.kinds&FactCallArguments != 0 {
			p.arguments = syntaxfacts.CompileArguments(p.factGrammar(), rules)
		}
	}
}

func (p *FactProgram) factGrammar() declarationfacts.Grammar {
	lang := p.language
	return declarationfacts.Grammar{Names: lang.SymbolNames,
		Symbol: func(name string) (uint16, bool) { s, ok := lang.SymbolByName(name); return uint16(s), ok },
		Field:  func(name string) (uint16, bool) { f, ok := lang.FieldByName(name); return uint16(f), ok }}
}

type publicFactReader struct {
	lang *gotreesitter.Language
}

func (r publicFactReader) Lang() string                                       { return r.lang.Name }
func (r publicFactReader) NodeSymbol(n *gotreesitter.Node) uint16             { return uint16(n.Symbol()) }
func (r publicFactReader) NodeParent(n *gotreesitter.Node) *gotreesitter.Node { return n.Parent() }
func (r publicFactReader) NodeChildCount(n *gotreesitter.Node) int            { return n.ChildCount() }
func (r publicFactReader) NodeChild(n *gotreesitter.Node, i int) *gotreesitter.Node {
	return n.Child(i)
}
func (r publicFactReader) NodeField(n *gotreesitter.Node, i int) uint16 {
	name := n.FieldNameForChild(i, r.lang)
	if name == "" {
		return 0
	}
	fid, _ := r.lang.FieldByName(name)
	return uint16(fid)
}
func (r publicFactReader) NodeMissing(n *gotreesitter.Node) bool          { return n.IsMissing() }
func (r publicFactReader) NodeNamed(n *gotreesitter.Node) bool            { return n.IsNamed() }
func (r publicFactReader) NodeText(n *gotreesitter.Node, s []byte) string { return n.Text(s) }
func (r publicFactReader) NodeTypeName(n *gotreesitter.Node) string       { return n.Type(r.lang) }
func (r publicFactReader) NodeStartByte(n *gotreesitter.Node) uint32      { return n.StartByte() }
func (r publicFactReader) NodeEndByte(n *gotreesitter.Node) uint32        { return n.EndByte() }
func (r publicFactReader) EnterNode(*gotreesitter.Node)                   {}
func (r publicFactReader) LeaveNode()                                     {}

func (p *FactProgram) acceptArgumentCall(n *gotreesitter.Node, source []byte) bool {
	if !isCallNode(p.language.Name, n.Type(p.language)) {
		return false
	}
	_, ok := p.callRef(n, source)
	return ok
}

func unescapePunctuationSymbolName(name string) string {
	if !strings.Contains(name, `\?`) {
		return name
	}
	return strings.ReplaceAll(name, `\?`, `?`)
}
