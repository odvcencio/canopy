;; Kotlin scope rules (fwcd/tree-sitter-kotlin grammar).
;;
;; Interfaces and enums are class_declaration nodes distinguished by
;; their leading keyword token / enum_class_body, so those patterns come
;; before the generic class pattern; the scope builder deduplicates the
;; overlapping name captures by name+position, keeping the first kind.
;; Heritage (delegation specifiers) is also extracted by the facts
;; pass in BuildFileScope, which joins parents to these definitions by
;; declaration span; the delegation patterns below capture the plain
;; user_type so .scm-only consumers see bases too.

;; Interface declarations: interface I : J
(class_declaration "interface" (type_identifier) @def.interface)
(class_declaration "interface" (type_identifier) @def.interface
  (delegation_specifier (user_type) @def.class.extends))
(class_declaration "interface" (type_identifier) @def.interface
  (delegation_specifier (constructor_invocation (user_type) @def.class.extends)))
(class_declaration "interface" (type_identifier) @def.interface
  (delegation_specifier (explicit_delegation (user_type) @def.class.extends)))

;; Enum class declarations: enum class E : I { A, B }
(class_declaration (type_identifier) @def.type (enum_class_body))
(class_declaration "enum" (type_identifier) @def.type
  (delegation_specifier (user_type) @def.class.extends))
(class_declaration "enum" (type_identifier) @def.type
  (delegation_specifier (constructor_invocation (user_type) @def.class.extends)))
(class_declaration "enum" (type_identifier) @def.type
  (delegation_specifier (explicit_delegation (user_type) @def.class.extends)))

;; Class declarations: class C : Base(x), I, J by impl
;; (data/sealed/annotation/inner classes share this shape, with a
;; modifiers node before the name)
(class_declaration "class" (type_identifier) @def.class)
(class_declaration "class" (type_identifier) @def.class
  (delegation_specifier (user_type) @def.class.extends))
(class_declaration "class" (type_identifier) @def.class
  (delegation_specifier (constructor_invocation (user_type) @def.class.extends)))
(class_declaration "class" (type_identifier) @def.class
  (delegation_specifier (explicit_delegation (user_type) @def.class.extends)))

;; Object declarations: object O : I, J by impl
(object_declaration (type_identifier) @def.class)
(object_declaration (type_identifier) @def.class
  (delegation_specifier (user_type) @def.class.extends))
(object_declaration (type_identifier) @def.class
  (delegation_specifier (constructor_invocation (user_type) @def.class.extends)))
(object_declaration (type_identifier) @def.class
  (delegation_specifier (explicit_delegation (user_type) @def.class.extends)))

;; Methods inside a class/object/enum body
(class_body
  (function_declaration (simple_identifier) @def.method))
(enum_class_body
  (function_declaration (simple_identifier) @def.method))

;; Function declarations (top-level, local and members not caught above)
(function_declaration (simple_identifier) @def.function)

;; Function return types
(function_declaration
  (simple_identifier) @def.function
  (function_value_parameters)
  (user_type) @def.function.return)

;; Property declarations: val/var at top level, in classes and locally
(property_declaration
  (variable_declaration (simple_identifier) @def.variable))
(property_declaration
  (variable_declaration
    (simple_identifier) @def.variable
    (user_type) @def.variable.type))

;; Function parameters and their types
(parameter (simple_identifier) @def.param)
(parameter
  (simple_identifier) @def.param
  (user_type) @def.param.type)

;; Primary-constructor parameters (including val/var properties)
(class_parameter (simple_identifier) @def.param)
(class_parameter
  (simple_identifier) @def.param
  (user_type) @def.param.type)

;; Type aliases
(type_alias (type_identifier) @def.type)

;; Enum entries
(enum_entry (simple_identifier) @def.field)

;; Imports; the aliased form also captures the local alias name
(import_header (identifier) @def.import.path)
(import_header
  (identifier) @def.import.path
  (import_alias (type_identifier) @def.import.alias))

;; References — calls
(call_expression (simple_identifier) @ref.call)
(call_expression
  (navigation_expression
    (navigation_suffix (simple_identifier) @ref.call)))

;; References — navigation (obj.member)
(navigation_expression
  (simple_identifier) @ref.operand
  (navigation_suffix (simple_identifier) @ref.member))

;; References — plain identifiers and type names
(simple_identifier) @ref
(type_identifier) @ref
