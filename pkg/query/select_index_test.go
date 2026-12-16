package query

import (
	"testing"

	"m31labs.dev/canopy/pkg/model"
)

func TestSelectIndex(t *testing.T) {
	first := model.Symbol{Kind: "function_definition", Name: "one", File: "a.go"}
	second := model.Symbol{Kind: "type_definition", Name: "two", File: "b.go"}
	idx := &model.Index{Files: []model.FileSummary{{Symbols: []model.Symbol{first}}, {Symbols: []model.Symbol{second}}}}
	got, err := SelectIndexString(idx, "function_definition")
	if err != nil || len(got) != 1 || got[0].Name != "one" {
		t.Fatalf("SelectIndexString() = %#v, %v", got, err)
	}
	all := SelectIndex(idx, Selector{Kind: "*"})
	if len(all) != 2 || all[0].Name != "one" || all[1].Name != "two" {
		t.Fatalf("SelectIndex() order = %#v", all)
	}
}

func TestSelectIndexStringInvalid(t *testing.T) {
	if _, err := SelectIndexString(nil, "bad kind!"); err == nil {
		t.Fatal("expected selector error")
	}
}
