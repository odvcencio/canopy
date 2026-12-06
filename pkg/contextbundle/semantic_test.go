package contextbundle

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestSemanticScoring(t *testing.T) {
	root := t.TempDir()
	const source = "package fixture\nfunc Process() {\n\tvalidateJwtCredentials()\n}\n"
	if err := os.WriteFile(filepath.Join(root, "process.go"), []byte(source), 0o600); err != nil {
		t.Fatal(err)
	}
	candidates := []*candidateItem{
		{ID: "body", Name: "Process", Kind: "function", Signature: "func Process()", Path: "process.go", StartLine: 2, EndLine: 4},
		{ID: "doc", Name: "Check", Path: "auth.go", DocComment: "Validate JWT credentials."},
		{ID: "unrelated", Name: "Compress", Signature: "func Compress()", Path: "gzip.go"},
	}
	req := Request{Root: root, Intent: TaskIntent{DerivedQuery: "validate jwt credentials", OriginalRequest: "compress logs"}}
	scoreCandidates(candidates, nil, req)
	var reasons [][]SelectionReason
	for _, c := range candidates[:2] {
		if points, ok := hasReason(c.Reasons, "semantic_similarity"); !ok || points <= 0 || points > scoreSemanticMax {
			t.Fatalf("%s semantic points = %d, reasons = %+v", c.ID, points, c.Reasons)
		}
	}
	if _, ok := hasReason(candidates[0].Reasons, "task_term_match"); ok {
		t.Fatal("the body-only match should come from semantic scoring")
	}
	if _, ok := hasReason(candidates[2].Reasons, "semantic_similarity"); ok {
		t.Fatal("unrelated candidate received semantic points")
	}
	for _, c := range candidates {
		reasons = append(reasons, c.Reasons)
	}
	scoreCandidates(candidates, nil, req)
	for i, c := range candidates {
		if !reflect.DeepEqual(reasons[i], c.Reasons) {
			t.Fatalf("%s reasons changed on repeat: %+v vs %+v", c.ID, reasons[i], c.Reasons)
		}
	}

	for _, query := range []string{"", " \n ", "..."} {
		if got := semanticTaskPoints(query, root, candidates); got != nil {
			t.Fatalf("query %q produced semantic points %v", query, got)
		}
	}
}
