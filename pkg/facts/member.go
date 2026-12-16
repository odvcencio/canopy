package facts

import "github.com/odvcencio/gotreesitter"

// MemberRef describes a named member expression. Half-open byte ranges
// identify the entire expression, its immediate receiver and the property
// token. The receiver stays a range so long chains do not copy each prefix.
//
// References are emitted in preorder (a.b.c before a.b). For JavaScript,
// TypeScript and TSX they include value expressions such as typeof a.b and
// exclude JSX element names (<Foo.Bar />), qualified TypeScript type names
// (nested_type_identifier) and new.target.
//
// Kind records the direct syntactic context as "call", "constructor", "write",
// "read_write", "delete" or "access" (all other contexts). It does not
// resolve the receiver or infer effects through wrappers or patterns.
type MemberRef struct {
	Lang, Name, Kind                   string
	StartByte, EndByte                 uint32
	ReceiverStartByte, ReceiverEndByte uint32
	NameStartByte, NameEndByte         uint32
}

func (p *FactProgram) memberRef(n *gotreesitter.Node, source []byte) (MemberRef, bool) {
	lang := p.language
	var obj, prop *gotreesitter.Node
	startByte, endByte := n.StartByte(), n.EndByte()

	switch lang.Name {
	case "javascript", "typescript", "tsx":
		// A TypeScript type query may inherit the inner selector's field.
		// Each reference must use the property directly on this expression.
		obj = factChildByField(n, p.fields.object, lang)
		prop = factChildByField(n, p.fields.property, lang)
		if !validMemberParts(obj, prop) {
			return MemberRef{}, false
		}
		switch prop.Type(lang) {
		case "property_identifier", "private_property_identifier":
		default:
			return MemberRef{}, false
		}
	case "go":
		obj = factChildByField(n, p.fields.operand, lang)
		prop = factChildByField(n, p.fields.field, lang)
		if !validMemberParts(obj, prop) || prop.Type(lang) != "field_identifier" {
			return MemberRef{}, false
		}
	case "python":
		obj = factChildByField(n, p.fields.object, lang)
		prop = factChildByField(n, p.fields.attribute, lang)
		if !validMemberParts(obj, prop) || prop.Type(lang) != "identifier" {
			return MemberRef{}, false
		}
	case "rust":
		obj = factChildByField(n, p.fields.value, lang)
		prop = factChildByField(n, p.fields.field, lang)
		if !validMemberParts(obj, prop) || prop.Type(lang) != "field_identifier" {
			return MemberRef{}, false
		}
	case "java":
		if n.Type(lang) == "method_invocation" {
			obj = factChildByField(n, p.fields.object, lang)
			prop = factChildByField(n, p.fields.name, lang)
			if !validMemberParts(obj, prop) || prop.Type(lang) != "identifier" {
				return MemberRef{}, false
			}
			// Span obj.method without the argument list to match member selectors.
			return MemberRef{
				Lang: lang.Name, Name: prop.Text(source), Kind: "call",
				StartByte: obj.StartByte(), EndByte: prop.EndByte(),
				ReceiverStartByte: obj.StartByte(), ReceiverEndByte: obj.EndByte(),
				NameStartByte: prop.StartByte(), NameEndByte: prop.EndByte(),
			}, true
		}
		obj = factChildByField(n, p.fields.object, lang)
		prop = factChildByField(n, p.fields.field, lang)
		if !validMemberParts(obj, prop) || prop.Type(lang) != "identifier" {
			return MemberRef{}, false
		}
	default:
		return MemberRef{}, false
	}

	return MemberRef{
		Lang: lang.Name, Name: prop.Text(source), Kind: p.memberKind(n, source),
		StartByte: startByte, EndByte: endByte,
		ReceiverStartByte: obj.StartByte(), ReceiverEndByte: obj.EndByte(),
		NameStartByte: prop.StartByte(), NameEndByte: prop.EndByte(),
	}, true
}

func validMemberParts(obj, prop *gotreesitter.Node) bool {
	return obj != nil && prop != nil &&
		!obj.IsMissing() && !prop.IsMissing() &&
		obj.StartByte() < obj.EndByte() && prop.StartByte() < prop.EndByte()
}

func sameSpan(a, b *gotreesitter.Node) bool {
	return a != nil && b != nil && a.StartByte() == b.StartByte() && a.EndByte() == b.EndByte()
}

func (p *FactProgram) memberKind(n *gotreesitter.Node, source []byte) string {
	lang := p.language
	parent := n.Parent()
	if parent == nil {
		return "access"
	}
	// Only the selected child has the parent's role. The receiver in a.b.c = x
	// and arguments in f(a.b) are both ordinary accesses.
	matches := func(container *gotreesitter.Node, id gotreesitter.FieldID, target *gotreesitter.Node) bool {
		return sameSpan(factChildByField(container, id, lang), target)
	}
	switch lang.Name {
	case "javascript", "typescript", "tsx":
		switch parent.Type(lang) {
		case "call_expression":
			if matches(parent, p.fields.function, n) {
				return "call"
			}
		case "new_expression":
			if matches(parent, p.fields.constructor, n) {
				return "constructor"
			}
		case "assignment_expression", "for_in_statement":
			if matches(parent, p.fields.left, n) {
				return "write"
			}
		case "augmented_assignment_expression":
			if matches(parent, p.fields.left, n) {
				return "read_write"
			}
		case "update_expression":
			if matches(parent, p.fields.argument, n) {
				return "read_write"
			}
		case "unary_expression":
			if op := factChildByField(parent, p.fields.operator, lang); op != nil && op.Type(lang) == "delete" && matches(parent, p.fields.argument, n) {
				return "delete"
			}
		}
	case "go":
		switch parent.Type(lang) {
		case "call_expression":
			if matches(parent, p.fields.function, n) {
				return "call"
			}
		case "index_expression":
			if grand := parent.Parent(); grand != nil && grand.Type(lang) == "call_expression" &&
				matches(parent, p.fields.operand, n) && matches(grand, p.fields.function, parent) {
				return "call"
			}
		case "inc_statement", "dec_statement":
			return "read_write"
		case "expression_list":
			if grand := parent.Parent(); grand != nil && grand.Type(lang) == "assignment_statement" && matches(grand, p.fields.left, parent) {
				if op := factChildByField(grand, p.fields.operator, lang); op != nil && op.Text(source) != "=" {
					return "read_write"
				}
				return "write"
			}
		}
	case "python":
		switch parent.Type(lang) {
		case "call":
			if matches(parent, p.fields.function, n) {
				return "call"
			}
		case "assignment":
			if matches(parent, p.fields.left, n) {
				return "write"
			}
		case "augmented_assignment":
			if matches(parent, p.fields.left, n) {
				return "read_write"
			}
		case "delete_statement":
			return "delete"
		case "expression_list":
			if grand := parent.Parent(); grand != nil && grand.Type(lang) == "delete_statement" {
				return "delete"
			}
		}
	case "rust":
		switch parent.Type(lang) {
		case "call_expression":
			if matches(parent, p.fields.function, n) {
				return "call"
			}
		case "generic_function":
			if grand := parent.Parent(); grand != nil && grand.Type(lang) == "call_expression" &&
				matches(parent, p.fields.function, n) && matches(grand, p.fields.function, parent) {
				return "call"
			}
		case "assignment_expression":
			if matches(parent, p.fields.left, n) {
				return "write"
			}
		case "compound_assignment_expr":
			if matches(parent, p.fields.left, n) {
				return "read_write"
			}
		}
	case "java":
		switch parent.Type(lang) {
		case "assignment_expression":
			if matches(parent, p.fields.left, n) {
				if op := factChildByField(parent, p.fields.operator, lang); op != nil && op.Text(source) != "=" {
					return "read_write"
				}
				return "write"
			}
		case "update_expression":
			return "read_write"
		}
	}
	return "access"
}
