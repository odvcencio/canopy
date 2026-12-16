;; Class declarations
(class_declaration
  name: (identifier) @def.class)

;; Class with superclass (plain, generic or qualified type: the whole
;; type node is captured and cleaned by the scope builder)
(class_declaration
  name: (identifier) @def.class
  (superclass
    (_) @def.class.extends))

;; Class implementing interfaces
(class_declaration
  name: (identifier) @def.class
  (super_interfaces
    (type_list
      (_) @def.class.extends)))

;; Interface declarations
(interface_declaration
  name: (identifier) @def.interface)

;; Interface extending interfaces: interface I extends J, K
(interface_declaration
  name: (identifier) @def.interface
  (extends_interfaces
    (type_list
      (_) @def.class.extends)))

;; Interface extending a generic/qualified superinterface is covered by
;; the whole-type capture above; a single superinterface without a
;; type_list wrapper is not a shape the Java grammar produces.

;; Method declarations
(method_declaration
  name: (identifier) @def.method)

;; Method return types
(method_declaration
  type: (_) @def.function.return
  name: (identifier) @def.method)

;; Constructor declarations
(constructor_declaration
  name: (identifier) @def.method)

;; Field declarations
(field_declaration
  declarator: (variable_declarator
    name: (identifier) @def.field))

;; Local variable declarations
(local_variable_declaration
  declarator: (variable_declarator
    name: (identifier) @def.variable))

;; Import declarations
(import_declaration
  (_) @def.import)

;; Parameters
(formal_parameter
  name: (identifier) @def.param)

;; Parameter types
(formal_parameter
  type: (_) @def.param.type
  name: (identifier) @def.param)

;; Enum declarations
(enum_declaration
  name: (identifier) @def.type)

;; Enum implementing interfaces: enum E implements I, J
(enum_declaration
  name: (identifier) @def.type
  (super_interfaces
    (type_list
      (_) @def.class.extends)))

;; Record declarations and their implemented interfaces
(record_declaration
  name: (identifier) @def.type)

(record_declaration
  name: (identifier) @def.type
  (super_interfaces
    (type_list
      (_) @def.class.extends)))

;; References — method calls
(method_invocation
  name: (identifier) @ref.call)

;; References — field access
(field_access
  field: (identifier) @ref.member)

;; References — identifiers
(identifier) @ref
