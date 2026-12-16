package scope

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/odvcencio/gotreesitter/grammars"
	"m31labs.dev/canopy/pkg/index"
)

// buildScopeFor parses src as filename and builds its scope through the
// cached LoadRules + BuildFileScope path used in production.
func buildScopeFor(t *testing.T, filename, src string) *Scope {
	t.Helper()
	tree, lang, langName := mustParseLang(t, filename, src)
	defer tree.Release()
	rules, err := LoadRules(langName, lang)
	if err != nil {
		t.Fatalf("load rules for %s: %v", langName, err)
	}
	return BuildFileScope(tree, lang, []byte(src), rules, filename)
}

func findDef(t *testing.T, s *Scope, name string) *Definition {
	t.Helper()
	for i := range s.Defs {
		if s.Defs[i].Name == name {
			return &s.Defs[i]
		}
	}
	t.Fatalf("definition %q not found in %+v", name, s.Defs)
	return nil
}

func countDefs(s *Scope, name string) int {
	n := 0
	for _, d := range s.Defs {
		if d.Name == name {
			n++
		}
	}
	return n
}

func assertBaseClasses(t *testing.T, s *Scope, name string, want []string) {
	t.Helper()
	def := findDef(t, s, name)
	if !reflect.DeepEqual(def.BaseClasses, want) {
		t.Errorf("%s.BaseClasses = %v, want %v (def kind %q)", name, def.BaseClasses, want, def.Kind)
	}
}

func TestKotlinHeritageBaseClasses(t *testing.T) {
	cases := []struct {
		src  string
		name string
		want []string
	}{
		{"class C(x: Int) : Base(x)\n", "C", []string{"Base"}},
		{"class C(x: Int) : Base(x), I, J\n", "C", []string{"Base", "I", "J"}},
		{"class C : I, J\n", "C", []string{"I", "J"}},
		{"class C : I by impl\n", "C", []string{"I"}},
		{"class C : Base<String>(x as Any)\n", "C", []string{"Base"}},
		{"class C : pkg.Marker\n", "C", []string{"pkg.Marker"}},
		{"class C : pkg.Outer<A>.Inner<B>()\n", "C", []string{"pkg.Outer.Inner"}},
		{"interface I : J\n", "I", []string{"J"}},
		{"interface I : J, K\n", "I", []string{"J", "K"}},
		{"object O : I, J by impl { }\n", "O", []string{"I", "J"}},
		{"enum class E : I { A, B }\n", "E", []string{"I"}},
		{"data class D(val x: Int) : Base()\n", "D", []string{"Base"}},
		{"class C : Base(x) {\n class Inner : Nested() {}\n}\n", "C", []string{"Base"}},
		{"class C : Base(x) {\n class Inner : Nested() {}\n}\n", "Inner", []string{"Nested"}},
		{"class Plain\n", "Plain", nil},
	}
	for _, tc := range cases {
		t.Run(tc.src, func(t *testing.T) {
			s := buildScopeFor(t, "a.kt", tc.src)
			assertBaseClasses(t, s, tc.name, tc.want)
		})
	}
}

func TestKotlinDefinitionKindsAndBases(t *testing.T) {
	s := buildScopeFor(t, "a.kt", "interface I : J\nobject O : I { }\nenum class E : I { A }\nclass C : I\n")
	if def := findDef(t, s, "I"); def.Kind != DefInterface {
		t.Errorf("interface I kind = %q, want %q", def.Kind, DefInterface)
	}
	if def := findDef(t, s, "O"); def.Kind != DefClass {
		t.Errorf("object O kind = %q, want %q", def.Kind, DefClass)
	}
	if def := findDef(t, s, "E"); def.Kind != DefType && def.Kind != DefClass {
		t.Errorf("enum E kind = %q, want type or class", def.Kind)
	}
	assertBaseClasses(t, s, "C", []string{"I"})
}

func TestKotlinScopeDefs(t *testing.T) {
	src := "package demo\n\nimport kotlin.collections.List\n\nclass Greeter {\n val name: String = \"x\"\n fun greet(who: String): String { return who }\n}\n\nfun top(a: Int): Int { val local = a; return local }\n\nval topProp: Int = 3\n"
	s := buildScopeFor(t, "a.kt", src)

	for _, name := range []string{"Greeter", "name", "greet", "top", "local", "topProp"} {
		findDef(t, s, name)
	}

	greet := findDef(t, s, "greet")
	if greet.ReturnType != "String" {
		t.Errorf("greet.ReturnType = %q, want String", greet.ReturnType)
	}
	who := findDef(t, s, "who")
	if who.TypeAnnot != "String" {
		t.Errorf("who.TypeAnnot = %q, want String", who.TypeAnnot)
	}
	name := findDef(t, s, "name")
	if name.TypeAnnot != "String" {
		t.Errorf("name.TypeAnnot = %q, want String", name.TypeAnnot)
	}

	imp := findDef(t, s, "List")
	if imp.Kind != DefImport {
		t.Errorf("List kind = %q, want %q", imp.Kind, DefImport)
	}
	if imp.ImportPath != "kotlin.collections.List" {
		t.Errorf("List.ImportPath = %q, want kotlin.collections.List", imp.ImportPath)
	}
}

func TestJavaHeritageBaseClasses(t *testing.T) {
	cases := []struct {
		src  string
		name string
		want []string
	}{
		{"class C extends Base {}\n", "C", []string{"Base"}},
		{"class C extends Base<String> implements I, J {}\n", "C", []string{"Base", "I", "J"}},
		{"class C implements I, J {}\n", "C", []string{"I", "J"}},
		{"interface I extends J, K {}\n", "I", []string{"J", "K"}},
		{"interface I extends Base<String> {}\n", "I", []string{"Base"}},
		{"enum E implements I, J { A, B }\n", "E", []string{"I", "J"}},
		{"record R(String x) implements I {}\n", "R", []string{"I"}},
		{"class D extends pkg.Base {}\n", "D", []string{"pkg.Base"}},
		{"class D extends pkg.Outer<String>.Inner {}\n", "D", []string{"pkg.Outer.Inner"}},
		{"class Outer { class Inner extends Base {} }\n", "Inner", []string{"Base"}},
		{"class Plain {}\n", "Plain", nil},
	}
	for _, tc := range cases {
		t.Run(tc.src, func(t *testing.T) {
			s := buildScopeFor(t, "A.java", tc.src)
			assertBaseClasses(t, s, tc.name, tc.want)
		})
	}
}

func TestJavaEnumAndInterfaceKinds(t *testing.T) {
	s := buildScopeFor(t, "A.java", "interface I extends J {}\nenum E implements I { A }\nclass C extends Base implements I {}\n")
	if def := findDef(t, s, "I"); def.Kind != DefInterface {
		t.Errorf("interface I kind = %q, want %q", def.Kind, DefInterface)
	}
	if def := findDef(t, s, "E"); def.Kind != DefType {
		t.Errorf("enum E kind = %q, want %q", def.Kind, DefType)
	}
	assertBaseClasses(t, s, "E", []string{"I"})
	assertBaseClasses(t, s, "C", []string{"Base", "I"})
}

func TestJavaImportEnrichment(t *testing.T) {
	src := "package p;\nimport java.util.List;\nimport static java.lang.Math.max;\nimport java.util.*;\nclass C {}\n"
	s := buildScopeFor(t, "A.java", src)

	list := findDef(t, s, "List")
	if list.Kind != DefImport {
		t.Fatalf("List kind = %q, want import", list.Kind)
	}
	if list.ImportPath != "java.util.List" {
		t.Errorf("List.ImportPath = %q, want java.util.List", list.ImportPath)
	}
	if p, ok := GetMeta[string](list, "import.path"); !ok || p != "java.util.List" {
		t.Errorf("List import.path meta = %q, %v; want java.util.List", p, ok)
	}

	maxDef := findDef(t, s, "max")
	if maxDef.ImportPath != "java.lang.Math.max" {
		t.Errorf("max.ImportPath = %q, want java.lang.Math.max", maxDef.ImportPath)
	}
	if st, ok := GetMeta[bool](maxDef, "import.static"); !ok || !st {
		t.Errorf("max import.static meta = %v, %v; want true", st, ok)
	}
}

func TestGoImportEnrichmentPreservesQuotedPath(t *testing.T) {
	// Existing .scm behaviour stores the quoted literal; facts
	// enrichment must not rewrite it to the clean path.
	s := buildScopeFor(t, "main.go", "package main\n\nimport \"fmt\"\n\nfunc main() { fmt.Println(\"hi\") }\n")
	found := false
	for _, d := range s.Defs {
		if d.Kind == DefImport && d.ImportPath == `"fmt"` {
			found = true
		}
	}
	if !found {
		t.Errorf("expected quoted fmt import preserved, got %+v", s.Defs)
	}
}

func TestGoAliasedImportSingleDef(t *testing.T) {
	s := buildScopeFor(t, "main.go", "package main\n\nimport f \"fmt\"\n\nfunc main() { f.Println(\"hi\") }\n")
	if n := countDefs(s, "f"); n != 1 {
		t.Fatalf("aliased import f count = %d, want 1; defs=%+v", n, s.Defs)
	}
	def := findDef(t, s, "f")
	if def.Kind != DefImport || def.ImportPath != `"fmt"` {
		t.Errorf("aliased import = kind %q path %q; want import with quoted fmt path", def.Kind, def.ImportPath)
	}
}

func TestPythonFromImportEnrichment(t *testing.T) {
	s := buildScopeFor(t, "a.py", "from pathlib import Path\n")
	def := findDef(t, s, "Path")
	if def.Kind != DefImport {
		t.Fatalf("Path kind = %q, want import", def.Kind)
	}
	if def.ImportPath != "pathlib.Path" {
		t.Errorf("Path.ImportPath = %q, want pathlib.Path", def.ImportPath)
	}
}

func TestBuildFromIndexKotlinAndJavaHeritage(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "C.kt"), []byte("class C(x: Int) : Base(x), I by impl\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "E.java"), []byte("class E extends Base<String> implements I {}\n"), 0644); err != nil {
		t.Fatal(err)
	}

	idx, err := index.NewBuilder().BuildPath(dir)
	if err != nil {
		t.Fatalf("build index: %v", err)
	}
	graph, err := BuildFromIndex(idx, dir)
	if err != nil {
		t.Fatalf("BuildFromIndex: %v", err)
	}

	kt := graph.FileScope("C.kt")
	if kt == nil {
		t.Fatal("no file scope for C.kt")
	}
	assertBaseClasses(t, kt, "C", []string{"Base", "I"})

	jv := graph.FileScope("E.java")
	if jv == nil {
		t.Fatal("no file scope for E.java")
	}
	assertBaseClasses(t, jv, "E", []string{"Base", "I"})
}

func TestLoadRulesAndFactProgramCached(t *testing.T) {
	entry := grammars.DetectLanguage("a.kt")
	if entry == nil {
		t.Fatal("kotlin grammar not found")
	}
	lang := entry.Language()
	r1, err := LoadRules("kotlin", lang)
	if err != nil {
		t.Fatalf("LoadRules: %v", err)
	}
	r2, err := LoadRules("kotlin", lang)
	if err != nil {
		t.Fatalf("LoadRules second call: %v", err)
	}
	if r1 != r2 {
		t.Error("LoadRules did not return the cached *Rules for the same language")
	}
	p1 := cachedFactProgram(lang)
	p2 := cachedFactProgram(lang)
	if p1 == nil || p1 != p2 {
		t.Error("cachedFactProgram did not return the same *FactProgram")
	}
}

func TestCleanBaseName(t *testing.T) {
	cases := map[string]string{
		"Base":              "Base",
		"Base<String>":      "Base",
		"pkg.Base<String>":  "pkg.Base",
		"@NonNull pkg.Base": "pkg.Base",
		"@Ann(value = \"x\") pkg.Outer<A>.Inner<B>": "pkg.Outer.Inner",
		"Base(x)":                              "Base",
		"pkg.Outer<A>.Inner<B>(x)":             "pkg.Outer.Inner",
		"I by impl":                            "I",
		"pkg . Base < String >":                "pkg.Base",
		"*Base[]":                              "Base",
		"List<List<String>>":                   "List",
		"java.util.Map.Entry<String, Integer>": "java.util.Map.Entry",
		"":                                     "",
	}
	for in, want := range cases {
		if got := cleanBaseName(in); got != want {
			t.Errorf("cleanBaseName(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestLookupTypeCandidates(t *testing.T) {
	graph := NewGraph()
	file := NewScope(ScopeFile, nil)
	file.AddDef(Definition{Name: "Base", Kind: DefClass})
	file.AddDef(Definition{Name: "Inner", Kind: DefClass})

	pkgScope := NewScope(ScopePackage, nil)
	pkgScope.AddDef(Definition{Name: "Qualified", Kind: DefClass})
	graph.AddPackageScope("pkg", pkgScope)

	for _, tc := range []struct {
		in   string
		want string
	}{
		{"Base", "Base"},
		{"Base<String>", "Base"},
		{"*Base[]", "Base"},
		{"pkg.Base", "Base"},
		{"pkg.Qualified", "Qualified"},
		{"@NonNull pkg.Qualified", "Qualified"},
		{"pkg.Outer<A>.Inner<B>", "Inner"},
		{"Missing<T>", ""},
	} {
		def := lookupType(tc.in, file, graph)
		got := ""
		if def != nil {
			got = def.Name
		}
		if got != tc.want {
			t.Errorf("lookupType(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func heritageResolveFixture(bases []string) (*Graph, *Scope, *Ref) {
	graph := NewGraph()
	file := NewScope(ScopeFile, nil)

	baseScope := NewScope(ScopeClass, file)
	baseScope.AddDef(Definition{Name: "baseMethod", Kind: DefMethod})
	file.AddDef(Definition{Name: "Base", Kind: DefClass, Scope: baseScope})

	childScope := NewScope(ScopeClass, file)
	childScope.AddDef(Definition{Name: "ownMethod", Kind: DefMethod})
	file.AddDef(Definition{Name: "Child", Kind: DefClass, Scope: childScope, BaseClasses: bases})

	file.AddDef(Definition{Name: "obj", Kind: DefVariable, TypeAnnot: "Child"})
	ref := Ref{Name: "obj", Member: "baseMethod"}
	file.AddRef(ref)
	graph.AddFileScope("A.java", file)
	return graph, file, &file.Refs[len(file.Refs)-1]
}

func TestResolveInheritedMemberThroughGenericBase(t *testing.T) {
	graph, file, ref := heritageResolveFixture([]string{"Base<String>"})
	ResolveAllGraph(file, graph)
	if ref.Resolved == nil {
		t.Fatal("obj.baseMethod did not resolve through generic base Base<String>")
	}
	if ref.Resolved.Name != "baseMethod" {
		t.Errorf("resolved = %q, want baseMethod", ref.Resolved.Name)
	}
}

func TestResolveInheritedMemberThroughQualifiedAnnotatedBase(t *testing.T) {
	for _, base := range []string{"pkg.Base", "@NonNull Base<T>"} {
		graph, file, ref := heritageResolveFixture([]string{base})
		if base == "pkg.Base" {
			pkgScope := NewScope(ScopePackage, nil)
			pkgScope.AddDef(*lookupName("Base", file))
			graph.AddPackageScope("pkg", pkgScope)
		}
		ResolveAllGraph(file, graph)
		if ref.Resolved == nil || ref.Resolved.Name != "baseMethod" {
			t.Errorf("base %q: resolved = %+v, want baseMethod", base, ref.Resolved)
		}
	}
}

func TestResolveInheritedMemberDirectClassRef(t *testing.T) {
	graph, file, _ := heritageResolveFixture([]string{"Base<T>"})
	file.AddRef(Ref{Name: "Child", Member: "baseMethod"})
	ResolveAllGraph(file, graph)
	var found *Ref
	for i := range file.Refs {
		if file.Refs[i].Name == "Child" {
			found = &file.Refs[i]
		}
	}
	if found == nil || found.Resolved == nil || found.Resolved.Name != "baseMethod" {
		t.Errorf("Child.baseMethod resolved = %+v, want baseMethod", found)
	}
}

func TestRustHeritageInScope(t *testing.T) {
	src := `trait Base {}
trait Child : Base + Send {}
struct Widget;
impl Child for Widget {}
impl Clone for ExternalType {}
`
	s := buildScopeFor(t, "lib.rs", src)
	if child := findDef(t, s, "Child"); child.Kind != DefInterface {
		t.Errorf("Child kind = %q, want %q", child.Kind, DefInterface)
	}
	assertBaseClasses(t, s, "Child", []string{"Base", "Send"})
	assertBaseClasses(t, s, "Widget", []string{"Child"})
	if countDefs(s, "ExternalType") != 0 {
		t.Errorf("unexpected synthesized def for impl on ExternalType: %+v", s.Defs)
	}
}

func TestTypeScriptAndRustImportEnrichment(t *testing.T) {
	tsScope := buildScopeFor(t, "a.ts", "import { useState } from 'react';\n")
	if def := findDef(t, tsScope, "useState"); def.Kind != DefImport || def.ImportPath != "react" {
		t.Errorf("ts useState import = %+v, want ImportPath react", def)
	}

	rsScope := buildScopeFor(t, "lib.rs", "use std::io::Read;\n")
	if def := findDef(t, rsScope, "Read"); def.Kind != DefImport || def.ImportPath != "std::io::Read" {
		t.Errorf("rust Read import = %+v, want ImportPath std::io::Read", def)
	}
}

func TestResolveSelfCycleBaseDoesNotHang(t *testing.T) {
	graph, file, ref := heritageResolveFixture([]string{"Child"})
	ResolveAllGraph(file, graph)
	if ref.Resolved != nil {
		t.Errorf("self-cycle base resolved to %+v, want nil", ref.Resolved)
	}
}
