package treesitter

import (
	"strings"

	"github.com/odvcencio/gotreesitter/grammars"
)

// curatedTagsQueries holds canopy-owned, complete tree-sitter tag queries for
// core languages.
//
// Canopy prefers these over gotreesitter's inferred queries because the
// inferred per-language overrides can be narrower than canopy needs. In
// particular, gotreesitter's Go override emits only function/method/call
// captures and drops `type_declaration` capture entirely; canopy's type
// metrics, method-set mapping, and refactor rename all depend on type
// definition symbols. Owning the query for core languages keeps canopy's
// symbol extraction stable across upstream inference changes.
//
// The map is the seed of a per-language calibration layer; add an entry for a
// language whenever the inferred query proves too narrow for canopy's analyses.
var curatedTagsQueries = map[string]string{
	"go": strings.Join([]string{
		"(function_declaration name: (identifier) @name) @definition.function",
		"(method_declaration name: (field_identifier) @name) @definition.method",
		"(type_declaration (type_spec name: (type_identifier) @name)) @definition.type",
		"(type_declaration (type_alias name: (type_identifier) @name)) @definition.type",
		"(call_expression function: (identifier) @name) @reference.call",
		"(call_expression function: (selector_expression field: (field_identifier) @name)) @reference.call",
	}, "\n"),
	"ruby": strings.Join([]string{
		// Containers: class and module names are constants or scoped constants.
		"(class name: (constant) @name) @definition.class",
		"(class name: (scope_resolution name: (constant) @name)) @definition.class",
		"(module name: (constant) @name) @definition.module",
		"(module name: (scope_resolution name: (constant) @name)) @definition.module",
		// Ordinary instance methods.
		"(method name: (identifier) @name) @definition.method",
		// Singleton / class methods (def self.foo).
		"(singleton_method name: (identifier) @name) @definition.method",
		// Call references; method names may be identifiers or constants.
		"(call method: [(identifier) @name (constant) @name]) @reference.call",
	}, "\n"),
	"kotlin": strings.Join([]string{
		`(class_declaration "interface" (type_identifier) @name) @definition.interface`,
		`(class_declaration (type_identifier) @name (enum_class_body)) @definition.enum`,
		`(class_declaration "class" (type_identifier) @name (class_body)) @definition.class`,
		`(class_declaration "class" (type_identifier) @name (primary_constructor) .) @definition.class`,
		`(class_declaration "class" (type_identifier) @name .) @definition.class`,
		`(object_declaration (type_identifier) @name) @definition.type`,
		`(class_body (function_declaration (simple_identifier) @name) @definition.method)`,
		`(source_file (function_declaration (simple_identifier) @name) @definition.function)`,
		`(statements (function_declaration (simple_identifier) @name) @definition.function)`,
		`(enum_entry (simple_identifier) @name) @definition.enum_member`,
		`(type_alias (type_identifier) @name) @definition.type`,
		`(call_expression (simple_identifier) @name) @reference.call`,
		`(call_expression (navigation_expression (navigation_suffix (simple_identifier) @name))) @reference.call`,
	}, "\n"),
	"php": strings.Join([]string{
		`(namespace_definition name: (namespace_name) @name) @definition.module`,
		`(class_declaration name: (name) @name) @definition.class`,
		`(interface_declaration name: (name) @name) @definition.interface`,
		`(trait_declaration name: (name) @name) @definition.trait`,
		`(enum_declaration name: (name) @name) @definition.type`,
		`(function_definition name: (name) @name) @definition.function`,
		`(method_declaration name: (name) @name) @definition.method`,
		`(function_call_expression function: (name) @name) @reference.call`,
		`(function_call_expression function: (qualified_name (name) @name .)) @reference.call`,
		`(member_call_expression name: (name) @name) @reference.call`,
		`(nullsafe_member_call_expression name: (name) @name) @reference.call`,
		`(scoped_call_expression name: (name) @name) @reference.call`,
		`(object_creation_expression (name) @name) @reference.call`,
		`(object_creation_expression (qualified_name (name) @name .)) @reference.call`,
	}, "\n"),
	"swift": strings.Join([]string{
		`(protocol_declaration name: (type_identifier) @name) @definition.interface`,
		`(class_declaration "class" name: (type_identifier) @name) @definition.class`,
		`(class_declaration "struct" name: (type_identifier) @name) @definition.struct`,
		`(class_declaration "enum" name: (type_identifier) @name) @definition.enum`,
		`(class_declaration "extension" name: (user_type (type_identifier) @name)) @definition.class`,
		`(init_declaration "init" @name) @definition.constructor`,
		`(protocol_function_declaration name: (simple_identifier) @name) @definition.method`,
		`(class_body (function_declaration name: (simple_identifier) @name) @definition.method)`,
		`(enum_class_body (function_declaration name: (simple_identifier) @name) @definition.method)`,
		`(source_file (function_declaration name: (simple_identifier) @name) @definition.function)`,
		`(statements (function_declaration name: (simple_identifier) @name) @definition.function)`,
		`(enum_entry (simple_identifier) @name) @definition.enum_member`,
		`(call_expression (simple_identifier) @name) @reference.call`,
		`(call_expression (navigation_expression suffix: (navigation_suffix suffix: (simple_identifier) @name))) @reference.call`,
	}, "\n"),
	"c_sharp": strings.Join([]string{
		`(namespace_declaration name: [(identifier) (qualified_name)] @name) @definition.module`,
		`(file_scoped_namespace_declaration name: [(identifier) (qualified_name)] @name) @definition.module`,
		`(class_declaration name: (identifier) @name) @definition.class`,
		`(interface_declaration name: (identifier) @name) @definition.interface`,
		`(struct_declaration name: (identifier) @name) @definition.struct`,
		`(record_declaration name: (identifier) @name) @definition.type`,
		`(enum_declaration name: (identifier) @name) @definition.type`,
		`(constructor_declaration name: (identifier) @name) @definition.constructor`,
		`(method_declaration name: (identifier) @name) @definition.method`,
		`(local_function_statement name: (identifier) @name) @definition.function`,
		`(invocation_expression function: (identifier) @name) @reference.call`,
		`(invocation_expression function: (generic_name (identifier) @name)) @reference.call`,
		`(invocation_expression function: (member_access_expression name: (identifier) @name)) @reference.call`,
		`(invocation_expression function: (member_access_expression name: (generic_name (identifier) @name))) @reference.call`,
		`(object_creation_expression type: (identifier) @name) @reference.call`,
		`(object_creation_expression type: (generic_name (identifier) @name)) @reference.call`,
	}, "\n"),
	"scala": strings.Join([]string{
		`(trait_definition name: (identifier) @name) @definition.interface`,
		`(class_definition name: (identifier) @name) @definition.class`,
		`(object_definition name: (identifier) @name) @definition.object`,
		`(enum_definition name: (identifier) @name) @definition.enum`,
		`(template_body (function_declaration name: (identifier) @name) @definition.method)`,
		`(template_body (function_definition name: (identifier) @name) @definition.method)`,
		`(compilation_unit (function_declaration name: (identifier) @name) @definition.function)`,
		`(compilation_unit (function_definition name: (identifier) @name) @definition.function)`,
		`(simple_enum_case (identifier) @name) @definition.enum_member`,
		`(call_expression function: (identifier) @name) @reference.call`,
		`(call_expression function: (field_expression field: (identifier) @name)) @reference.call`,
		`(call_expression function: (generic_function function: (identifier) @name)) @reference.call`,
		`(call_expression function: (generic_function function: (field_expression field: (identifier) @name))) @reference.call`,
		`(instance_expression (type_identifier) @name) @reference.call`,
	}, "\n"),
	"dart": strings.Join([]string{
		`(class_definition (identifier) @name) @definition.class`,
		`(enum_declaration (identifier) @name) @definition.type`,
		`(enum_constant (identifier) @name) @definition.enum_member`,
		`(mixin_declaration (identifier) @name) @definition.mixin`,
		`(method_signature (function_signature (identifier) @name)) @definition.method`,
		`(program (function_signature (identifier) @name) @definition.function)`,
		`(constructor_signature (identifier) @name) @definition.constructor`,
		`(getter_signature (identifier) @name) @definition.method`,
		`(setter_signature (identifier) @name) @definition.method`,
		`((identifier) @name @reference.call . (selector (argument_part)))`,
		`((selector (unconditional_assignable_selector (identifier) @name)) @reference.call . (selector (argument_part)))`,
		`((selector (conditional_assignable_selector (identifier) @name)) @reference.call . (selector (argument_part)))`,
	}, "\n"),
	"lua": strings.Join([]string{
		`(function_declaration (identifier) @name) @definition.function`,
		`(function_declaration (dot_index_expression (identifier) @name .)) @definition.method`,
		`(function_declaration (method_index_expression (identifier) @name .)) @definition.method`,
		`(function_call name: (identifier) @name) @reference.call`,
		`(function_call name: (dot_index_expression field: (identifier) @name)) @reference.call`,
		`(function_call name: (method_index_expression method: (identifier) @name)) @reference.call`,
	}, "\n"),
	"luau": strings.Join([]string{
		`(function_declaration (identifier) @name) @definition.function`,
		`(function_declaration (dot_index_expression (identifier) @name .)) @definition.method`,
		`(function_declaration (method_index_expression (identifier) @name .)) @definition.method`,
		`(function_call name: (identifier) @name) @reference.call`,
		`(function_call name: (dot_index_expression field: (identifier) @name)) @reference.call`,
		`(function_call name: (method_index_expression method: (identifier) @name)) @reference.call`,
	}, "\n"),
	"fsharp": strings.Join([]string{
		`(type_definition [(record_type_defn (type_name type_name: (long_identifier) @name)) (union_type_defn (type_name type_name: (long_identifier) @name)) (enum_type_defn (type_name type_name: (long_identifier) @name)) (type_abbrev_defn (type_name type_name: (long_identifier) @name)) (anon_type_defn (type_name type_name: (long_identifier) @name)) (interface_type_defn (type_name type_name: (long_identifier) @name)) (delegate_type_defn (type_name type_name: (long_identifier) @name)) (type_declaration (type_name type_name: (long_identifier) @name))]) @definition.type`,
		`(type_definition [(record_type_defn (type_name (identifier) @name)) (union_type_defn (type_name (identifier) @name)) (enum_type_defn (type_name (identifier) @name)) (type_abbrev_defn (type_name (identifier) @name)) (anon_type_defn (type_name (identifier) @name)) (interface_type_defn (type_name (identifier) @name)) (delegate_type_defn (type_name (identifier) @name)) (type_declaration (type_name (identifier) @name))]) @definition.type`,
		`(function_or_value_defn (function_declaration_left (identifier) @name)) @definition.function`,
		`(member_defn (method_or_prop_defn (property_or_ident (identifier) @name .))) @definition.method`,
		`(named_module name: (long_identifier) @name) @definition.module`,
		`(namespace name: (long_identifier) @name) @definition.module`,
		`(module_defn (identifier) @name) @definition.module`,
		`(exception_definition exception_name: (long_identifier) @name) @definition.exception`,
		`(application_expression . (long_identifier_or_op (identifier) @name)) @reference.call`,
		`(application_expression . (long_identifier_or_op (long_identifier (identifier) @name .))) @reference.call`,
		`(application_expression . (dot_expression (long_identifier_or_op (identifier) @name) .)) @reference.call`,
	}, "\n"),
	"elixir": strings.Join([]string{
		`(call (identifier) @_head (arguments (alias) @name) (#eq? @_head "defmodule")) @definition.module`,
		`(call (identifier) @_head (arguments (call (identifier) @name)) (#any-of? @_head "def" "defp" "defmacro" "defmacrop")) @definition.function`,
		`((call (identifier) @name) @reference.call (#not-any-of? @name "defmodule" "def" "defp" "defmacro" "defmacrop" "defprotocol" "defimpl" "defstruct" "alias" "import" "require" "use"))`,
		`(call (dot (identifier) @name .)) @reference.call`,
	}, "\n"),
	"julia": strings.Join([]string{
		`(module_definition (identifier) @name) @definition.module`,
		`(struct_definition (type_head (identifier) @name)) @definition.type`,
		`(abstract_definition (type_head (identifier) @name)) @definition.type`,
		`(function_definition (signature (call_expression (identifier) @name))) @definition.function`,
		`(assignment . (call_expression (identifier) @name)) @definition.function`,
		`(const_statement (assignment . (identifier) @name)) @definition.constant`,
		`(call_expression (identifier) @name) @reference.call`,
		`(call_expression (field_expression (identifier) @name .)) @reference.call`,
	}, "\n"),
	"c": strings.Join([]string{
		`(function_definition (function_declarator (identifier) @name)) @definition.function`,
		`(function_definition (function_declarator (field_identifier) @name)) @definition.function`,
		`(function_definition (pointer_declarator (function_declarator (identifier) @name))) @definition.function`,
		`(function_definition (pointer_declarator (pointer_declarator (function_declarator (identifier) @name)))) @definition.function`,
		`(type_definition (type_identifier) @name) @definition.type`,
		`(struct_specifier (type_identifier) @name) @definition.type`,
		`(call_expression (identifier) @name) @reference.call`,
		`(call_expression (field_expression (field_identifier) @name)) @reference.call`,
	}, "\n"),
	"cpp": strings.Join([]string{
		`(namespace_definition name: (namespace_identifier) @name) @definition.module`,
		`(function_definition (function_declarator (identifier) @name)) @definition.function`,
		`(function_definition (function_declarator (field_identifier) @name)) @definition.method`,
		`(function_definition (function_declarator (qualified_identifier name: (identifier) @name))) @definition.method`,
		`(function_definition (pointer_declarator (function_declarator (identifier) @name))) @definition.function`,
		`(function_definition (pointer_declarator (pointer_declarator (function_declarator (identifier) @name)))) @definition.function`,
		`(function_definition (pointer_declarator (function_declarator (field_identifier) @name))) @definition.method`,
		`(function_definition (pointer_declarator (function_declarator (qualified_identifier name: (identifier) @name)))) @definition.method`,
		`(function_definition (reference_declarator (function_declarator (identifier) @name))) @definition.function`,
		`(function_definition (reference_declarator (function_declarator (qualified_identifier name: (identifier) @name)))) @definition.method`,
		`(type_definition (type_identifier) @name) @definition.type`,
		`(class_specifier (type_identifier) @name) @definition.class`,
		`(struct_specifier (type_identifier) @name) @definition.type`,
		`(call_expression (identifier) @name) @reference.call`,
		`(call_expression (field_expression (field_identifier) @name)) @reference.call`,
		`(call_expression function: (qualified_identifier name: (identifier) @name)) @reference.call`,
	}, "\n"),
	"javascript": strings.Join([]string{
		`(function_declaration (identifier) @name) @definition.function`,
		`(method_definition (property_identifier) @name) @definition.method`,
		`(class_declaration (identifier) @name) @definition.class`,
		`(variable_declarator name: (identifier) @name value: (arrow_function)) @definition.function`,
		`(variable_declarator name: (identifier) @name value: (function_expression)) @definition.function`,
		`(call_expression (identifier) @name) @reference.call`,
		`(call_expression (member_expression (property_identifier) @name)) @reference.call`,
		`(new_expression constructor: (identifier) @name) @reference.call`,
		`(new_expression constructor: (member_expression property: (property_identifier) @name)) @reference.call`,
	}, "\n"),
	"typescript": strings.Join([]string{
		`(function_declaration (identifier) @name) @definition.function`,
		`(method_definition (property_identifier) @name) @definition.method`,
		`(class_declaration (type_identifier) @name) @definition.class`,
		`(interface_declaration (type_identifier) @name) @definition.interface`,
		`(enum_declaration (identifier) @name) @definition.type`,
		`(type_alias_declaration name: (type_identifier) @name) @definition.type`,
		`(variable_declarator name: (identifier) @name value: (arrow_function)) @definition.function`,
		`(variable_declarator name: (identifier) @name value: (function_expression)) @definition.function`,
		`(call_expression (identifier) @name) @reference.call`,
		`(call_expression (member_expression (property_identifier) @name)) @reference.call`,
		`(new_expression constructor: (identifier) @name) @reference.call`,
		`(new_expression constructor: (member_expression property: (property_identifier) @name)) @reference.call`,
	}, "\n"),
	"tsx": strings.Join([]string{
		`(function_declaration (identifier) @name) @definition.function`,
		`(method_definition (property_identifier) @name) @definition.method`,
		`(class_declaration (type_identifier) @name) @definition.class`,
		`(interface_declaration (type_identifier) @name) @definition.interface`,
		`(enum_declaration (identifier) @name) @definition.type`,
		`(type_alias_declaration name: (type_identifier) @name) @definition.type`,
		`(variable_declarator name: (identifier) @name value: (arrow_function)) @definition.function`,
		`(variable_declarator name: (identifier) @name value: (function_expression)) @definition.function`,
		`(call_expression (identifier) @name) @reference.call`,
		`(call_expression (member_expression (property_identifier) @name)) @reference.call`,
		`(new_expression constructor: (identifier) @name) @reference.call`,
		`(new_expression constructor: (member_expression property: (property_identifier) @name)) @reference.call`,
	}, "\n"),
	"java": strings.Join([]string{
		`(method_declaration name: (identifier) @name) @definition.method`,
		`(class_declaration name: (identifier) @name) @definition.class`,
		`(interface_declaration name: (identifier) @name) @definition.interface`,
		`(enum_declaration name: (identifier) @name) @definition.type`,
		`(record_declaration name: (identifier) @name) @definition.type`,
		`(constructor_declaration name: (identifier) @name) @definition.constructor`,
		`(method_invocation name: (identifier) @name) @reference.call`,
		`(object_creation_expression type: (type_identifier) @name) @reference.call`,
	}, "\n"),
	"teal": strings.Join([]string{
		`(function_statement (identifier) @name) @definition.function`,
		`(function_call (identifier) @name) @reference.call`,
	}, "\n"),
}

// supplementalTagsQueries holds small per-language capture additions appended
// to a resolved inferred or curated query. Each entry patches a single known
// gap without replacing the base query, which must keep resolving all of its
// existing captures.
var supplementalTagsQueries = map[string]string{
	// gotreesitter's inferred Rust tag query indexes function definitions and
	// call references but drops `type_item` aliases, a common exported API
	// form. Capture the alias name as a type definition.
	"rust": strings.Join([]string{
		"(type_item name: (type_identifier) @name) @definition.type",
	}, "\n"),
	"zig": strings.Join([]string{
		"(call_expression (identifier) @name) @reference.call",
		"(call_expression (field_expression (identifier) @name .)) @reference.call",
	}, "\n"),
	"ocaml": strings.Join([]string{
		"(application_expression function: (value_path (value_name) @name)) @reference.call",
		"(method_invocation (method_name) @name) @reference.call",
	}, "\n"),
	"erlang": strings.Join([]string{
		"(call (atom) @name) @reference.call",
	}, "\n"),
	"solidity": strings.Join([]string{
		"(call_expression function: (expression (identifier) @name)) @reference.call",
		"(call_expression function: (expression (member_expression property: (identifier) @name))) @reference.call",
		"(modifier_invocation (identifier) @name) @reference.call",
	}, "\n"),
	"sql": strings.Join([]string{
		"(function_call (identifier) @name) @reference.call",
	}, "\n"),
	"groovy": strings.Join([]string{
		"(function_call (identifier) @name) @reference.call",
		"(function_call (dotted_identifier (identifier) @name .)) @reference.call",
	}, "\n"),
	"crystal": strings.Join([]string{
		"(call method: (identifier) @name) @reference.call",
	}, "\n"),
	"d": strings.Join([]string{
		"(call_expression (identifier) @name) @reference.call",
		"(call_expression (type (identifier) @name .)) @reference.call",
	}, "\n"),
	"v": strings.Join([]string{
		"(call_expression (reference_expression (identifier) @name)) @reference.call",
		"(call_expression (selector_expression (reference_expression (identifier) @name) .)) @reference.call",
	}, "\n"),
	"bash": `(command name: (command_name (word) @name)) @reference.call`,
	"fish": `(command name: (word) @name) @reference.call`,
	"powershell": strings.Join([]string{
		"(command (command_name) @name) @reference.call",
		"(invokation_expression (member_name (simple_name) @name)) @reference.call",
	}, "\n"),
	"clojure":    `((list_lit . (sym_lit (sym_name) @name)) @reference.call (#not-any-of? @name "defn" "defn-" "def" "defmacro" "ns" "let" "fn" "if" "do"))`,
	"commonlisp": `((list_lit . (sym_lit) @name) @reference.call (#not-any-of? @name "defun" "defvar" "defparameter" "defmacro" "let" "if" "progn"))`,
	"scheme":     `((list . (symbol) @name) @reference.call (#not-any-of? @name "define" "lambda" "let" "if" "begin"))`,
	"matlab":     `(function_call name: (identifier) @name) @reference.call`,
	"move":       `(call_expression (name_access_chain (identifier) @name .)) @reference.call`,
	"wgsl":       `(type_constructor_or_function_call_expression (type_declaration (identifier) @name)) @reference.call`,
	"objc": strings.Join([]string{
		"(class_interface . (identifier) @name) @definition.class",
		"(class_implementation (identifier) @name) @definition.class",
		"(protocol_declaration (identifier) @name) @definition.interface",
		"(message_expression (identifier) @name .) @reference.call",
	}, "\n"),
}

// ResolveTagsQuery returns the tree-sitter tags query canopy should use for a
// language entry, in priority order:
//
//  1. an explicit query already set on the entry (caller override),
//  2. canopy's curated query for the language,
//  3. gotreesitter's inferred query.
//
// It returns "" when none of the above yields a query.
func ResolveTagsQuery(entry grammars.LangEntry) string {
	if strings.TrimSpace(entry.TagsQuery) != "" {
		return entry.TagsQuery
	}
	base := curatedTagsQueries[entry.Name]
	if strings.TrimSpace(base) == "" {
		base = grammars.ResolveTagsQuery(entry)
	}
	supplemental := supplementalTagsQueries[entry.Name]
	if strings.TrimSpace(base) == "" || strings.TrimSpace(supplemental) == "" {
		return base
	}
	return base + "\n" + supplemental
}
