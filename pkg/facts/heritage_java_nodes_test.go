package facts_test

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/odvcencio/gotreesitter"
	"github.com/odvcencio/gotreesitter/grammars"
	gtsfacts "m31labs.dev/canopy/pkg/facts"
)

type heritageCase struct {
	src      string
	hasError bool
	want     []gtsfacts.HeritageRef
}

func heritageRef(lang, nodeType, name string, start, end uint32, kind, parent, parentNodeType string, parentStart uint32) gtsfacts.HeritageRef {
	ref := gtsfacts.HeritageRef{Lang: lang, Kind: kind, Name: name, Parent: parent, NodeType: nodeType,
		StartByte: start, EndByte: end, ParentStartByte: parentStart, ParentEndByte: parentStart + uint32(len(parent)),
		ParentNodeType: parentNodeType}
	if clean, relStart, relEnd, ok := cleanJavaParentName(parent); ok {
		ref.ParentName = clean
		ref.ParentNameStartByte = parentStart + uint32(relStart)
		ref.ParentNameEndByte = parentStart + uint32(relEnd)
	}
	return ref
}

// heritageRefNamed builds a want with an explicit clean parent name; its final
// segment starts at parentNameStart. An empty parentName leaves both spans 0.
func heritageRefNamed(lang, nodeType, name string, start, end uint32, kind, parent, parentNodeType string, parentStart uint32, parentName string, parentNameStart uint32) gtsfacts.HeritageRef {
	ref := gtsfacts.HeritageRef{Lang: lang, Kind: kind, Name: name, Parent: parent, NodeType: nodeType,
		StartByte: start, EndByte: end, ParentStartByte: parentStart, ParentEndByte: parentStart + uint32(len(parent)),
		ParentNodeType: parentNodeType, ParentName: parentName}
	if parentName != "" {
		segment := parentName
		if idx := strings.LastIndex(parentName, "."); idx >= 0 {
			segment = parentName[idx+1:]
		}
		ref.ParentNameStartByte = parentNameStart
		ref.ParentNameEndByte = parentNameStart + uint32(len(segment))
	}
	return ref
}

// cleanJavaParentName independently derives the expected ParentName for a
// Java parent text: leading @annotations (with balanced argument lists) and
// <...> type arguments are stripped, remaining depth-0 identifiers are joined
// with ".", and the last identifier's relative span is returned.
func cleanJavaParentName(parent string) (string, int, int, bool) {
	i := 0
	for {
		i = skipTestSpaces(parent, i)
		if i >= len(parent) || parent[i] != '@' {
			break
		}
		i++
		for i < len(parent) && (isTestIdentByte(parent[i]) || parent[i] == '.') {
			i++
		}
		i = skipTestSpaces(parent, i)
		if i < len(parent) && parent[i] == '(' {
			next, ok := skipTestBalanced(parent, i)
			if !ok {
				return "", 0, 0, false
			}
			i = next
		}
	}
	var segments []string
	lastStart, lastEnd := 0, 0
	depth := 0
	for j := i; j < len(parent); {
		c := parent[j]
		switch {
		case c == '"' || c == '\'':
			next, ok := skipTestLiteral(parent, j)
			if !ok {
				return "", 0, 0, false
			}
			j = next
		case c == '<':
			depth++
			j++
		case c == '>':
			if depth > 0 {
				depth--
			}
			j++
		case depth == 0 && isTestIdentStart(parent[j]):
			start := j
			for j < len(parent) && isTestIdentByte(parent[j]) {
				j++
			}
			segments = append(segments, parent[start:j])
			lastStart, lastEnd = start, j
		default:
			j++
		}
	}
	if len(segments) == 0 {
		return "", 0, 0, false
	}
	return strings.Join(segments, "."), lastStart, lastEnd, true
}

func isTestIdentStart(c byte) bool {
	return c == '_' || c == '$' || ('A' <= c && c <= 'Z') || ('a' <= c && c <= 'z') || c >= 0x80
}

func isTestIdentByte(c byte) bool {
	return isTestIdentStart(c) || ('0' <= c && c <= '9')
}

func skipTestSpaces(s string, i int) int {
	for i < len(s) && (s[i] == ' ' || s[i] == '\t' || s[i] == '\n' || s[i] == '\r' || s[i] == '\f') {
		i++
	}
	return i
}

func skipTestLiteral(s string, i int) (int, bool) {
	quote := s[i]
	i++
	for i < len(s) {
		if s[i] == '\\' {
			i += 2
			continue
		}
		if s[i] == quote {
			return i + 1, true
		}
		i++
	}
	return i, false
}

func skipTestBalanced(s string, i int) (int, bool) {
	depth := 0
	for i < len(s) {
		switch s[i] {
		case '"', '\'':
			next, ok := skipTestLiteral(s, i)
			if !ok {
				return i, false
			}
			i = next
			continue
		case '(':
			depth++
		case ')':
			depth--
			if depth == 0 {
				return i + 1, true
			}
		}
		i++
	}
	return i, false
}

// checkHeritageCases parses each source (syntax errors allowed) and checks
// that ExtractHeritage and FactProgram.ExtractInto both return exactly want.
func checkHeritageCases(t *testing.T, lang *gotreesitter.Language, cases []heritageCase) {
	t.Helper()
	program, err := gtsfacts.NewFactProgram(lang, gtsfacts.FactHeritage)
	if err != nil {
		t.Fatalf("NewFactProgram: %v", err)
	}
	var facts gtsfacts.FactSet
	for _, tc := range cases {
		tree, err := gotreesitter.NewParser(lang).Parse([]byte(tc.src))
		if err != nil || tree == nil || tree.RootNode() == nil {
			t.Fatalf("%q: parse failed: %v", tc.src, err)
		}
		if got := tree.RootNode().HasError(); got != tc.hasError {
			t.Errorf("%q: HasError = %v, want %v", tc.src, got, tc.hasError)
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
			if r.ParentStartByte > r.ParentEndByte || r.ParentEndByte > uint32(len(tc.src)) || tc.src[r.ParentStartByte:r.ParentEndByte] != r.Parent {
				t.Errorf("%q: parent %q does not match its range %d-%d", tc.src, r.Parent, r.ParentStartByte, r.ParentEndByte)
				continue
			}
			// ParentName invariants: empty name means zero spans; otherwise
			// the span is the final segment of ParentName inside the parent.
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

// TestJavaHeritageReadsClauseNodes pins that Java parents come from the
// superclass, super_interfaces and extends_interfaces nodes (issue #2102).
func TestJavaHeritageReadsClauseNodes(t *testing.T) {
	java := func(nodeType, name string, start, end uint32, kind, parent string, parentStart uint32) gtsfacts.HeritageRef {
		return heritageRef("java", nodeType, name, start, end, kind, parent, "", parentStart)
	}
	class := "class_declaration"
	type R = []gtsfacts.HeritageRef
	checkHeritageCases(t, grammars.JavaLanguage(), []heritageCase{
		{src: "class BoundsOnly<T extends Bound> {}"},
		{src: "class Both<T extends Bound> extends Real<T> implements Pair<One, Two>, pkg.B {}", want: R{java(class, "Both", 0, 79, "extends", "Real<T>", 36), java(class, "Both", 0, 79, "implements", "Pair<One, Two>", 55), java(class, "Both", 0, 79, "implements", "pkg.B", 71)}},
		{src: "class Comments extends /* note */ pkg.Base {}", want: R{java(class, "Comments", 0, 45, "extends", "pkg.Base", 34)}},
		{src: `@A("extends Fake") class Annotation {}`},
		{src: "class C extends // line note\n    Base {}", want: R{java(class, "C", 0, 40, "extends", "Base", 33)}},
		{src: "class C implements A /* , B */, D {}", want: R{java(class, "C", 0, 36, "implements", "A", 19), java(class, "C", 0, 36, "implements", "D", 32)}},
		{src: "class C extends Base /* implements Fake */ {}", want: R{java(class, "C", 0, 45, "extends", "Base", 16)}},
		{src: "class C /* extends X */ extends Base {}", want: R{java(class, "C", 0, 39, "extends", "Base", 32)}},
		{src: "class C extends Base // don't\n    implements I {}", want: R{java(class, "C", 0, 49, "extends", "Base", 16), java(class, "C", 0, 49, "implements", "I", 45)}},
		{src: "class C extends /* a, b */ Base implements /* c */ I, J {}", want: R{java(class, "C", 0, 58, "extends", "Base", 27), java(class, "C", 0, 58, "implements", "I", 51), java(class, "C", 0, 58, "implements", "J", 54)}},
		{src: "sealed interface S<T> extends Comparable<S<T>>, /* c */ java.io.Serializable permits X {}", want: R{java("interface_declaration", "S", 0, 89, "extends", "Comparable<S<T>>", 30), java("interface_declaration", "S", 0, 89, "extends", "java.io.Serializable", 56)}},
		{src: `@SuppressWarnings({"unchecked", "rawtypes"}) class C extends Base implements I {}`, want: R{java(class, "C", 0, 81, "extends", "Base", 61), java(class, "C", 0, 81, "implements", "I", 77)}},
		{src: `@A("a:b") class C extends Base {}`, want: R{java(class, "C", 0, 33, "extends", "Base", 26)}},
		{src: `@A('{') class C extends Base {}`, want: R{java(class, "C", 0, 31, "extends", "Base", 24)}},
		{src: "class C<T extends Comparable<T>> extends Base<Map<K, V>> implements I<? super T>, J {}", want: R{java(class, "C", 0, 86, "extends", "Base<Map<K, V>>", 41), java(class, "C", 0, 86, "implements", "I<? super T>", 68), java(class, "C", 0, 86, "implements", "J", 82)}},
		{src: "class C extends pkg.Outer<A>.Inner<B> implements java.util.Map.Entry<K, V> {}", want: R{java(class, "C", 0, 77, "extends", "pkg.Outer<A>.Inner<B>", 16), java(class, "C", 0, 77, "implements", "java.util.Map.Entry<K, V>", 49)}},
		{src: "class C extends pkg . Base implements a . b . I {}", want: R{java(class, "C", 0, 50, "extends", "pkg . Base", 16), java(class, "C", 0, 50, "implements", "a . b . I", 38)}},
		{src: `class C extends @Ann("x") Base implements @B I {}`, want: R{java(class, "C", 0, 49, "extends", `@Ann("x") Base`, 16), java(class, "C", 0, 49, "implements", "@B I", 42)}},
		{src: `record R(String s, @A("implements Z") int x) implements Comparable<R>, I {}`, want: R{java("record_declaration", "R", 0, 75, "implements", "Comparable<R>", 56), java("record_declaration", "R", 0, 75, "implements", "I", 71)}},
		{src: "class Outer { class Inner extends Base {} interface J extends K {} }", want: R{java(class, "Inner", 14, 41, "extends", "Base", 34), java("interface_declaration", "J", 42, 66, "extends", "K", 62)}},
		// Empty input; syntax errors: ERROR nodes are skipped, other parents kept.
		{src: ""},
		{src: "class C extends Base implements , I {}", hasError: true, want: R{java(class, "C", 0, 38, "extends", "Base", 16), java(class, "C", 0, 38, "implements", "I", 34)}},
		{src: "class C extends Base<A, implements I {}", hasError: true},
		// A tree with a syntax error: the rows follow the recovered tree, where
		// the grammar reads the keyword as a type name.
		{src: "class C extends implements I {}", hasError: true, want: R{java(class, "C", 0, 31, "extends", "implements", 16)}},
	})
}

// TestJavaHeritagePartialSource pins that a tree wrapped with a shorter
// source neither panics nor reports a parent past the end of that source.
func TestJavaHeritagePartialSource(t *testing.T) {
	lang := grammars.JavaLanguage()
	full := "class Child extends Base implements I, J {}"
	tree, err := gotreesitter.NewParser(lang).Parse([]byte(full))
	if err != nil {
		t.Fatal(err)
	}
	defer tree.Release()
	program, err := gtsfacts.NewFactProgram(lang, gtsfacts.FactHeritage)
	if err != nil {
		t.Fatal(err)
	}
	cut := strings.Index(full, "implements") + len("implements I")
	want := []gtsfacts.HeritageRef{
		heritageRef("java", "class_declaration", "Child", 0, 43, "extends", "Base", "", 20),
		heritageRef("java", "class_declaration", "Child", 0, 43, "implements", "I", "", 36),
	}
	for _, partial := range [][]byte{[]byte(full)[:cut], []byte(full)[:cut:cut]} {
		//lint:ignore SA1019 the test needs the deprecated wrapper to give a tree a source shorter than its root
		wrapped := gotreesitter.NewTree(tree.RootNode(), partial, lang)
		if got := gtsfacts.ExtractHeritage(wrapped); !slices.Equal(got, want) {
			t.Errorf("ExtractHeritage = %+v, want %+v", got, want)
		}
		if got := program.Extract(wrapped).Heritage; !slices.Equal(got, want) {
			t.Errorf("FactProgram heritage = %+v, want %+v", got, want)
		}
		wrapped.Release()
	}
}

// TestJavaEnumHeritage pins that an enum's implements list is reported
// (issue #2103).
func TestJavaEnumHeritage(t *testing.T) {
	enum := func(name string, start, end uint32, parent string, at uint32) gtsfacts.HeritageRef {
		return heritageRef("java", "enum_declaration", name, start, end, "implements", parent, "", at)
	}
	checkHeritageCases(t, grammars.JavaLanguage(), []heritageCase{
		{src: "enum Mode implements I, api.Tag<String, Integer> { ON }", want: []gtsfacts.HeritageRef{enum("Mode", 0, 55, "I", 21), enum("Mode", 0, 55, "api.Tag<String, Integer>", 24)}},
		{src: "enum Plain { A }"},
		{src: "enum E implements /* c */ I { A; class Inner extends Base {} }", want: []gtsfacts.HeritageRef{enum("E", 0, 62, "I", 26), heritageRef("java", "class_declaration", "Inner", 33, 60, "extends", "Base", "", 53)}},
	})
}

// TestJavaHeritageParentNameExplicit pins clean ParentName values and final
// segment spans for generics, scoped types, annotations and spaced dots.
// Parent/ParentStartByte/ParentEndByte stay byte-exact as before.
func TestJavaHeritageParentNameExplicit(t *testing.T) {
	class := "class_declaration"
	named := func(nodeType, name string, start, end uint32, kind, parent string, parentStart uint32, parentName string, parentNameStart uint32) gtsfacts.HeritageRef {
		return heritageRefNamed("java", nodeType, name, start, end, kind, parent, "", parentStart, parentName, parentNameStart)
	}
	type R = []gtsfacts.HeritageRef
	checkHeritageCases(t, grammars.JavaLanguage(), []heritageCase{
		{src: "class C extends pkg.Outer<A>.Inner<B> implements java.util.List<String> {}", want: R{
			named(class, "C", 0, 74, "extends", "pkg.Outer<A>.Inner<B>", 16, "pkg.Outer.Inner", 29),
			named(class, "C", 0, 74, "implements", "java.util.List<String>", 49, "java.util.List", 59),
		}},
		{src: `class C extends @Ann("x") Base implements @B I {}`, want: R{
			named(class, "C", 0, 49, "extends", `@Ann("x") Base`, 16, "Base", 26),
			named(class, "C", 0, 49, "implements", "@B I", 42, "I", 45),
		}},
		{src: "class C extends @B pkg.Base<T> {}", want: R{
			named(class, "C", 0, 33, "extends", "@B pkg.Base<T>", 16, "pkg.Base", 23),
		}},
		{src: "class C extends pkg . Base implements a . b . I {}", want: R{
			named(class, "C", 0, 50, "extends", "pkg . Base", 16, "pkg.Base", 22),
			named(class, "C", 0, 50, "implements", "a . b . I", 38, "a.b.I", 46),
		}},
		{src: "enum Mode implements I, api.Tag<String, Integer> { ON }", want: R{
			named("enum_declaration", "Mode", 0, 55, "implements", "I", 21, "I", 21),
			named("enum_declaration", "Mode", 0, 55, "implements", "api.Tag<String, Integer>", 24, "api.Tag", 28),
		}},
		{src: "class C<T extends Comparable<T>> extends Base<Map<K, V>> implements I<? super T>, J {}", want: R{
			named(class, "C", 0, 86, "extends", "Base<Map<K, V>>", 41, "Base", 41),
			named(class, "C", 0, 86, "implements", "I<? super T>", 68, "I", 68),
			named(class, "C", 0, 86, "implements", "J", 82, "J", 82),
		}},
	})
}

// TestPythonHeritageParentName pins subscript stripping (Generic[T] and
// pkg.Generic[T]) versus non-name-chain bases (mixin calls and splats),
// which keep their Parent text but have empty ParentName and zero spans.
func TestPythonHeritageParentName(t *testing.T) {
	named := func(name string, start, end uint32, parent, parentNodeType string, parentStart uint32, parentName string, parentNameStart uint32) gtsfacts.HeritageRef {
		return heritageRefNamed("python", "class_definition", name, start, end, "base", parent, parentNodeType, parentStart, parentName, parentNameStart)
	}
	type R = []gtsfacts.HeritageRef
	checkHeritageCases(t, grammars.PythonLanguage(), []heritageCase{
		{src: "class C(Generic[T]): pass\n", want: R{
			named("C", 0, 25, "Generic[T]", "subscript", 8, "Generic", 8),
		}},
		{src: "class C(pkg.Generic[T]): pass\n", want: R{
			named("C", 0, 29, "pkg.Generic[T]", "subscript", 8, "pkg.Generic", 12),
		}},
		{src: "class C(Base, mixins.Helper): pass\n", want: R{
			named("C", 0, 34, "Base", "identifier", 8, "Base", 8),
			named("C", 0, 34, "mixins.Helper", "attribute", 14, "mixins.Helper", 21),
		}},
		{src: "class C(mixin(Base)): pass\n", want: R{
			named("C", 0, 26, "mixin(Base)", "call", 8, "", 0),
		}},
		{src: "class C(*bases): pass\n", want: R{
			named("C", 0, 21, "*bases", "list_splat", 8, "", 0),
		}},
		{src: "class C(A[X, Y]): pass\n", want: R{
			named("C", 0, 22, "A[X, Y]", "subscript", 8, "A", 8),
		}},
	})
}

// TestECMAHeritageParentName pins clean names for TS/TSX generic, nested and
// member parents, plain identifiers, and JS/TS mixin calls (empty name).
func TestECMAHeritageParentName(t *testing.T) {
	type R = []gtsfacts.HeritageRef
	tsNamed := func(nodeType, name string, start, end uint32, kind, parent, parentNodeType string, parentStart uint32, parentName string, parentNameStart uint32) gtsfacts.HeritageRef {
		return heritageRefNamed("typescript", nodeType, name, start, end, kind, parent, parentNodeType, parentStart, parentName, parentNameStart)
	}
	checkHeritageCases(t, grammars.TypescriptLanguage(), []heritageCase{
		{src: "class C extends pkg.Base<T> implements pkg.I<A>, J {}\n", want: R{
			tsNamed("class_declaration", "C", 0, 53, "extends", "pkg.Base<T>", "member_expression", 16, "pkg.Base", 20),
			tsNamed("class_declaration", "C", 0, 53, "implements", "pkg.I<A>", "generic_type", 39, "pkg.I", 43),
			tsNamed("class_declaration", "C", 0, 53, "implements", "J", "type_identifier", 49, "J", 49),
		}},
		{src: "interface K extends pkg.I<A>, J {}\n", want: R{
			tsNamed("interface_declaration", "K", 0, 34, "extends", "pkg.I<A>", "generic_type", 20, "pkg.I", 24),
			tsNamed("interface_declaration", "K", 0, 34, "extends", "J", "type_identifier", 30, "J", 30),
		}},
		{src: "class C extends ns.Outer.Inner {}\n", want: R{
			tsNamed("class_declaration", "C", 0, 33, "extends", "ns.Outer.Inner", "member_expression", 16, "ns.Outer.Inner", 25),
		}},
		{src: "interface K extends Foo.Bar.Baz {}\n", want: R{
			tsNamed("interface_declaration", "K", 0, 34, "extends", "Foo.Bar.Baz", "nested_type_identifier", 20, "Foo.Bar.Baz", 28),
		}},
		{src: "class C extends mixin(B) {}\n", want: R{
			tsNamed("class_declaration", "C", 0, 27, "extends", "mixin(B)", "call_expression", 16, "", 0),
		}},
		{src: "class C extends Base {}\n", want: R{
			tsNamed("class_declaration", "C", 0, 23, "extends", "Base", "identifier", 16, "Base", 16),
		}},
		{src: "class C extends Base<T> {}\n", want: R{
			tsNamed("class_declaration", "C", 0, 26, "extends", "Base<T>", "identifier", 16, "Base", 16),
		}},
	})
	checkHeritageCases(t, grammars.TsxLanguage(), []heritageCase{
		{src: "class C extends pkg.Base<T> implements I {}\n", want: R{
			heritageRefNamed("tsx", "class_declaration", "C", 0, 43, "extends", "pkg.Base<T>", "member_expression", 16, "pkg.Base", 20),
			heritageRefNamed("tsx", "class_declaration", "C", 0, 43, "implements", "I", "type_identifier", 39, "I", 39),
		}},
	})
	jsNamed := func(name string, start, end uint32, parent, parentNodeType string, parentStart uint32, parentName string, parentNameStart uint32) gtsfacts.HeritageRef {
		return heritageRefNamed("javascript", "class_declaration", name, start, end, "extends", parent, parentNodeType, parentStart, parentName, parentNameStart)
	}
	checkHeritageCases(t, grammars.JavascriptLanguage(), []heritageCase{
		{src: "class C extends ns.Base {}\nclass D extends mixin(B) {}\n", want: R{
			jsNamed("C", 0, 26, "ns.Base", "member_expression", 16, "ns.Base", 19),
			jsNamed("D", 27, 54, "mixin(B)", "call_expression", 43, "", 0),
		}},
		{src: "class E extends Base {}\n", want: R{
			jsNamed("E", 0, 23, "Base", "identifier", 16, "Base", 16),
		}},
	})
}

// TestJavaHeritageManyInterfaces pins a list longer than the 16-node child
// buffers of the direct-core route.
func TestJavaHeritageManyInterfaces(t *testing.T) {
	var names []string
	for i := 1; i <= 17; i++ {
		names = append(names, fmt.Sprintf("I%d", i))
	}
	src := "class C implements " + strings.Join(names, ", ") + " {}"
	var want []gtsfacts.HeritageRef
	at := uint32(len("class C implements "))
	for _, n := range names {
		want = append(want, heritageRef("java", "class_declaration", "C", 0, uint32(len(src)), "implements", n, "", at))
		at += uint32(len(n) + len(", "))
	}
	checkHeritageCases(t, grammars.JavaLanguage(), []heritageCase{{src: src, want: want}})
}
