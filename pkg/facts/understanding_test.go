package facts_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/odvcencio/gotreesitter"
	"github.com/odvcencio/gotreesitter/grammars"
	gtsfacts "m31labs.dev/canopy/pkg/facts"
)

func TestExtractDefinitionSpansAndCallsGo(t *testing.T) {
	source := []byte(`package main

type Service struct{}

func (s Service) Run() {
	helper()
}

func helper() {}
`)
	tree := parseUnderstandingTree(t, "main.go", source)
	defer tree.Release()

	defs := gtsfacts.ExtractDefinitionSpans(tree)
	assertDefinitionNames(t, defs, "Service", "Run", "helper")

	calls := gtsfacts.ExtractCalls(tree)
	assertCallNames(t, calls, "helper")

	offset := uint32(strings.Index(string(source), "helper()"))
	enclosing, ok := gtsfacts.EnclosingDefinition(tree, offset)
	if !ok || enclosing.Name != "Run" || enclosing.Kind != "method" {
		t.Fatalf("EnclosingDefinition = %#v, %v; want method Run", enclosing, ok)
	}
}

func TestGoGenericCallRefs(t *testing.T) {
	for _, tc := range []struct {
		stmt, site, receiver, name string
	}{
		{"pkg.M[int](1)", "pkg.M[int](1)", "pkg", "M"},
		{"defer /* comment */ F[T](x)", "F[T](x)", "", "F"},
		{"go pkg.M[T](x)", "pkg.M[T](x)", "pkg", "M"},
		{"_ = pkg.M[string](x, y)", "pkg.M[string](x, y)", "pkg", "M"},
		{"F[T]()", "F[T]()", "", "F"},
		{"F[T, U](x)", "F[T, U](x)", "", "F"},
		{"pkg.M(x)", "pkg.M(x)", "pkg", "M"},
		{"_ = pkg.Box[T](x)", "", "", ""},
		{"_ = Box[T](x)", "", "", ""},
		{"_ = pkg.Box[T](helper())", "helper()", "", "helper"},
	} {
		t.Run(tc.stmt, func(t *testing.T) {
			src := []byte("package p\nfunc use() { " + tc.stmt + " }")
			tree := parseUnderstandingTree(t, "main.go", src)
			defer tree.Release()
			program, err := gtsfacts.NewFactProgram(tree.Language(), gtsfacts.FactCalls)
			if err != nil {
				t.Fatal(err)
			}
			for _, calls := range [][]gtsfacts.CallRef{gtsfacts.ExtractCalls(tree), program.Extract(tree).Calls} {
				if tc.site == "" {
					if len(calls) != 0 {
						t.Errorf("unexpected calls: %+v", calls)
					}
					continue
				}
				if len(calls) != 1 {
					t.Errorf("calls = %+v, want one call to %s", calls, tc.name)
					continue
				}
				c := calls[0]
				if c.Name != tc.name || c.Receiver != tc.receiver || string(src[c.NameStartByte:c.NameEndByte]) != tc.name || string(src[c.StartByte:c.EndByte]) != tc.site {
					t.Errorf("call = %+v, want %q in %q with receiver %q", c, tc.name, tc.site, tc.receiver)
				}
			}
		})
	}
}

func TestExtractDefinitionSpansCallsAndHeritageJavaScript(t *testing.T) {
	source := []byte(`class Child extends Base {
  method() {
    this.work();
    helper();
  }
}

function helper() {}
`)
	tree := parseUnderstandingTree(t, "main.js", source)
	defer tree.Release()

	defs := gtsfacts.ExtractDefinitionSpans(tree)
	assertDefinitionNames(t, defs, "Child", "method", "helper")

	calls := gtsfacts.ExtractCalls(tree)
	assertCallNames(t, calls, "work", "helper")

	heritage := gtsfacts.ExtractHeritage(tree)
	if !hasHeritage(heritage, "Child", "Base") {
		t.Fatalf("ExtractHeritage = %#v, want Child extends Base", heritage)
	}
}

func TestExtractDefinitionSpansCallsAndHeritagePython(t *testing.T) {
	source := []byte(`class Child(Base, mixins.Helper):
    def method(self):
        self.work()
        helper()

def helper():
    pass
`)
	tree := parseUnderstandingTree(t, "script.py", source)
	defer tree.Release()

	defs := gtsfacts.ExtractDefinitionSpans(tree)
	assertDefinitionNames(t, defs, "Child", "method", "helper")

	calls := gtsfacts.ExtractCalls(tree)
	assertCallNames(t, calls, "work", "helper")

	heritage := gtsfacts.ExtractHeritage(tree)
	if !hasHeritage(heritage, "Child", "Base") || !hasHeritage(heritage, "Child", "mixins.Helper") {
		t.Fatalf("ExtractHeritage = %#v, want Child bases", heritage)
	}
}

func TestExtractDefinitionSpansCallsAndHeritageJava(t *testing.T) {
	source := []byte(`package example;

class Child extends Base implements Runnable {
  void method() {
    helper();
  }
  void helper() {}
}
`)
	tree := parseUnderstandingTree(t, "Child.java", source)
	defer tree.Release()

	defs := gtsfacts.ExtractDefinitionSpans(tree)
	assertDefinitionNames(t, defs, "Child", "method", "helper")

	calls := gtsfacts.ExtractCalls(tree)
	assertCallNames(t, calls, "helper")

	heritage := gtsfacts.ExtractHeritage(tree)
	if !hasHeritage(heritage, "Child", "Base") || !hasHeritage(heritage, "Child", "Runnable") {
		t.Fatalf("ExtractHeritage = %#v, want Child extends Base implements Runnable", heritage)
	}
}

func TestExtractDefinitionSpansTypeScript(t *testing.T) {
	source := []byte(`class Child extends Base {
  method(): void {
    helper();
  }
}

function helper(): void {}
`)
	tree := parseUnderstandingTree(t, "main.ts", source)
	defer tree.Release()

	defs := gtsfacts.ExtractDefinitionSpans(tree)
	assertDefinitionNames(t, defs, "Child", "method", "helper")

	calls := gtsfacts.ExtractCalls(tree)
	assertCallNames(t, calls, "helper")
}

func TestExtractRustDefinitionsCallsAndHeritage(t *testing.T) {
	source := []byte(`pub struct Client;
pub enum Kind { A, B }
pub type Alias = Client;
pub union Data { i: i32 }

pub trait ChildTrait: pkg::Base + Sync + 'static + ?Sized + for<'a> Fn(&'a i32) {
    fn sig(&self);
}

impl<T> ChildTrait for mod_a::Client<T> {
    fn sig(&self) {
        self.work();
        Foo::build::<T>(1);
        helper();
    }
}

impl Client {
    fn inherent(&self) {}
}

pub fn free_fn() {}
`)
	tree := parseUnderstandingTree(t, "lib.rs", source)
	defer tree.Release()

	defs := gtsfacts.ExtractDefinitionSpans(tree)
	assertDefinitionNames(t, defs, "Client", "Kind", "Alias", "Data", "ChildTrait", "sig", "inherent", "free_fn")

	calls := gtsfacts.ExtractCalls(tree)
	assertCallNames(t, calls, "work", "build", "helper")
	for _, c := range calls {
		if c.Name == "build" && c.Receiver != "Foo" {
			t.Fatalf("scoped turbofish receiver = %q, want Foo (%+v)", c.Receiver, c)
		}
		if strings.HasSuffix(c.Receiver, "::") {
			t.Fatalf("trailing :: in receiver: %+v", c)
		}
	}

	heritage := gtsfacts.ExtractHeritage(tree)
	want := []struct{ name, kind, parent, parentName string }{
		{"ChildTrait", "extends", "pkg::Base", "pkg::Base"},
		{"ChildTrait", "extends", "Sync", "Sync"},
		{"ChildTrait", "extends", "for<'a> Fn(&'a i32)", "Fn"},
		{"Client", "implements", "ChildTrait", "ChildTrait"},
	}
	if len(heritage) != len(want) {
		t.Fatalf("rust heritage = %+v, want %+v", heritage, want)
	}
	for i, w := range want {
		if heritage[i].Name != w.name || heritage[i].Kind != w.kind || heritage[i].Parent != w.parent || heritage[i].ParentName != w.parentName {
			t.Fatalf("heritage[%d] = %+v, want %+v", i, heritage[i], w)
		}
	}
}

func TestExtractKotlinDefinitionsAndCalls(t *testing.T) {
	source := []byte(`typealias Handler<T> = (T) -> Unit

class Box<T> {
    @JvmStatic
    fun <U> String.greet(who: U): String {
        obj?.save(who)
        helper(1)
        return who.toString()
    }
}
`)
	tree := parseUnderstandingTree(t, "Test.kt", source)
	defer tree.Release()

	defs := gtsfacts.ExtractDefinitionSpans(tree)
	assertDefinitionNames(t, defs, "Handler", "Box", "greet")
	for _, d := range defs {
		if d.Kind == "function" && d.Name != "greet" {
			t.Fatalf("unexpected function span name %q (should not pick receiver or annotation): %+v", d.Name, d)
		}
	}

	calls := gtsfacts.ExtractCalls(tree)
	assertCallNames(t, calls, "save", "helper", "toString")
	for _, c := range calls {
		if c.Name == "save" && c.Receiver != "obj" {
			t.Fatalf("safe-call receiver = %q, want obj (%+v)", c.Receiver, c)
		}
	}
}

func parseUnderstandingTree(t *testing.T, filename string, source []byte) *gotreesitter.Tree {
	t.Helper()
	entry := grammars.DetectLanguage(filename)
	if entry == nil {
		t.Fatalf("DetectLanguage(%q) returned nil", filename)
	}
	lang := entry.Language()
	parser := gotreesitter.NewParser(lang)
	var (
		tree *gotreesitter.Tree
		err  error
	)
	if entry.TokenSourceFactory != nil {
		tree, err = parser.ParseWithTokenSource(source, entry.TokenSourceFactory(source, lang))
	} else {
		tree, err = parser.Parse(source)
	}
	if err != nil {
		t.Fatalf("parse %s failed: %v", filename, err)
	}
	if tree == nil || tree.RootNode() == nil {
		t.Fatalf("parse %s returned nil tree/root", filename)
	}
	if tree.RootNode().HasError() {
		t.Fatalf("parse %s has errors: %s", filename, tree.RootNode().SExpr(lang))
	}
	return tree
}

func assertDefinitionNames(t *testing.T, defs []gtsfacts.DefinitionSpan, names ...string) {
	t.Helper()
	var got []string
	for _, def := range defs {
		got = append(got, def.Name)
	}
	for _, name := range names {
		if !slices.Contains(got, name) {
			t.Fatalf("definition names = %v, want %q in %#v", got, name, defs)
		}
	}
}

func assertCallNames(t *testing.T, calls []gtsfacts.CallRef, names ...string) {
	t.Helper()
	var got []string
	for _, call := range calls {
		got = append(got, call.Name)
	}
	for _, name := range names {
		if !slices.Contains(got, name) {
			t.Fatalf("call names = %v, want %q in %#v", got, name, calls)
		}
	}
}

func hasHeritage(refs []gtsfacts.HeritageRef, name, parent string) bool {
	for _, ref := range refs {
		if ref.Name == name && ref.Parent == parent {
			return true
		}
	}
	return false
}

func TestHeritageExpressionRanges(t *testing.T) {
	type base struct{ kind, text, nodeType string }
	typed := "abstract class Base<T> extends /* before */ Base<T> implements pkg.I<A, B>, /* between */ J {}\ninterface K extends pkg.I<A, B>, J {}"
	typedWant := []base{{"extends", "Base<T>", "identifier"}, {"implements", "pkg.I<A, B>", "generic_type"}, {"implements", "J", "type_identifier"}, {"extends", "pkg.I<A, B>", "generic_type"}, {"extends", "J", "type_identifier"}}
	for _, tc := range []struct {
		file, src string
		want      []base
	}{
		{"a.js", "class Box extends factory(Box, {x: 1}) {}", []base{{"extends", "factory(Box, {x: 1})", "call_expression"}}},
		{"a.ts", typed, typedWant}, {"a.tsx", typed, typedWant},
		{"a.ts", "class C extends mixin(B) implements I {}", []base{{"extends", "mixin(B)", "call_expression"}, {"implements", "I", "type_identifier"}}},
		{"a.py", "class C(C,\r\n  A[X, Y], # note\r\n  make(B), *bases, metaclass=M, **options): pass\n", []base{{"base", "C", "identifier"}, {"base", "A[X, Y]", "subscript"}, {"base", "make(B)", "call"}, {"base", "*bases", "list_splat"}}},
	} {
		t.Run(tc.file, func(t *testing.T) {
			tree := parseUnderstandingTree(t, tc.file, []byte(tc.src))
			defer tree.Release()
			got := gtsfacts.ExtractHeritage(tree)
			p, err := gtsfacts.NewFactProgram(tree.Language(), gtsfacts.FactHeritage)
			if err != nil {
				t.Fatal(err)
			}
			if facts := p.Extract(tree).Heritage; !slices.Equal(facts, got) {
				t.Fatalf("compiled = %+v, direct = %+v", facts, got)
			}
			if len(got) != len(tc.want) {
				t.Fatalf("heritage = %+v", got)
			}
			// Match the actual expression, even when the declaration has the same spelling.
			offset := strings.IndexAny(tc.src, "(")
			if i := strings.Index(tc.src, "extends"); i >= 0 {
				offset = i
			}
			for i, w := range tc.want {
				r := got[i]
				at := strings.Index(tc.src[offset:], w.text) + offset
				if r.Kind != w.kind || r.Parent != w.text || r.ParentNodeType != w.nodeType || int(r.ParentStartByte) != at || int(r.ParentEndByte) != at+len(w.text) || r.Name == "" || r.ParentStartByte < r.StartByte || r.ParentEndByte > r.EndByte {
					t.Fatalf("heritage[%d] = %+v, want %+v at %d", i, r, w, at)
				}
				offset = int(r.ParentEndByte)
			}
		})
	}
}
