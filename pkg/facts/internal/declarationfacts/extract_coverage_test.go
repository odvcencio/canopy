package declarationfacts

import "testing"

// covGrammar maps symbol index to name; fields are fixed ids.
func covGrammar() Grammar {
	names := []string{"end", "source_file", "identifier", "function_declaration", "block", "parameter_list", "comment", "type_identifier", "qualified_type"}
	syms := make(map[string]uint16, len(names))
	for i, n := range names {
		syms[n] = uint16(i)
	}
	fields := map[string]uint16{"name": 1, "body": 2, "type": 3, "parameters": 4, "receiver": 5}
	return Grammar{
		Names: names,
		Symbol: func(n string) (uint16, bool) {
			s, ok := syms[n]
			return s, ok
		},
		Field: func(n string) (uint16, bool) {
			f, ok := fields[n]
			return f, ok
		},
	}
}

const covSource = "Run Foo"

type covNode struct {
	sym        uint16
	parent     int
	children   []int
	fields     []uint16
	missing    bool
	unnamed    bool
	start, end uint32
}

// covTree builds:
//
//	1 source_file
//	  2 function_declaration (name=4 "Run", body=5, comment=6)
//	  3 function_declaration (name=7 "Foo")
//	8 type_identifier "Run"; 9 qualified_type (type=8)
func covTree(g Grammar) Reader[int] {
	nodes := []covNode{
		{},
		{sym: 1, children: []int{2, 3}, fields: []uint16{0, 0}, end: 7},
		{sym: 3, parent: 1, children: []int{4, 5, 6}, fields: []uint16{1, 2, 0}, end: 3},
		{sym: 3, parent: 1, children: []int{7}, fields: []uint16{1}, start: 4, end: 7},
		{sym: 2, parent: 2, start: 0, end: 3},
		{sym: 4, parent: 2, start: 4, end: 4},
		{sym: 6, parent: 2},
		{sym: 2, parent: 3, start: 4, end: 7},
		{sym: 7, parent: 9, start: 0, end: 3},
		{sym: 8, children: []int{8}, fields: []uint16{3}, start: 0, end: 3},
	}
	return Reader[int]{
		Language:   "cov",
		Symbol:     func(n int) uint16 { return nodes[n].sym },
		Parent:     func(n int) int { return nodes[n].parent },
		ChildCount: func(n int) int { return len(nodes[n].children) },
		Child:      func(n, i int) int { return nodes[n].children[i] },
		Field:      func(n, i int) uint16 { return nodes[n].fields[i] },
		Missing:    func(n int) bool { return nodes[n].missing },
		Named:      func(n int) bool { return !nodes[n].unnamed },
		Text:       func(n int, s []byte) string { return string(s[nodes[n].start:nodes[n].end]) },
		NodeType:   func(n int) string { return g.Names[nodes[n].sym] },
		StartByte:  func(n int) uint32 { return nodes[n].start },
		EndByte:    func(n int) uint32 { return nodes[n].end },
	}
}

func covFuncRule() Rule {
	return Rule{NodeType: "function_declaration", Kind: "function", NameField: "name", NameNodeType: "identifier", Ancestors: []string{"source_file"}}
}

func TestCovExtractFunctions(t *testing.T) {
	g := covGrammar()
	p := Compile(g, []Rule{covFuncRule()})
	if p == nil {
		t.Fatal("Compile returned nil")
	}
	r := covTree(g)
	var facts []Fact
	Extract(p, r, 1, []byte(covSource), &facts)
	if len(facts) != 2 || facts[0].Name != "Run" || facts[1].Name != "Foo" || facts[0].Kind != "function" {
		t.Fatalf("facts = %#v", facts)
	}
	Extract((*Program)(nil), r, 1, []byte(covSource), &facts)
	Extract(p, r, 0, []byte(covSource), &facts)
	Extract(p, r, 1, []byte(covSource), nil)
	if len(facts) != 2 {
		t.Fatal("nil extraction changed facts")
	}
}

func TestCovExtractSelfAndBaseRules(t *testing.T) {
	g := covGrammar()
	rules := []Rule{
		{NodeType: "identifier", Kind: "variable", NameSelf: true, NameNodeType: "identifier", Ancestors: []string{"function_declaration"}, Shape: "x"},
		{NodeType: "function_declaration", Kind: "type", BaseName: true, Embedded: true, TypeNames: []TypeNameRule{{NodeType: "identifier", Leaf: true}}, ExcludeNames: []string{"Foo"}},
		{NodeType: "function_declaration", Kind: "field", NameField: "name", NameNodeType: "identifier", NameWrappers: []string{"qualified_type"}, AnnotationField: "type", AnnotationWrapper: "qualified_type"},
	}
	p := Compile(g, rules)
	if p == nil {
		t.Fatal("Compile returned nil")
	}
	var facts []Fact
	Extract(p, covTree(g), 1, []byte(covSource), &facts)
}

func TestCovCompileRejectsBadRules(t *testing.T) {
	g := covGrammar()
	good := covFuncRule()
	if !ValidRule(g, good) {
		t.Fatal("valid rule rejected")
	}
	if Compile(g, nil) != nil {
		t.Fatal("empty rules compiled")
	}
	mutations := map[string]func(*Rule){
		"node absent":           func(r *Rule) { r.NodeType = "absent" },
		"kind empty":            func(r *Rule) { r.Kind = "" },
		"name field absent":     func(r *Rule) { r.NameField = "absent" },
		"name type absent":      func(r *Rule) { r.NameNodeType = "absent" },
		"ancestor absent":       func(r *Rule) { r.Ancestors = []string{"absent"} },
		"parent field absent":   func(r *Rule) { r.ParentChildField, r.ParentChildNodeType = "absent", "identifier" },
		"parent type absent":    func(r *Rule) { r.ParentChildField, r.ParentChildNodeType = "name", "absent" },
		"parent field only":     func(r *Rule) { r.ParentChildField = "name" },
		"self with name field":  func(r *Rule) { r.NameSelf, r.NameNodeType = true, "function_declaration" },
		"self wrong type":       func(r *Rule) { r.NameSelf, r.NameField, r.NameNodeType = true, "", "identifier" },
		"anonymous no path":     func(r *Rule) { r.AllowAnonymousContainer = true },
		"type field absent":     func(r *Rule) { r.TypeField = "absent" },
		"type node absent":      func(r *Rule) { r.TypeField, r.TypeNodeType = "name", "absent" },
		"annotation partial":    func(r *Rule) { r.AnnotationField = "name" },
		"annotation field gone": func(r *Rule) { r.AnnotationField, r.AnnotationWrapper = "absent", "identifier" },
		"annotation wrapper":    func(r *Rule) { r.AnnotationField, r.AnnotationWrapper = "name", "absent" },
		"base field absent":     func(r *Rule) { r.BaseName, r.BaseNameField = true, "absent" },
		"wrapper absent":        func(r *Rule) { r.NameWrappers = []string{"absent"} },
		"name path field":       func(r *Rule) { r.NamePaths = []TypeNameRule{{NodeType: "identifier", Field: "absent"}} },
		"name paths with self": func(r *Rule) {
			r.NameSelf, r.NameField, r.NameNodeType = true, "", "function_declaration"
			r.NamePaths = []TypeNameRule{{NodeType: "identifier", Leaf: true}}
		},
		"type names absent": func(r *Rule) { r.TypeNames = []TypeNameRule{{NodeType: "absent"}} },
		"container path absent": func(r *Rule) {
			r.ContainerPath = []ContainerRule{{NodeType: "absent", NameField: "name", NameNodeType: "identifier", Self: true}}
		},
		"container name no path": func(r *Rule) { r.ContainerNameField, r.ContainerNameNodeType = "name", "identifier" },
		"container name field": func(r *Rule) {
			r.Ancestors = []string{"source_file", "source_file"}
			r.ContainerNameField, r.ContainerNameNodeType, r.ContainerTypeField = "absent", "identifier", "body"
		},
		"container type field": func(r *Rule) {
			r.Ancestors = []string{"source_file", "source_file"}
			r.ContainerNameField, r.ContainerNameNodeType, r.ContainerTypeField = "name", "identifier", "absent"
		},
	}
	for name, mutate := range mutations {
		bad := good
		bad.Ancestors = append([]string(nil), good.Ancestors...)
		mutate(&bad)
		if got := Compile(g, []Rule{bad}); got != nil {
			t.Errorf("%s: invalid rule compiled", name)
		}
		if ValidRule(g, bad) {
			t.Errorf("%s: ValidRule accepted", name)
		}
	}
}

func TestCovCompileNamesValidation(t *testing.T) {
	g := covGrammar()
	good := []struct {
		types      []TypeNameRule
		containers []ContainerRule
	}{
		{types: []TypeNameRule{{NodeType: "type_identifier", Leaf: true}, {NodeType: "qualified_type", Field: "type"}}},
		{containers: []ContainerRule{{NodeType: "function_declaration", NameField: "name", NameNodeType: "identifier", Self: true}}},
	}
	for i, c := range good {
		if _, ok := CompileNames(g, c.types, c.containers); !ok {
			t.Errorf("valid case %d rejected", i)
		}
	}
	bad := []struct {
		types      []TypeNameRule
		containers []ContainerRule
	}{
		{types: []TypeNameRule{{NodeType: "absent"}}},
		{types: []TypeNameRule{{NodeType: "identifier", Field: "absent"}}},
		{containers: []ContainerRule{{NodeType: "absent", NameField: "name", NameNodeType: "identifier", TypeField: "type"}}},
		{containers: []ContainerRule{{NodeType: "function_declaration", NameField: "absent", NameNodeType: "identifier", TypeField: "type"}}},
		{containers: []ContainerRule{{NodeType: "function_declaration", NameField: "name", NameNodeType: "absent", TypeField: "type"}}},
		{containers: []ContainerRule{{NodeType: "function_declaration", NameField: "name", NameNodeType: "identifier", TypeField: "absent"}}},
		{containers: []ContainerRule{{NodeType: "function_declaration", NameField: "name", NameNodeType: "identifier", TypeField: "type", Ancestors: []string{"absent"}}}},
		{containers: []ContainerRule{{NodeType: "function_declaration", NameField: "name", NameNodeType: "identifier", TypeField: "type", ParentPath: []string{"absent"}}}},
		{containers: []ContainerRule{{NodeType: "function_declaration", NameField: "name", NameNodeType: "identifier", TypeField: "type", BodyWrappers: []TypeNameRule{{NodeType: "absent"}}}}},
	}
	for i, c := range bad {
		if _, ok := CompileNames(g, c.types, c.containers); ok {
			t.Errorf("invalid case %d accepted", i)
		}
	}
}

func TestCovResolveSymbols(t *testing.T) {
	g := covGrammar()
	set, ok := ResolveSymbols(g, "identifier")
	if !ok || len(set) != 1 || !HasSymbol(set, 2) {
		t.Fatalf("ResolveSymbols = %v, %v", set, ok)
	}
	if _, ok := ResolveSymbols(g, "absent"); ok {
		t.Fatal("absent resolved")
	}
	dup := Grammar{
		Names:  []string{"end", "block", "identifier", "block"},
		Symbol: func(name string) (uint16, bool) { return 1, name == "block" },
		Field:  func(string) (uint16, bool) { return 0, false },
	}
	dupSet, ok := ResolveSymbols(dup, "block")
	if !ok || len(dupSet) != 2 || !HasSymbol(dupSet, 1) || !HasSymbol(dupSet, 3) || HasSymbol(dupSet, 2) {
		t.Fatalf("duplicate ResolveSymbols = %v", dupSet)
	}
	if HasSymbol(nil, 1) {
		t.Fatal("nil set has symbol")
	}
	if set, ok := ResolveSymbolSet(g); !ok || set != nil {
		t.Fatalf("empty ResolveSymbolSet = %v, %v", set, ok)
	}
	if set, ok := ResolveSymbolSet(g, "", "identifier", "function_declaration"); !ok || !HasSymbol(set, 2) || !HasSymbol(set, 3) {
		t.Fatalf("ResolveSymbolSet = %v, %v", set, ok)
	}
	if _, ok := ResolveSymbolSet(g, "identifier", "absent"); ok {
		t.Fatal("ResolveSymbolSet accepted absent name")
	}
}

func TestCovTreeHelpers(t *testing.T) {
	g := covGrammar()
	r := covTree(g)
	ident := SymbolSetOf(2)

	if ChildByField(r, 1, 0) != 0 || ChildByField(r, 0, 1) != 0 || ChildByField(r, 2, 0) != 0 {
		t.Fatal("ChildByField should return zero for missing or zero field")
	}
	if ChildByField(r, 2, 1) != 4 {
		t.Fatal("ChildByField name != 4")
	}
	if SingleChild(r, 0) != 0 || SingleChild(r, 2) != 0 || SingleChild(r, 9) != 8 {
		t.Fatal("SingleChild mismatch")
	}
	if !HasFieldChild(r, 2, 1, ident) || HasFieldChild(r, 2, 0, ident) || HasFieldChild(r, 2, 1, SymbolSetOf(4)) || HasFieldChild(r, 0, 1, ident) {
		t.Fatal("HasFieldChild mismatch")
	}
	if !MatchesAncestors(r, 4, []SymbolSet{SymbolSetOf(3), SymbolSetOf(1)}) || MatchesAncestors(r, 4, []SymbolSet{SymbolSetOf(5)}) {
		t.Fatal("MatchesAncestors mismatch")
	}
	if !MatchesAncestors(r, 4, nil) {
		t.Fatal("empty ancestor path should match")
	}

	names, ok := CompileNames(g, []TypeNameRule{{NodeType: "type_identifier", Leaf: true}, {NodeType: "qualified_type", Field: "type"}}, nil)
	if !ok {
		t.Fatal("CompileNames failed")
	}
	if !HasType(names, r, 9, 7) || HasType(names, r, 9, 99) || HasType(nil, r, 9, 7) || HasType(names, r, 0, 7) {
		t.Fatal("HasType mismatch")
	}
	if Base(names, r, 9) != 8 || Base(names, r, 8) != 8 || Base(names, r, 2) != 0 || Base(nil, r, 9) != 0 || Base(names, r, 0) != 0 {
		t.Fatal("Base mismatch")
	}

	cn, ok := CompileNames(g, nil, []ContainerRule{{NodeType: "function_declaration", NameField: "name", NameNodeType: "identifier", Self: true}})
	if !ok {
		t.Fatal("container CompileNames failed")
	}
	cs := Containers(cn, r, 2, []byte(covSource))
	if len(cs) != 1 || cs[0].Name != "Run" || cs[0].Node != 2 {
		t.Fatalf("Containers = %#v", cs)
	}
	if Containers(nil, r, 2, []byte(covSource)) != nil || Containers(cn, r, 0, []byte(covSource)) != nil {
		t.Fatal("nil or zero containers should be nil")
	}
}

// SymbolSetOf is a test helper building a one-symbol set.
func SymbolSetOf(s uint16) SymbolSet { return SymbolSet{s: true} }
