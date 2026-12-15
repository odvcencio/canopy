package facts

import "github.com/odvcencio/gotreesitter"

// MemberRef describes a named member expression. Half-open byte ranges
// identify the entire expression, its immediate receiver and the property
// token. The receiver stays a range so long chains do not copy each prefix.
//
// Role records the direct syntactic context: "call", "constructor", "write",
// "read_write", "delete" or "access" (all other contexts). It does not
// resolve the receiver or infer effects through wrappers or patterns.
type MemberRef struct {
	Lang, Name, Role                   string
	StartByte, EndByte                 uint32
	ReceiverStartByte, ReceiverEndByte uint32
	NameStartByte, NameEndByte         uint32
}

func (p *FactProgram) memberRef(n *gotreesitter.Node, source []byte) (MemberRef, bool) {
	lang := p.language
	// A TypeScript type query may inherit the inner selector's field.
	// Each reference must use the property directly on this expression.
	obj := factChildByField(n, factFieldByName(lang, "object"), lang)
	prop := factChildByField(n, factFieldByName(lang, "property"), lang)
	if obj == nil || prop == nil || obj.IsMissing() || prop.IsMissing() || obj.StartByte() >= obj.EndByte() || prop.StartByte() >= prop.EndByte() {
		return MemberRef{}, false
	}
	switch prop.Type(lang) {
	case "property_identifier", "private_property_identifier":
	default:
		return MemberRef{}, false
	}
	return MemberRef{
		Lang: lang.Name, Name: prop.Text(source), Role: memberRole(n, lang),
		StartByte: n.StartByte(), EndByte: n.EndByte(),
		ReceiverStartByte: obj.StartByte(), ReceiverEndByte: obj.EndByte(),
		NameStartByte: prop.StartByte(), NameEndByte: prop.EndByte(),
	}, true
}

func memberRole(n *gotreesitter.Node, lang *gotreesitter.Language) string {
	parent := n.Parent()
	if parent == nil {
		return "access"
	}
	// Only the selected child has the parent's role. The receiver in a.b.c = x
	// and arguments in f(a.b) are both ordinary accesses.
	field := func(name string) bool {
		child := factChildByField(parent, factFieldByName(lang, name), lang)
		return child != nil && child.StartByte() == n.StartByte() && child.EndByte() == n.EndByte()
	}
	switch parent.Type(lang) {
	case "call_expression":
		if field("function") {
			return "call"
		}
	case "new_expression":
		if field("constructor") {
			return "constructor"
		}
	case "assignment_expression", "for_in_statement":
		if field("left") {
			return "write"
		}
	case "augmented_assignment_expression":
		if field("left") {
			return "read_write"
		}
	case "update_expression":
		if field("argument") {
			return "read_write"
		}
	case "unary_expression":
		if op := factChildByField(parent, factFieldByName(lang, "operator"), lang); op != nil && op.Type(lang) == "delete" && field("argument") {
			return "delete"
		}
	}
	return "access"
}
