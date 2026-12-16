package facts

import (
	"reflect"
	"testing"

	gts "github.com/odvcencio/gotreesitter"
	"github.com/odvcencio/gotreesitter/grammars"
)

func TestRustRulesGateZeroDropsAndForeignEmpty(t *testing.T) {
	entry := grammars.LangEntry{Name: "rust", Language: grammars.RustLanguage}
	if got := DeclarationRules(entry); len(got) != len(declarationRuleTable["rust"]) {
		t.Fatalf("DeclarationRules(rust) = %d, want all %d rules", len(got), len(declarationRuleTable["rust"]))
	}
	if got := SignatureRules(entry); len(got) != len(signatureRuleTable["rust"]) {
		t.Fatalf("SignatureRules(rust) = %d, want all %d rules", len(got), len(signatureRuleTable["rust"]))
	}
	if got := CallArgumentRules(entry); len(got) != len(callArgumentRuleTable["rust"]) {
		t.Fatalf("CallArgumentRules(rust) = %d, want all %d rules", len(got), len(callArgumentRuleTable["rust"]))
	}

	foreign := grammars.LangEntry{Name: "rust", Language: grammars.GoLanguage}
	if got := DeclarationRules(foreign); len(got) != 0 {
		t.Fatalf("foreign DeclarationRules = %#v", got)
	}
	if got := SignatureRules(foreign); len(got) != 0 {
		t.Fatalf("foreign SignatureRules = %#v", got)
	}
	if got := CallArgumentRules(foreign); len(got) != 0 {
		t.Fatalf("foreign CallArgumentRules = %#v", got)
	}
}

func TestFactProgramRustDeclarationsSignaturesAndCallArgs(t *testing.T) {
	src := []byte(`pub const LIMIT: usize = 8;
static COUNTER: i32 = 0;
pub type Alias<T> = Vec<T>;

pub mod nested {
    pub struct Inner { pub val: i32 }
    pub fn helper(v: i32) -> i32 { v }
}

pub struct Boxed<T> {
    pub inner: T,
    count: usize,
}

pub enum Color { Red, Green }

pub union Raw { i: i32, f: f32 }

pub trait Service {
    const VERSION: u32 = 1;
    fn run(&self, x: i32) -> i32;
}

impl Service for Color {
    const VERSION: u32 = 2;
    pub unsafe fn run(&self, x: i32, (a, b): (i32, i32)) -> i32 {
        let local = 1;
        helper(x, self.count, &x, -1, x + 1, arr[0], x as usize, || 1);
        local + a + b
    }
}

impl<T> Boxed<T> {
    fn generic_method(&mut self) {}
}

pub fn top<'a, T: Send + Sync, const N: usize>(x: i32) -> i32 { x }
`)
	entry := grammars.LangEntry{Name: "rust", Language: grammars.RustLanguage}
	lang := entry.Language()
	tree, err := gts.NewParser(lang).Parse(src)
	if err != nil {
		t.Fatal(err)
	}
	defer tree.Release()
	if tree.RootNode().HasError() {
		t.Fatalf("parse error: %s", tree.RootNode().SExpr(lang))
	}

	program, err := NewFactProgramWithOptions(
		lang,
		FactAll|FactDeclarations|FactSignatures|FactCallArguments|FactMemberReferences,
		WithDeclarationRules(DeclarationRules(entry)),
		WithSignatureRules(SignatureRules(entry)),
		WithCallArgumentRules(CallArgumentRules(entry)),
	)
	if err != nil {
		t.Fatal(err)
	}
	res := program.Extract(tree)
	if !reflect.DeepEqual(program.ExtractBound(gts.Bind(tree)), res) {
		t.Fatal("ExtractBound mismatch")
	}

	type declKey struct{ kind, name, shape, container string }
	var decls []declKey
	for _, d := range res.Declarations {
		decls = append(decls, declKey{d.Kind, d.Name, d.Shape, d.Container})
		if d.Name == "local" {
			t.Fatalf("unexpected local binding in Declarations: %+v", d)
		}
	}
	for _, want := range []declKey{
		{"constant", "LIMIT", "", ""},
		{"variable", "COUNTER", "", ""},
		{"type", "Alias", "alias", ""},
		{"type", "Inner", "struct", "nested"},
		{"field", "val", "", "nested.Inner"},
		{"type", "Boxed", "struct", ""},
		{"field", "inner", "", "Boxed"},
		{"field", "count", "", "Boxed"},
		{"type", "Color", "enum", ""},
		{"constant", "Red", "", "Color"},
		{"constant", "Green", "", "Color"},
		{"type", "Raw", "union", ""},
		{"field", "i", "", "Raw"},
		{"type", "Service", "trait", ""},
		{"constant", "VERSION", "", "Service"},
		{"method", "run", "", "Service"},
		{"constant", "VERSION", "", "Color"},
		{"method", "run", "", "Color"},
		{"method", "generic_method", "", ""},
	} {
		found := false
		for _, got := range decls {
			if got == want {
				found = true
				break
			}
		}
		if !found {
			t.Fatalf("missing declaration %+v in %+v", want, decls)
		}
	}

	var sigsByName = make(map[string][]SignatureFact)
	for _, s := range res.Signatures {
		sigsByName[s.Name] = append(sigsByName[s.Name], s)
	}
	if got := sigsByName["helper"]; len(got) != 1 || got[0].Kind != "function" || got[0].Container != "nested" {
		t.Fatalf("nested helper signature = %+v", got)
	}
	if got := sigsByName["generic_method"]; len(got) != 1 || got[0].Kind != "method" {
		t.Fatalf("generic impl method signature = %+v", got)
	}
	if got := sigsByName["top"]; len(got) != 1 || got[0].Kind != "function" || len(got[0].TypeParameters) != 3 || len(got[0].Parameters) != 1 || len(got[0].Results) != 1 {
		t.Fatalf("top signature = %+v", got)
	}
	if len(sigsByName["run"]) != 2 || sigsByName["run"][1].Container != "Color" || len(sigsByName["run"][1].Modifiers) != 2 {
		t.Fatalf("run signatures = %+v", sigsByName["run"])
	}
	if len(sigsByName["run"][1].Parameters) != 3 || sigsByName["run"][1].Parameters[2].Name != "" {
		t.Fatalf("run[1] parameters (expected &self, x, anonymous tuple pattern) = %+v", sigsByName["run"][1].Parameters)
	}

	var argKinds []string
	for _, a := range res.CallArguments {
		argKinds = append(argKinds, a.Kind)
	}
	wantKinds := []string{"identifier", "selector", "unary", "unary", "binary", "index", "type_assertion", "func_literal"}
	if !reflect.DeepEqual(argKinds, wantKinds) {
		t.Fatalf("rust call argument kinds = %v, want %v", argKinds, wantKinds)
	}

	var reused FactSet
	program.ExtractInto(tree, &reused)
	if !reflect.DeepEqual(reused.Declarations, res.Declarations) || !reflect.DeepEqual(reused.Signatures, res.Signatures) || !reflect.DeepEqual(reused.CallArguments, res.CallArguments) {
		t.Fatal("ExtractInto mismatch")
	}
}
