package federation

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"m31labs.dev/canopy/pkg/model"
	"m31labs.dev/canopy/pkg/similarity"
	"m31labs.dev/canopy/pkg/vectorindex"
)

func TestSearchFederatedSemanticCompanionAndEmbedded(t *testing.T) {
	ctx := context.Background()
	rootA, indexA := semanticFixture(t)
	rootB, indexB := semanticFixture(t)
	exports := t.TempDir()
	for _, spec := range []struct {
		name, file string
		index      *model.Index
	}{
		{"alpha", "z-export.canopyindex", indexA},
		{"bravo", "a-export.canopyindex", indexB},
	} {
		// Exports can come from a host with different checkout paths.
		idx := *spec.index
		idx.Root = filepath.Join(exports, "missing", spec.name)
		if err := Save(filepath.Join(exports, spec.file), &ExportedIndex{RepoName: spec.name, Index: idx}); err != nil {
			t.Fatal(err)
		}
	}
	semantic, err := vectorindex.BuildFromIndex(indexA, rootA, vectorindex.BuildOptions{})
	if err != nil {
		t.Fatal(err)
	}
	fed, err := Load(exports)
	if err != nil {
		t.Fatal(err)
	}
	roots := map[string]string{"bravo": rootB}
	for _, ext := range []string{".ctqv", ".canopyvectors"} {
		path := filepath.Join(exports, "z-export"+ext)
		if err := semantic.Save(path); err != nil {
			t.Fatal(err)
		}
		all, err := SearchFederatedSemantic(ctx, fed, roots, "calculate checksum", 0)
		if err != nil || len(all) < 3 {
			t.Fatalf("default search with %s = %+v, %v", ext, all, err)
		}
		for i, repo := range []string{"alpha", "bravo"} {
			if hit := all[i]; hit.RepoName != repo || hit.File != "worker.go" || hit.Name != "CalculateChecksum" || hit.StartLine != 2 {
				t.Fatalf("search hit %d with %s = %+v", i, ext, hit)
			}
		}
		if all[0].Score != all[1].Score || all[1].Score <= all[2].Score {
			t.Fatalf("expected tied checksum results ahead of unrelated hits: %+v", all)
		}
		top, err := SearchFederatedSemantic(ctx, fed, roots, "calculate checksum", 1)
		if err != nil || !reflect.DeepEqual(top, all[:1]) {
			t.Fatalf("top result with %s = %+v, %v, want %+v", ext, top, err, all[:1])
		}
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := os.Stat(filepath.Join(exports, "a-export.canopyvectors")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("in-memory search wrote a companion: %v", err)
	}
	if err := os.WriteFile(filepath.Join(exports, "z-export.canopyvectors"), []byte("corrupt CTQV"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := SearchFederatedSemantic(ctx, fed, roots, "checksum", 1); err == nil || !strings.Contains(err.Error(), `repo "alpha"`) {
		t.Fatalf("corrupt companion error = %v", err)
	}
}

func TestSearchFederatedSemanticValidatesRequest(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := SearchFederatedSemantic(ctx, nil, nil, "checksum", 1); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled search returned %v", err)
	}
	if _, err := SearchFederatedSemantic(context.Background(), nil, nil, " ", 0); err == nil {
		t.Fatal("blank query accepted")
	}
	if _, err := SearchFederatedSemantic(context.Background(), nil, nil, "checksum", -1); err == nil {
		t.Fatal("negative top accepted")
	}
}

func TestFindFederatedClonesSameRelativeFile(t *testing.T) {
	rootA, indexA := semanticFixture(t)
	_, indexB := semanticFixture(t)
	indexA.Root = ""
	fed := &FederatedIndex{Indexes: []ExportedEntry{{RepoName: "bravo", Index: indexB}, {RepoName: "alpha", Index: indexA}}}
	roots := map[string]string{"alpha": rootA}
	clones, err := FindFederatedClones(fed, roots, 0.99, 0)
	if err != nil || len(clones) != 2 {
		t.Fatalf("FindFederatedClones = %+v, %v, want two cross-repo pairs", clones, err)
	}
	for _, clone := range clones {
		if clone.RepoA != "alpha" || clone.RepoB != "bravo" || clone.A.File != "worker.go" || clone.B.File != "worker.go" ||
			clone.A.Name != clone.B.Name || clone.Method != similarity.ModeTurboQuant || clone.Score < 0.99 {
			t.Errorf("unexpected clone %+v", clone)
		}
	}
	slices.Reverse(fed.Indexes)
	top, err := FindFederatedClones(fed, roots, 0.99, 1)
	if err != nil || !reflect.DeepEqual(top, clones[:1]) {
		t.Fatalf("limited clone search = %+v, %v, want %+v", top, err, clones[:1])
	}
	if indexA.Files[0].Path != "worker.go" || indexB.Files[0].Path != "worker.go" {
		t.Fatal("clone detection modified the exported indexes")
	}
	if _, err := FindFederatedClones(fed, nil, 0.99, 1); err == nil || !strings.Contains(err.Error(), `repo "alpha"`) {
		t.Fatalf("missing checkout root error = %v", err)
	}
}

func semanticFixture(t *testing.T) (string, *model.Index) {
	t.Helper()
	root := t.TempDir()
	const path = "worker.go"
	const source = `package worker
func CalculateChecksum(data []byte) uint32 { var sum uint32; for _, b := range data { sum += uint32(b) }; return sum }
func RenderImage() string { return "pixel" }
`
	if err := os.WriteFile(filepath.Join(root, path), []byte(source), 0o600); err != nil {
		t.Fatal(err)
	}
	return root, &model.Index{Root: root, Files: []model.FileSummary{{Path: path, Language: "go", Symbols: []model.Symbol{
		{File: path, Kind: "function_definition", Name: "CalculateChecksum", StartLine: 2, EndLine: 2},
		{File: path, Kind: "function_definition", Name: "RenderImage", StartLine: 3, EndLine: 3},
	}}}}
}
