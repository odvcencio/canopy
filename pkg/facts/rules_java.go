package facts

func init() {
	declarationRuleTable["java"] = javaDeclarationRules()
	signatureRuleTable["java"] = javaSignatureRules()
	callArgumentRuleTable["java"] = javaCallArgumentRules()
}

var javaDirectBodies = []string{
	"class_body",
	"interface_body",
	"annotation_type_body",
}

var javaMemberAncestorChains = [][]string{
	{"class_body"},
	{"interface_body"},
	{"annotation_type_body"},
	{"enum_body_declarations", "enum_body"},
}

var javaClassLikeAncestorChains = [][]string{
	{"class_body"},
	{"enum_body_declarations", "enum_body"},
}

var javaOwners = []string{
	"class_declaration",
	"interface_declaration",
	"enum_declaration",
	"record_declaration",
	"annotation_type_declaration",
}

var javaContainers = func() []ContainerRule {
	var rules []ContainerRule
	for _, owner := range javaOwners {
		rules = append(rules, ContainerRule{
			NodeType: owner, NameField: "name", NameNodeType: "identifier", TypeField: "body", Ancestors: []string{"program"},
		})
		for _, body := range javaDirectBodies {
			rules = append(rules, ContainerRule{
				NodeType: owner, NameField: "name", NameNodeType: "identifier", TypeField: "body", ParentPath: []string{body},
			})
		}
		rules = append(rules, ContainerRule{
			NodeType: owner, NameField: "name", NameNodeType: "identifier", TypeField: "body", ParentPath: []string{"enum_body_declarations", "enum_body"},
		})
	}
	return rules
}()

var javaEnumContainers = []ContainerRule{
	{NodeType: "enum_declaration", NameField: "name", NameNodeType: "identifier", TypeField: "body", Ancestors: []string{"program"}},
	{NodeType: "enum_declaration", NameField: "name", NameNodeType: "identifier", TypeField: "body", ParentPath: []string{"class_body"}},
	{NodeType: "enum_declaration", NameField: "name", NameNodeType: "identifier", TypeField: "body", ParentPath: []string{"interface_body"}},
	{NodeType: "enum_declaration", NameField: "name", NameNodeType: "identifier", TypeField: "body", ParentPath: []string{"enum_body_declarations", "enum_body"}},
}

func javaDeclarationRules() []DeclarationRule {
	var rules []DeclarationRule
	typeShapes := []struct{ node, shape string }{
		{"class_declaration", "class"},
		{"interface_declaration", "interface"},
		{"enum_declaration", "enum"},
		{"record_declaration", "record"},
		{"annotation_type_declaration", "annotation"},
	}
	for _, ts := range typeShapes {
		rules = append(rules, DeclarationRule{
			NodeType: ts.node, Kind: "type", Shape: ts.shape,
			NameField: "name", NameNodeType: "identifier",
			Ancestors: []string{"program"},
		})
		for _, chain := range javaMemberAncestorChains {
			rules = append(rules, DeclarationRule{
				NodeType: ts.node, Kind: "type", Shape: ts.shape,
				NameField: "name", NameNodeType: "identifier",
				Ancestors: chain, ContainerPath: javaContainers,
			})
		}
	}
	for _, chain := range javaClassLikeAncestorChains {
		rules = append(rules,
			DeclarationRule{NodeType: "variable_declarator", Kind: "field", NameField: "name", NameNodeType: "identifier", Ancestors: append([]string{"field_declaration"}, chain...), ContainerPath: javaContainers},
			DeclarationRule{NodeType: "constructor_declaration", Kind: "constructor", NameField: "name", NameNodeType: "identifier", Ancestors: chain, ContainerPath: javaContainers},
			DeclarationRule{NodeType: "compact_constructor_declaration", Kind: "constructor", NameField: "name", NameNodeType: "identifier", Ancestors: chain, ContainerPath: javaContainers},
		)
	}
	for _, chain := range javaMemberAncestorChains {
		rules = append(rules, DeclarationRule{
			NodeType: "method_declaration", Kind: "method", NameField: "name", NameNodeType: "identifier",
			Ancestors: chain, ContainerPath: javaContainers,
		})
	}
	rules = append(rules,
		DeclarationRule{NodeType: "variable_declarator", Kind: "constant", NameField: "name", NameNodeType: "identifier", Ancestors: []string{"constant_declaration", "interface_body"}, ContainerPath: javaContainers},
		DeclarationRule{NodeType: "enum_constant", Kind: "constant", NameField: "name", NameNodeType: "identifier", Ancestors: []string{"enum_body"}, ContainerPath: javaEnumContainers},
		DeclarationRule{NodeType: "annotation_type_element_declaration", Kind: "method", NameField: "name", NameNodeType: "identifier", Ancestors: []string{"annotation_type_body"}, ContainerPath: javaContainers},
	)
	return rules
}

var javaParameterRules = []ParameterRule{
	{NodeType: "formal_parameter", NameField: "name", NameNodeType: "identifier", TypeField: "type"},
	{NodeType: "spread_parameter", NameNodeType: "variable_declarator", Variadic: true},
	{NodeType: "type_parameter", NameNodeType: "type_identifier"},
}

func javaSignatureRules() []SignatureRule {
	var rules []SignatureRule
	for _, chain := range javaMemberAncestorChains {
		rules = append(rules, SignatureRule{
			NodeType:            "method_declaration",
			Kind:                "method",
			NameField:           "name",
			NameNodeType:        "identifier",
			TypeParametersField: "type_parameters",
			ParametersField:     "parameters",
			ResultsField:        "type",
			ListNodeTypes:       []string{"formal_parameters", "type_parameters"},
			ModifierNodeTypes:   []string{"modifiers"},
			Parameters:          javaParameterRules,
			Ancestors:           chain,
			ContainerPath:       javaContainers,
		})
	}
	for _, chain := range javaClassLikeAncestorChains {
		rules = append(rules, SignatureRule{
			NodeType:            "constructor_declaration",
			Kind:                "constructor",
			NameField:           "name",
			NameNodeType:        "identifier",
			TypeParametersField: "type_parameters",
			ParametersField:     "parameters",
			ListNodeTypes:       []string{"formal_parameters", "type_parameters"},
			ModifierNodeTypes:   []string{"modifiers"},
			Parameters:          javaParameterRules,
			Ancestors:           chain,
			ContainerPath:       javaContainers,
		})
	}
	return rules
}

func javaCallArgumentRules() []CallArgumentRule {
	kinds := []ExpressionKindRule{
		{NodeType: "identifier", Kind: "identifier"},
		{NodeType: "this", Kind: "identifier"},
		{NodeType: "field_access", Kind: "selector"},
		{NodeType: "method_invocation", Kind: "call"},
		{NodeType: "object_creation_expression", Kind: "call"},
		{NodeType: "decimal_integer_literal", Kind: "literal"},
		{NodeType: "hex_integer_literal", Kind: "literal"},
		{NodeType: "octal_integer_literal", Kind: "literal"},
		{NodeType: "binary_integer_literal", Kind: "literal"},
		{NodeType: "decimal_floating_point_literal", Kind: "literal"},
		{NodeType: "hex_floating_point_literal", Kind: "literal"},
		{NodeType: "string_literal", Kind: "literal"},
		{NodeType: "character_literal", Kind: "literal"},
		{NodeType: "true", Kind: "literal"},
		{NodeType: "false", Kind: "literal"},
		{NodeType: "null_literal", Kind: "literal"},
		{NodeType: "array_creation_expression", Kind: "composite_literal"},
		{NodeType: "array_initializer", Kind: "composite_literal"},
		{NodeType: "lambda_expression", Kind: "func_literal"},
		{NodeType: "method_reference", Kind: "func_literal"},
		{NodeType: "unary_expression", Kind: "unary"},
		{NodeType: "binary_expression", Kind: "binary"},
		{NodeType: "array_access", Kind: "index"},
		{NodeType: "cast_expression", Kind: "type_assertion"},
		{NodeType: "parenthesized_expression", Kind: "parenthesized"},
	}
	return []CallArgumentRule{
		{NodeType: "method_invocation", ArgumentsField: "arguments", ListNodeType: "argument_list", Kinds: kinds},
		{NodeType: "explicit_constructor_invocation", ArgumentsField: "arguments", ListNodeType: "argument_list", Kinds: kinds},
		{NodeType: "object_creation_expression", ArgumentsField: "arguments", ListNodeType: "argument_list", Kinds: kinds, Standalone: true},
	}
}
