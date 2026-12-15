package facts

import "github.com/odvcencio/gotreesitter"

// MemberRef describes a named member expression. Half-open byte ranges
// identify the entire expression, its immediate receiver and the property
// token. The receiver stays a range so long chains do not copy each prefix.
//
// References are emitted in preorder (a.b.c before a.b). They include
// value expressions such as typeof a.b and exclude JSX element names
// (<Foo.Bar />), qualified TypeScript type names (nested_type_identifier)
// and new.target.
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
	// A TypeScript type query may inherit the inner selector's field.
	// Each reference must use the property directly on this expression.
	obj := factChildByField(n, p.fields.object, lang)
	prop := factChildByField(n, p.fields.property, lang)
	if obj == nil || prop == nil || obj.IsMissing() || prop.IsMissing() || obj.StartByte() >= obj.EndByte() || prop.StartByte() >= prop.EndByte() {
		return MemberRef{}, false
	}
	switch prop.Type(lang) {
	case "property_identifier", "private_property_identifier":
	default:
		return MemberRef{}, false
	}
	return MemberRef{
		Lang: lang.Name, Name: prop.Text(source), Kind: p.memberKind(n),
		StartByte: n.StartByte(), EndByte: n.EndByte(),
		ReceiverStartByte: obj.StartByte(), ReceiverEndByte: obj.EndByte(),
		NameStartByte: prop.StartByte(), NameEndByte: prop.EndByte(),
	}, true
}

func (p *FactProgram) memberKind(n *gotreesitter.Node) string {
	lang := p.language
	parent := n.Parent()
	if parent == nil {
		return "access"
	}
	// Only the selected child has the parent's role. The receiver in a.b.c = x
	// and arguments in f(a.b) are both ordinary accesses.
	matches := func(id gotreesitter.FieldID) bool {
		child := factChildByField(parent, id, lang)
		return child != nil && child.StartByte() == n.StartByte() && child.EndByte() == n.EndByte()
	}
	switch parent.Type(lang) {
	case "call_expression":
		if matches(p.fields.function) {
			return "call"
		}
	case "new_expression":
		if matches(p.fields.constructor) {
			return "constructor"
		}
	case "assignment_expression", "for_in_statement":
		if matches(p.fields.left) {
			return "write"
		}
	case "augmented_assignment_expression":
		if matches(p.fields.left) {
			return "read_write"
		}
	case "update_expression":
		if matches(p.fields.argument) {
			return "read_write"
		}
	case "unary_expression":
		if op := factChildByField(parent, p.fields.operator, lang); op != nil && op.Type(lang) == "delete" && matches(p.fields.argument) {
			return "delete"
		}
	}
	return "access"
}
