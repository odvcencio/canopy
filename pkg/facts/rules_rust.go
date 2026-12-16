package facts

func init() {
	declarationRuleTable["rust"] = rustDeclarationRules()
	signatureRuleTable["rust"] = rustSignatureRules()
	callArgumentRuleTable["rust"] = rustCallArgumentRules()
}

var rustTopScopes = []struct {
	ancestors  []string
	containers []ContainerRule
}{
	{ancestors: []string{"source_file"}},
	{ancestors: []string{"declaration_list"}, containers: rustModContainers},
}

var rustModContainers = []ContainerRule{
	{NodeType: "mod_item", NameField: "name", NameNodeType: "identifier", TypeField: "body", Ancestors: []string{"source_file"}},
	{NodeType: "mod_item", NameField: "name", NameNodeType: "identifier", TypeField: "body", ParentPath: []string{"declaration_list"}},
}

var rustTraitAndImplContainers = func() []ContainerRule {
	var out []ContainerRule
	for _, spec := range []struct{ node, nameField, nameType string }{
		{"trait_item", "name", "type_identifier"},
		{"impl_item", "type", "type_identifier"},
	} {
		out = append(out,
			ContainerRule{NodeType: spec.node, NameField: spec.nameField, NameNodeType: spec.nameType, TypeField: "body", Ancestors: []string{"source_file"}},
			ContainerRule{NodeType: spec.node, NameField: spec.nameField, NameNodeType: spec.nameType, TypeField: "body", ParentPath: []string{"declaration_list"}},
		)
	}
	return append(out, rustModContainers...)
}()

var rustTypeContainers = func() []ContainerRule {
	var out []ContainerRule
	for _, spec := range []struct{ node, nameField, nameType string }{
		{"struct_item", "name", "type_identifier"},
		{"union_item", "name", "type_identifier"},
		{"enum_item", "name", "type_identifier"},
	} {
		out = append(out,
			ContainerRule{NodeType: spec.node, NameField: spec.nameField, NameNodeType: spec.nameType, TypeField: "body", Ancestors: []string{"source_file"}},
			ContainerRule{NodeType: spec.node, NameField: spec.nameField, NameNodeType: spec.nameType, TypeField: "body", ParentPath: []string{"declaration_list"}},
		)
	}
	return append(out, rustTraitAndImplContainers...)
}()

func rustDeclarationRules() []DeclarationRule {
	var rules []DeclarationRule
	for _, scope := range rustTopScopes {
		for _, t := range []struct{ node, shape string }{
			{"struct_item", "struct"},
			{"enum_item", "enum"},
			{"trait_item", "trait"},
			{"union_item", "union"},
			{"type_item", "alias"},
		} {
			rules = append(rules, DeclarationRule{
				NodeType: t.node, Kind: "type", Shape: t.shape,
				NameField: "name", NameNodeType: "type_identifier",
				Ancestors: scope.ancestors, ContainerPath: scope.containers,
			})
		}
		rules = append(rules,
			DeclarationRule{NodeType: "const_item", Kind: "constant", NameField: "name", NameNodeType: "identifier", Ancestors: scope.ancestors, ContainerPath: scope.containers},
			DeclarationRule{NodeType: "static_item", Kind: "variable", NameField: "name", NameNodeType: "identifier", Ancestors: scope.ancestors, ContainerPath: scope.containers},
		)
	}
	rules = append(rules,
		DeclarationRule{NodeType: "field_declaration", Kind: "field", NameField: "name", NameNodeType: "field_identifier", Ancestors: []string{"field_declaration_list"}, ContainerPath: rustTypeContainers},
		DeclarationRule{NodeType: "enum_variant", Kind: "constant", NameField: "name", NameNodeType: "identifier", Ancestors: []string{"enum_variant_list"}, ContainerPath: rustTypeContainers},
		DeclarationRule{NodeType: "const_item", Kind: "constant", NameField: "name", NameNodeType: "identifier", Ancestors: []string{"declaration_list"}, ContainerPath: rustTraitAndImplContainers},
		DeclarationRule{NodeType: "const_item", Kind: "constant", NameField: "name", NameNodeType: "identifier", Ancestors: []string{"declaration_list", "impl_item"}},
		DeclarationRule{NodeType: "function_item", Kind: "function", NameField: "name", NameNodeType: "identifier", Ancestors: []string{"declaration_list"}, ContainerPath: rustModContainers},
		DeclarationRule{NodeType: "function_item", Kind: "method", NameField: "name", NameNodeType: "identifier", Ancestors: []string{"declaration_list"}, ContainerPath: rustTraitAndImplContainers},
		DeclarationRule{NodeType: "function_item", Kind: "method", NameField: "name", NameNodeType: "identifier", Ancestors: []string{"declaration_list", "impl_item"}},
		DeclarationRule{NodeType: "function_signature_item", Kind: "method", NameField: "name", NameNodeType: "identifier", Ancestors: []string{"declaration_list"}, ContainerPath: rustTraitAndImplContainers},
	)
	return rules
}

var rustParameterRules = []ParameterRule{
	{NodeType: "self_parameter", NameSelf: true},
	{NodeType: "parameter", NameField: "pattern", NameNodeType: "identifier", TypeField: "type", AnonymousPatterns: []string{"tuple_pattern", "struct_pattern", "slice_pattern", "reference_pattern", "ref_pattern"}},
	{NodeType: "variadic_parameter", NameSelf: true, Variadic: true},
	{NodeType: "type_parameter", NameField: "name", NameNodeType: "type_identifier", TypeField: "bounds", TypeOptional: true},
	{NodeType: "lifetime_parameter", NameField: "name", NameNodeType: "lifetime"},
	{NodeType: "const_parameter", NameField: "name", NameNodeType: "identifier", TypeField: "type"},
}

func rustSignatureRules() []SignatureRule {
	makeRule := func(node, kind string, ancestors []string, containers []ContainerRule, requireContainer bool) SignatureRule {
		return SignatureRule{
			NodeType:            node,
			Kind:                kind,
			NameField:           "name",
			NameNodeType:        "identifier",
			TypeParametersField: "type_parameters",
			ParametersField:     "parameters",
			ResultsField:        "return_type",
			ListNodeTypes:       []string{"parameters", "type_parameters"},
			ModifierNodeTypes:   []string{"visibility_modifier", "function_modifiers"},
			Parameters:          rustParameterRules,
			Ancestors:           ancestors,
			ContainerPath:       containers,
			RequireContainer:    requireContainer,
		}
	}
	return []SignatureRule{
		makeRule("function_item", "function", []string{"declaration_list"}, rustModContainers, true),
		makeRule("function_item", "method", []string{"declaration_list"}, rustTraitAndImplContainers, true),
		makeRule("function_item", "method", []string{"declaration_list", "impl_item"}, nil, false),
		makeRule("function_item", "method", []string{"declaration_list", "trait_item"}, nil, false),
		makeRule("function_signature_item", "method", []string{"declaration_list"}, rustTraitAndImplContainers, true),
		makeRule("function_item", "function", nil, nil, false),
	}
}

func rustCallArgumentRules() []CallArgumentRule {
	kinds := []ExpressionKindRule{
		{NodeType: "identifier", Kind: "identifier"},
		{NodeType: "scoped_identifier", Kind: "identifier"},
		{NodeType: "self", Kind: "identifier"},
		{NodeType: "field_expression", Kind: "selector"},
		{NodeType: "call_expression", Kind: "call"},
		{NodeType: "macro_invocation", Kind: "call"},
		{NodeType: "struct_expression", Kind: "composite_literal"},
		{NodeType: "array_expression", Kind: "composite_literal"},
		{NodeType: "tuple_expression", Kind: "composite_literal"},
		{NodeType: "unit_expression", Kind: "composite_literal"},
		{NodeType: "closure_expression", Kind: "func_literal"},
		{NodeType: "integer_literal", Kind: "literal"},
		{NodeType: "float_literal", Kind: "literal"},
		{NodeType: "string_literal", Kind: "literal"},
		{NodeType: "raw_string_literal", Kind: "literal"},
		{NodeType: "char_literal", Kind: "literal"},
		{NodeType: "boolean_literal", Kind: "literal"},
		{NodeType: "unary_expression", Kind: "unary"},
		{NodeType: "reference_expression", Kind: "unary"},
		{NodeType: "binary_expression", Kind: "binary"},
		{NodeType: "index_expression", Kind: "index"},
		{NodeType: "range_expression", Kind: "slice"},
		{NodeType: "type_cast_expression", Kind: "type_assertion"},
		{NodeType: "parenthesized_expression", Kind: "parenthesized"},
	}
	return []CallArgumentRule{
		{NodeType: "call_expression", ArgumentsField: "arguments", ListNodeType: "arguments", Kinds: kinds},
	}
}
