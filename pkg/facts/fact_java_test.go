package facts

import (
	"reflect"
	"testing"

	gts "github.com/odvcencio/gotreesitter"
	"github.com/odvcencio/gotreesitter/grammars"
)

func TestJavaRulesGateZeroDropsAndForeignEmpty(t *testing.T) {
	entry := grammars.LangEntry{Name: "java", Language: grammars.JavaLanguage}
	if got := DeclarationRules(entry); len(got) != len(declarationRuleTable["java"]) {
		t.Fatalf("DeclarationRules(java) = %d, want all %d rules", len(got), len(declarationRuleTable["java"]))
	}
	if got := SignatureRules(entry); len(got) != len(signatureRuleTable["java"]) {
		t.Fatalf("SignatureRules(java) = %d, want all %d rules", len(got), len(signatureRuleTable["java"]))
	}
	if got := CallArgumentRules(entry); len(got) != len(callArgumentRuleTable["java"]) {
		t.Fatalf("CallArgumentRules(java) = %d, want all %d rules", len(got), len(callArgumentRuleTable["java"]))
	}

	foreign := grammars.LangEntry{Name: "java", Language: grammars.GoLanguage}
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

func TestFactProgramJavaDeclarationsSignaturesAndCallArgs(t *testing.T) {
	src := []byte(`package demo;

public class Service<T extends Number> {
    private int count;
    public Service(int init) {
        super();
        int local = init;
        this.count = local;
    }
    public static <U> int run(final int a, String... rest) {
        call(a, this.count, other(), new Foo("s"), 1, "x", 'c', true, null, -a, a + 1, arr[0], (int) a, v -> v + 1, String::length, (a));
        return a;
    }
    public static class Inner {
        String label;
    }
}

public interface Api {
    int LIMIT = 10;
    void ping(int x);
}

public enum Kind {
    A, B;
    public int code() { return 1; }
}

public @interface Tag {
    String value() default "";
}

public record Pair(int a, int b) {
    public Pair {}
}
`)
	entry := grammars.LangEntry{Name: "java", Language: grammars.JavaLanguage}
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
		{"type", "Service", "class", ""},
		{"field", "count", "", "Service"},
		{"constructor", "Service", "", "Service"},
		{"method", "run", "", "Service"},
		{"type", "Inner", "class", "Service"},
		{"field", "label", "", "Service.Inner"},
		{"type", "Api", "interface", ""},
		{"constant", "LIMIT", "", "Api"},
		{"method", "ping", "", "Api"},
		{"type", "Kind", "enum", ""},
		{"constant", "A", "", "Kind"},
		{"constant", "B", "", "Kind"},
		{"method", "code", "", "Kind"},
		{"type", "Tag", "annotation", ""},
		{"method", "value", "", "Tag"},
		{"type", "Pair", "record", ""},
		{"constructor", "Pair", "", "Pair"},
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

	sigs := make(map[string]SignatureFact)
	for _, s := range res.Signatures {
		sigs[s.Kind+":"+s.Name] = s
	}
	ctor, ok := sigs["constructor:Service"]
	if !ok || ctor.Container != "Service" || len(ctor.Parameters) != 1 || len(ctor.Modifiers) != 1 {
		t.Fatalf("constructor signature = %+v", ctor)
	}
	run, ok := sigs["method:run"]
	if !ok || run.Container != "Service" || len(run.Modifiers) != 1 || len(run.TypeParameters) != 1 || len(run.Parameters) != 2 || !run.Parameters[1].Variadic || run.Parameters[1].Name != "rest" || len(run.Results) != 1 || run.Results[0].Type != "int" {
		t.Fatalf("run method signature = %+v", run)
	}

	// Standalone constructor call `new Foo("s")` plus `call(...)` args.
	if len(res.CallArguments) != 17 {
		t.Fatalf("java call arguments len = %d, want 17 (%+v)", len(res.CallArguments), res.CallArguments)
	}
	var callArgKinds []string
	var ctorArgs []CallArgumentFact
	for _, a := range res.CallArguments {
		if string(src[a.CallStartByte:a.CallEndByte]) == `new Foo("s")` {
			ctorArgs = append(ctorArgs, a)
		} else {
			callArgKinds = append(callArgKinds, a.Kind)
		}
	}
	if len(ctorArgs) != 1 || ctorArgs[0].Kind != "literal" {
		t.Fatalf("standalone constructor args = %+v", ctorArgs)
	}
	wantKinds := []string{
		"identifier", "selector", "call", "call",
		"literal", "literal", "literal", "literal", "literal",
		"unary", "binary", "index", "type_assertion", "func_literal", "func_literal", "parenthesized",
	}
	if !reflect.DeepEqual(callArgKinds, wantKinds) {
		t.Fatalf("java call arg kinds = %v, want %v", callArgKinds, wantKinds)
	}

	var reused FactSet
	program.ExtractInto(tree, &reused)
	if !reflect.DeepEqual(reused.Declarations, res.Declarations) || !reflect.DeepEqual(reused.Signatures, res.Signatures) || !reflect.DeepEqual(reused.CallArguments, res.CallArguments) {
		t.Fatal("ExtractInto mismatch")
	}
}
