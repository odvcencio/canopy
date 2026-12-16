package facts_test

import (
	"bytes"
	"encoding/json"
	"reflect"
	"testing"

	gts "github.com/odvcencio/gotreesitter"
	"github.com/odvcencio/gotreesitter/grammars"
	"m31labs.dev/canopy/pkg/facts"
)

func TestTypeExpressionOperands(t *testing.T) {
	const alias = `type View<T> = Filter<ns.Job<T>, ("skip" | /* key */ 'reset')>;`
	src := []byte("// café\nexport " + alias + "\nlet result: View<number>;")
	type expression struct {
		kind, text, name string
		operands         []string
	}
	want := []expression{
		{"type_alias_declaration", alias, "View", []string{`Filter<ns.Job<T>, ("skip" | /* key */ 'reset')>`}},
		{"generic_type", `Filter<ns.Job<T>, ("skip" | /* key */ 'reset')>`, "Filter", []string{"ns.Job<T>", `("skip" | /* key */ 'reset')`}},
		{"generic_type", "ns.Job<T>", "ns.Job", []string{"T"}},
		{"parenthesized_type", `("skip" | /* key */ 'reset')`, "", []string{`"skip" | /* key */ 'reset'`}},
		{"union_type", `"skip" | /* key */ 'reset'`, "", []string{`"skip"`, "'reset'"}},
		{"type_annotation", ": View<number>", "", []string{"View<number>"}},
		{"generic_type", "View<number>", "View", []string{"number"}},
	}
	for _, file := range []string{"view.ts", "view.tsx"} {
		t.Run(file, func(t *testing.T) {
			tree := parseUnderstandingTree(t, file, src)
			defer tree.Release()
			program, err := facts.NewFactProgram(tree.Language(), facts.FactTypeExpressions)
			if err != nil {
				t.Fatal(err)
			}
			result := program.Extract(tree)
			var got []expression
			for _, f := range result.TypeExpressions {
				if f.Lang != tree.Language().Name || f.Incomplete {
					t.Fatalf("unexpected fact: %+v", f)
				}
				item := expression{kind: f.NodeType, text: string(src[f.StartByte:f.EndByte]), name: string(src[f.NameStartByte:f.NameEndByte])}
				for _, op := range f.Operands {
					item.operands = append(item.operands, string(src[op.StartByte:op.EndByte]))
				}
				got = append(got, item)
			}
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("got %#v, want %#v", got, want)
			}
			for i, value := range []string{"skip", "reset"} {
				op := result.TypeExpressions[4].Operands[i]
				if op.NodeType != "literal_type" || op.StringValue == nil || *op.StringValue != value {
					t.Fatalf("literal %d: %+v", i, op)
				}
			}
			if !reflect.DeepEqual(program.ExtractBound(gts.Bind(tree)), result) {
				t.Fatal("bound extraction differs")
			}
		})
	}
}

func TestTypeExpressionMixedOperands(t *testing.T) {
	src := []byte(`type X<K> = MapTo</* first */ "run" | K | keyof K, '', 'a\n', 42, true>;`)
	tree := parseUnderstandingTree(t, "mixed.ts", src)
	defer tree.Release()
	program, err := facts.NewFactProgram(tree.Language(), facts.FactAll|facts.FactTypeExpressions)
	if err != nil {
		t.Fatal(err)
	}
	result := program.Extract(tree)
	all := result.TypeExpressions
	if len(all) != 4 || len(all[1].Operands) != 5 || len(all[2].Operands) != 2 || len(all[3].Operands) != 2 {
		t.Fatalf("unexpected type expressions: %+v", all)
	}
	args, outer, inner := all[1].Operands, all[2].Operands, all[3].Operands
	if args[0].NodeType != "union_type" || outer[0].StartByte != all[3].StartByte || outer[0].EndByte != all[3].EndByte ||
		outer[1].NodeType != "index_type_query" || inner[1].NodeType != "type_identifier" || string(src[inner[1].StartByte:inner[1].EndByte]) != "K" {
		t.Fatalf("lost a union branch: %+v", all)
	}
	if args[1].StringValue == nil || *args[1].StringValue != "" || inner[0].StringValue == nil || *inner[0].StringValue != "run" {
		t.Fatal("missing empty or non-empty literal")
	}
	for _, op := range []facts.TypeOperand{args[2], args[3], args[4], outer[1], inner[1]} {
		if op.StringValue != nil {
			t.Fatalf("unexpected string for %+v", op)
		}
	}
	legacy, err := facts.NewFactProgram(tree.Language(), facts.FactAll)
	if err != nil {
		t.Fatal(err)
	}
	legacy.ExtractInto(tree, &result)
	if len(result.TypeExpressions) != 0 || cap(result.TypeExpressions) < len(all) || all[1].Operands != nil {
		t.Fatal("type expression storage not cleared and retained")
	}
	data, err := json.Marshal(result)
	if err != nil || bytes.Contains(data, []byte("TypeExpressions")) {
		t.Fatalf("legacy JSON: %s, %v", data, err)
	}
}

func TestTypeExpressionRecovery(t *testing.T) {
	lang := grammars.DetectLanguage("incomplete.ts").Language()
	tree, err := gts.NewParser(lang).Parse([]byte("type Broken = Pair<A, B;"))
	if err != nil {
		t.Fatal(err)
	}
	defer tree.Release()
	program, err := facts.NewFactProgram(lang, facts.FactTypeExpressions)
	if err != nil {
		t.Fatal(err)
	}
	got := program.Extract(tree).TypeExpressions
	if len(got) == 0 || !got[0].Incomplete {
		t.Fatalf("unmarked recovery: %s, %+v", tree.RootNode().SExpr(lang), got)
	}
}

func TestTypeExpressionsIgnoreOtherLanguages(t *testing.T) {
	tree := parseUnderstandingTree(t, "example.go", []byte("package p\ntype Set[T any] map[T]bool\nvar s Set[int]\n"))
	defer tree.Release()
	program, err := facts.NewFactProgram(tree.Language(), facts.FactTypeExpressions)
	if err != nil {
		t.Fatal(err)
	}
	if got := program.Extract(tree).TypeExpressions; len(got) != 0 {
		t.Fatalf("unexpected facts: %+v", got)
	}
}
