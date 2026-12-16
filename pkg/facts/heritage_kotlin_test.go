package facts_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/odvcencio/gotreesitter"
	"github.com/odvcencio/gotreesitter/grammars"
	gtsfacts "m31labs.dev/canopy/pkg/facts"
)

// kotlinRef builds a want row for one Kotlin delegation parent. ParentNodeType
// is always the user_type: constructor arguments and explicit-delegation
// ("by impl") expressions are excluded from Parent by construction.
func kotlinRef(nodeType, name string, start, end uint32, parent, parentName string, parentStart, parentNameStart uint32) gtsfacts.HeritageRef {
	return heritageRefNamed("kotlin", nodeType, name, start, end, "base", parent, "user_type", parentStart, parentName, parentNameStart)
}

func parseKotlinTree(t *testing.T, src string) (*gotreesitter.Tree, *gotreesitter.Language) {
	t.Helper()
	entry := grammars.DetectLanguage("a.kt")
	if entry == nil {
		t.Fatal("DetectLanguage(a.kt) returned nil")
	}
	lang := entry.Language()
	parser := gotreesitter.NewParser(lang)
	var tree *gotreesitter.Tree
	var err error
	if entry.TokenSourceFactory != nil {
		tree, err = parser.ParseWithTokenSource([]byte(src), entry.TokenSourceFactory([]byte(src), lang))
	} else {
		tree, err = parser.Parse([]byte(src))
	}
	if err != nil || tree == nil || tree.RootNode() == nil {
		t.Fatalf("parse %q failed: %v", src, err)
	}
	return tree, lang
}

// checkKotlinHeritageCases clones checkHeritageCases for Kotlin: it checks
// that ExtractHeritage and FactProgram.ExtractInto both return exactly want,
// and that every row's Parent and ParentName-final-segment slices match
// their byte ranges in the source.
func checkKotlinHeritageCases(t *testing.T, cases []heritageCase) {
	t.Helper()
	entry := grammars.DetectLanguage("a.kt")
	if entry == nil {
		t.Fatal("DetectLanguage(a.kt) returned nil")
	}
	lang := entry.Language()
	program, err := gtsfacts.NewFactProgram(lang, gtsfacts.FactHeritage)
	if err != nil {
		t.Fatalf("NewFactProgram: %v", err)
	}
	var facts gtsfacts.FactSet
	for _, tc := range cases {
		tree, _ := parseKotlinTree(t, tc.src)
		if got := tree.RootNode().HasError(); got != tc.hasError {
			t.Errorf("%q: HasError = %v, want %v (%s)", tc.src, got, tc.hasError, tree.RootNode().SExpr(lang))
		}
		direct := gtsfacts.ExtractHeritage(tree)
		program.ExtractInto(tree, &facts)
		if !slices.Equal(direct, tc.want) {
			t.Errorf("%q: ExtractHeritage =\n%+v\nwant\n%+v", tc.src, direct, tc.want)
		}
		if !slices.Equal(facts.Heritage, tc.want) {
			t.Errorf("%q: FactProgram heritage =\n%+v\nwant\n%+v", tc.src, facts.Heritage, tc.want)
		}
		for _, r := range direct {
			if r.Kind != "base" {
				t.Errorf("%q: heritage kind = %q, want base", tc.src, r.Kind)
			}
			if r.ParentStartByte > r.ParentEndByte || r.ParentEndByte > uint32(len(tc.src)) || tc.src[r.ParentStartByte:r.ParentEndByte] != r.Parent {
				t.Errorf("%q: parent %q does not match its range %d-%d", tc.src, r.Parent, r.ParentStartByte, r.ParentEndByte)
				continue
			}
			if r.ParentName == "" {
				if r.ParentNameStartByte != 0 || r.ParentNameEndByte != 0 {
					t.Errorf("%q: parent %q has empty ParentName but span %d-%d", tc.src, r.Parent, r.ParentNameStartByte, r.ParentNameEndByte)
				}
				continue
			}
			segment := r.ParentName
			if idx := strings.LastIndex(r.ParentName, "."); idx >= 0 {
				segment = r.ParentName[idx+1:]
			}
			if r.ParentNameStartByte > r.ParentNameEndByte || r.ParentNameEndByte > uint32(len(tc.src)) ||
				tc.src[r.ParentNameStartByte:r.ParentNameEndByte] != segment ||
				r.ParentNameStartByte < r.ParentStartByte || r.ParentNameEndByte > r.ParentEndByte {
				t.Errorf("%q: parent %q ParentName %q segment %q does not match its range %d-%d", tc.src, r.Parent, r.ParentName, segment, r.ParentNameStartByte, r.ParentNameEndByte)
			}
		}
		tree.Release()
	}
}

// TestKotlinHeritage pins Kotlin heritage extraction from delegation_specifier
// nodes: constructor_invocation (user_type only, no "(x)"), plain user_type
// (interfaces), and explicit_delegation (user_type only, no "by impl"), all
// reported as Kind "base" (issue #2103). The verified fwcd/tree-sitter-kotlin
// shape places delegation_specifier nodes directly under class_declaration /
// object_declaration.
func TestKotlinHeritage(t *testing.T) {
	classDecl := "class_declaration"
	type R = []gtsfacts.HeritageRef
	checkKotlinHeritageCases(t, []heritageCase{
		{src: "class Child(x: Int) : Base(x), I, pkg.Marker { }\n", want: R{
			kotlinRef(classDecl, "Child", 0, 48, "Base", "Base", 22, 22),
			kotlinRef(classDecl, "Child", 0, 48, "I", "I", 31, 31),
			kotlinRef(classDecl, "Child", 0, 48, "pkg.Marker", "pkg.Marker", 34, 38),
		}},
		{src: "class C : Alias<String>()\n", want: R{
			kotlinRef(classDecl, "C", 0, 25, "Alias<String>", "Alias", 10, 10),
		}},
		{src: "class C : Alias<String>(x)\n", want: R{
			kotlinRef(classDecl, "C", 0, 26, "Alias<String>", "Alias", 10, 10),
		}},
		{src: "class C : pkg.Outer<A>.Inner<B>()\n", want: R{
			kotlinRef(classDecl, "C", 0, 33, "pkg.Outer<A>.Inner<B>", "pkg.Outer.Inner", 10, 23),
		}},
		{src: "class C : Base<String>(x), I by impl, J\n", want: R{
			kotlinRef(classDecl, "C", 0, 39, "Base<String>", "Base", 10, 10),
			kotlinRef(classDecl, "C", 0, 39, "I", "I", 27, 27),
			kotlinRef(classDecl, "C", 0, 39, "J", "J", 38, 38),
		}},
		{src: "interface I : pkg.Marker\n", want: R{
			kotlinRef(classDecl, "I", 0, 24, "pkg.Marker", "pkg.Marker", 14, 18),
		}},
		{src: "interface I<T> : Base<T>\n", want: R{
			kotlinRef(classDecl, "I", 0, 24, "Base<T>", "Base", 17, 17),
		}},
		{src: "object O : I, J by impl { }\n", want: R{
			kotlinRef("object_declaration", "O", 0, 27, "I", "I", 11, 11),
			kotlinRef("object_declaration", "O", 0, 27, "J", "J", 14, 14),
		}},
		{src: "class C : pkg.I by impl\n", want: R{
			kotlinRef(classDecl, "C", 0, 23, "pkg.I", "pkg.I", 10, 14),
		}},
		{src: "class C : /*c*/ Base()\n", want: R{
			kotlinRef(classDecl, "C", 0, 22, "Base", "Base", 16, 16),
		}},
		{src: "data class D(val x: Int) : Base()\n", want: R{
			kotlinRef(classDecl, "D", 0, 33, "Base", "Base", 27, 27),
		}},
		{src: "enum class E : I { A }\n", want: R{
			kotlinRef(classDecl, "E", 0, 22, "I", "I", 15, 15),
		}},
		// No delegation: primary-constructor parameters are not parents.
		{src: "class C(x: Int)\n"},
		{src: "class Plain\n"},
		{src: "object O {}\n"},
		{src: ""},
		// A secondary constructor's delegation call lives in class_body and
		// must not become a parent of the enclosing class.
		{src: "class C {\n constructor(x: Int) : this(x) { }\n}\n"},
		// An anonymous object literal is not an object_declaration.
		{src: "val o = object : I { }\n"},
		// A nested class in class_body is visited as its own definition,
		// with only its own direct delegation_specifier counted for it.
		{src: "class C : Base(x) {\n class Inner : Nested() {}\n}\n", want: R{
			kotlinRef(classDecl, "C", 0, 48, "Base", "Base", 10, 10),
			kotlinRef(classDecl, "Inner", 21, 46, "Nested", "Nested", 35, 35),
		}},
	})
}

// TestKotlinDefinitionSpans pins that class_declaration and object_declaration
// are definitions (Kind "class") so heritage rows carry the declared name.
func TestKotlinDefinitionSpans(t *testing.T) {
	src := "class Child : Base()\nobject Registry : I {}\n"
	tree, lang := parseKotlinTree(t, src)
	defer tree.Release()
	for _, spans := range [][]gtsfacts.DefinitionSpan{
		gtsfacts.ExtractDefinitionSpans(tree),
	} {
		found := map[string]gtsfacts.DefinitionSpan{}
		for _, s := range spans {
			found[s.Name] = s
		}
		child, ok := found["Child"]
		if !ok || child.Kind != "class" || child.NodeType != "class_declaration" || child.Lang != lang.Name ||
			src[child.NameStartByte:child.NameEndByte] != "Child" {
			t.Errorf("Child span = %+v, ok=%v", child, ok)
		}
		registry, ok := found["Registry"]
		if !ok || registry.Kind != "class" || registry.NodeType != "object_declaration" ||
			src[registry.NameStartByte:registry.NameEndByte] != "Registry" {
			t.Errorf("Registry span = %+v, ok=%v", registry, ok)
		}
	}
	program, err := gtsfacts.NewFactProgram(lang, gtsfacts.FactDefinitions|gtsfacts.FactHeritage)
	if err != nil {
		t.Fatal(err)
	}
	facts := program.Extract(tree)
	if !slices.Equal(facts.Definitions, gtsfacts.ExtractDefinitionSpans(tree)) {
		t.Errorf("FactProgram definitions differ:\n%+v\n%+v", facts.Definitions, gtsfacts.ExtractDefinitionSpans(tree))
	}
	if !slices.Equal(facts.Heritage, gtsfacts.ExtractHeritage(tree)) {
		t.Errorf("FactProgram heritage differs:\n%+v\n%+v", facts.Heritage, gtsfacts.ExtractHeritage(tree))
	}
}
