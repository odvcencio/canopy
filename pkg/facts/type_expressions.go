package facts

import (
	"strings"

	"github.com/odvcencio/gotreesitter"
)

// TypeExpressionFact links a TypeScript or TSX type expression to its direct
// operands. All ranges are half-open UTF-8 byte offsets in the same file.
// Facts are in preorder. Match an operand's range to a nested fact's range
// to follow a compound expression without copying its source text.
//
// NodeType determines the meaning of the name and operands:
//   - type_alias_declaration: alias name and one right-hand type
//   - generic_type: full (possibly qualified) name and ordered type arguments
//   - union_type: direct alternatives, including nested unions
//   - parenthesized_type, type_annotation: one enclosed type
//
// Name offsets are zero for unnamed expressions. Incomplete marks parser
// recovery or missing required syntax, not an unresolved type.
type TypeExpressionFact struct {
	Lang, NodeType             string
	StartByte, EndByte         uint32
	NameStartByte, NameEndByte uint32
	Operands                   []TypeOperand
	Incomplete                 bool `json:",omitempty"`
}

// TypeOperand preserves the syntax kind and range even for types with no
// separate expression fact. StringValue is non-nil only for an unescaped
// string literal, including the empty string. No escape decoding is performed.
type TypeOperand struct {
	NodeType           string
	StartByte, EndByte uint32
	StringValue        *string `json:",omitempty"`
}

func (p *FactProgram) typeExpression(n *gotreesitter.Node, source []byte) TypeExpressionFact {
	lang := p.language
	f := TypeExpressionFact{
		Lang: lang.Name, NodeType: n.Type(lang),
		StartByte: n.StartByte(), EndByte: n.EndByte(), Incomplete: n.HasError(),
	}
	if f.NodeType == "type_alias_declaration" || f.NodeType == "generic_type" {
		name := factChildByField(n, p.fields.definitionName, lang)
		if name == nil || name.IsMissing() {
			f.Incomplete = true
		} else {
			f.NameStartByte, f.NameEndByte = name.StartByte(), name.EndByte()
		}
	}

	if f.NodeType == "type_alias_declaration" {
		f.addOperand(factChildByField(n, p.fields.typeValue, lang), lang, source)
		return f
	}
	if f.NodeType == "generic_type" {
		n = factChildByField(n, p.fields.typeArguments, lang)
		if n == nil {
			f.Incomplete = true
			return f
		}
	}
	for i, count := 0, n.ChildCount(); i < count; i++ {
		child := n.Child(i)
		if child.IsNamed() && child.Type(lang) != "comment" {
			f.addOperand(child, lang, source)
		}
	}
	if len(f.Operands) == 0 {
		f.Incomplete = true
	}
	return f
}

func (f *TypeExpressionFact) addOperand(n *gotreesitter.Node, lang *gotreesitter.Language, source []byte) {
	if n == nil || n.IsMissing() || n.StartByte() >= n.EndByte() {
		f.Incomplete = true
		return
	}
	op := TypeOperand{NodeType: n.Type(lang), StartByte: n.StartByte(), EndByte: n.EndByte()}
	if op.NodeType == "literal_type" && !n.HasError() && n.NamedChildCount() == 1 && n.NamedChild(0).Type(lang) == "string" {
		raw := n.NamedChild(0).Text(source)
		if len(raw) >= 2 && !strings.Contains(raw, "\\") {
			value := raw[1 : len(raw)-1]
			op.StringValue = &value
		}
	}
	f.Operands = append(f.Operands, op)
}
