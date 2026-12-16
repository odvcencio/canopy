package facts_test

import (
	"reflect"
	"testing"

	gts "github.com/odvcencio/gotreesitter"
	"m31labs.dev/canopy/pkg/facts"
)

func TestMemberReferences(t *testing.T) {
	src := []byte(`const café = {};
café.a.b = rhs.c;
obj?.save(arg.x);
new ns.Row();
a.count += b.step;
++a.index;
delete obj.key;
class Box { #id; read() { return this.#id; } }
const {label: local} = item;
obj[key]; const attrs = {plain: local};`)
	type use struct{ expression, receiver, name, kind string }
	want := []use{
		{"café.a.b", "café.a", "b", "write"},
		{"café.a", "café", "a", "access"},
		{"rhs.c", "rhs", "c", "access"},
		{"obj?.save", "obj", "save", "call"},
		{"arg.x", "arg", "x", "access"},
		{"ns.Row", "ns", "Row", "constructor"},
		{"a.count", "a", "count", "read_write"},
		{"b.step", "b", "step", "access"},
		{"a.index", "a", "index", "read_write"},
		{"obj.key", "obj", "key", "delete"},
		{"this.#id", "this", "#id", "access"},
	}
	for _, file := range []string{"members.js", "members.ts", "members.tsx"} {
		t.Run(file, func(t *testing.T) {
			tree := parseUnderstandingTree(t, file, src)
			lang := tree.Language()
			program, err := facts.NewFactProgram(lang, facts.FactMemberReferences)
			if err != nil {
				t.Fatal(err)
			}
			result := program.Extract(tree)
			var got []use
			for _, ref := range result.MemberReferences {
				if ref.Lang != lang.Name || ref.Name != string(src[ref.NameStartByte:ref.NameEndByte]) {
					t.Fatalf("invalid member: %+v", ref)
				}
				got = append(got, use{string(src[ref.StartByte:ref.EndByte]), string(src[ref.ReceiverStartByte:ref.ReceiverEndByte]), ref.Name, ref.Kind})
			}
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("got %#v, want %#v", got, want)
			}
			if len(result.Calls) != 0 || !reflect.DeepEqual(program.ExtractBound(gts.Bind(tree)), result) {
				t.Fatal("unexpected calls or bound tree mismatch")
			}
			combined, err := facts.NewFactProgram(lang, facts.FactAll|facts.FactMemberReferences)
			if err != nil {
				t.Fatal(err)
			}
			both := combined.Extract(tree)
			if !reflect.DeepEqual(both.MemberReferences, result.MemberReferences) || len(both.Calls) != 1 || both.Calls[0].NameStartByte != result.MemberReferences[3].NameStartByte {
				t.Fatalf("combined extraction: %+v", both)
			}
			legacy, err := facts.NewFactProgram(lang, facts.FactAll)
			if err != nil {
				t.Fatal(err)
			}
			legacy.ExtractInto(tree, &result)
			if len(result.MemberReferences) != 0 || cap(result.MemberReferences) < len(want) {
				t.Fatal("member storage not cleared and retained")
			}
		})
	}
}

func TestMemberReferenceTypeQueryUsesDirectProperty(t *testing.T) {
	src := []byte("type Result = ReturnType<typeof api.service.store.read>;")
	for _, file := range []string{"types.ts", "types.tsx"} {
		tree := parseUnderstandingTree(t, file, src)
		program, err := facts.NewFactProgram(tree.Language(), facts.FactMemberReferences)
		if err != nil {
			t.Fatal(err)
		}
		refs := program.Extract(tree).MemberReferences
		want := []string{"read", "store", "service"}
		if len(refs) != len(want) {
			t.Fatalf("%s: got %+v", file, refs)
		}
		for i, r := range refs {
			if r.Name != want[i] || r.ReceiverEndByte > r.NameStartByte || string(src[r.NameStartByte:r.NameEndByte]) != want[i] {
				t.Fatalf("%s: expected direct property %q, got %+v", file, want[i], r)
			}
		}
	}
}

func TestMemberReferenceScope(t *testing.T) {
	const view = `function View() {
    if (new.target) return null;
    return <UI.Forms.Row value={typeof a.b.c}><Foo.Bar />{data.text}</UI.Forms.Row>;
}`
	for _, file := range []string{"scope.js", "scope.tsx"} {
		src := []byte(view)
		if file == "scope.tsx" {
			src = []byte("type Item = Models.Item;\n" + view)
		}
		tree := parseUnderstandingTree(t, file, src)
		program, err := facts.NewFactProgram(tree.Language(), facts.FactMemberReferences)
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, ref := range program.Extract(tree).MemberReferences {
			got = append(got, string(src[ref.StartByte:ref.EndByte]))
		}
		if want := []string{"a.b.c", "a.b", "data.text"}; !reflect.DeepEqual(got, want) {
			t.Fatalf("%s: got %v, want %v", file, got, want)
		}
	}
}

func TestMemberReferencesMultiLanguage(t *testing.T) {
	type use struct{ expression, receiver, name, kind string }
	cases := []struct {
		name string
		file string
		src  string
		want []use
	}{
		{
			name: "go",
			file: "members.go",
			src: `package p
func f() {
	a.b.c = rhs.x
	a.count += b.step
	a.index++
	pkg.Call(arg.val)
	svc.Generic[int](1, 2)
}`,
			want: []use{
				{"a.b.c", "a.b", "c", "write"},
				{"a.b", "a", "b", "access"},
				{"rhs.x", "rhs", "x", "access"},
				{"a.count", "a", "count", "read_write"},
				{"b.step", "b", "step", "access"},
				{"a.index", "a", "index", "read_write"},
				{"pkg.Call", "pkg", "Call", "call"},
				{"arg.val", "arg", "val", "access"},
				{"svc.Generic", "svc", "Generic", "call"},
			},
		},
		{
			name: "python",
			file: "members.py",
			src: `def f():
    a.b.c = rhs.x
    a.count += b.step
    del obj.key
    self.save(arg.val)
`,
			want: []use{
				{"a.b.c", "a.b", "c", "write"},
				{"a.b", "a", "b", "access"},
				{"rhs.x", "rhs", "x", "access"},
				{"a.count", "a", "count", "read_write"},
				{"b.step", "b", "step", "access"},
				{"obj.key", "obj", "key", "delete"},
				{"self.save", "self", "save", "call"},
				{"arg.val", "arg", "val", "access"},
			},
		},
		{
			name: "rust",
			file: "members.rs",
			src: `fn f() {
    a.b.c = rhs.x;
    a.count += b.step;
    self.save(arg.val);
    x.parse::<i32>();
    let _ = pair.0;
}`,
			want: []use{
				{"a.b.c", "a.b", "c", "write"},
				{"a.b", "a", "b", "access"},
				{"rhs.x", "rhs", "x", "access"},
				{"a.count", "a", "count", "read_write"},
				{"b.step", "b", "step", "access"},
				{"self.save", "self", "save", "call"},
				{"arg.val", "arg", "val", "access"},
				{"x.parse", "x", "parse", "call"},
			},
		},
		{
			name: "java",
			file: "Members.java",
			src: `class Members {
    void f() {
        this.a.b = rhs.x;
        this.count += b.step;
        this.index++;
        obj.save(arg.val);
        bare();
    }
}`,
			want: []use{
				{"this.a.b", "this.a", "b", "write"},
				{"this.a", "this", "a", "access"},
				{"rhs.x", "rhs", "x", "access"},
				{"this.count", "this", "count", "read_write"},
				{"b.step", "b", "step", "access"},
				{"this.index", "this", "index", "read_write"},
				{"obj.save", "obj", "save", "call"},
				{"arg.val", "arg", "val", "access"},
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			src := []byte(tc.src)
			tree := parseUnderstandingTree(t, tc.file, src)
			defer tree.Release()
			program, err := facts.NewFactProgram(tree.Language(), facts.FactMemberReferences)
			if err != nil {
				t.Fatal(err)
			}
			result := program.Extract(tree)
			var got []use
			for _, ref := range result.MemberReferences {
				if ref.Lang != tree.Language().Name || ref.Name != string(src[ref.NameStartByte:ref.NameEndByte]) {
					t.Fatalf("invalid member ref: %+v", ref)
				}
				got = append(got, use{
					string(src[ref.StartByte:ref.EndByte]),
					string(src[ref.ReceiverStartByte:ref.ReceiverEndByte]),
					ref.Name,
					ref.Kind,
				})
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("got %#v, want %#v", got, tc.want)
			}
		})
	}
}
