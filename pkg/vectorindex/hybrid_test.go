package vectorindex

import (
	"context"
	"math"
	"path/filepath"
	"slices"
	"testing"
)

func TestHybridSearchFusesRanksAndBoostsExactName(t *testing.T) {
	idx, err := BuildFromIndex(vectorFixture(t), "", BuildOptions{})
	if err != nil {
		t.Fatal(err)
	}
	opts := HybridSearchOptions{Top: 3, Kind: "function_definition", Language: "GO", Path: "a"}
	const query = "invoke WriteCacheFile"
	hits, err := idx.HybridSearch(t.Context(), query, opts)
	if err != nil || len(hits) != 2 || hits[0].Name != "WriteCacheFile" || hits[1].Name != "EncodeImage" {
		t.Fatalf("hybrid search = %+v, %v", hits, err)
	}
	pure, err := idx.Search(t.Context(), query, SearchOptions(opts))
	if err != nil || len(pure) != 2 {
		t.Fatalf("semantic search = %+v, %v", pure, err)
	}
	for i, hit := range hits {
		rank := slices.IndexFunc(pure, func(p SearchHit) bool { return p.Name == hit.Name })
		want := 1 / float64(61+rank)
		if i == 0 {
			want += 3.0 / 61
		} else {
			want += 1.0 / 62
		}
		if math.Abs(float64(hit.Score)-want) > 1e-7 {
			t.Fatalf("score for %s = %v, want %v", hit.Name, hit.Score, want)
		}
	}
	path := filepath.Join(t.TempDir(), "hybrid.ctqv")
	if err := idx.Save(path); err != nil {
		t.Fatal(err)
	}
	reloaded, err := mustOpenVector(t, path).HybridSearch(t.Context(), query, opts)
	if err != nil || !slices.Equal(hits, reloaded) {
		t.Fatalf("persisted hybrid search = %+v, %v; want %+v", reloaded, err, hits)
	}
}

func TestHybridSearchTiesFiltersAndCancellation(t *testing.T) {
	idx, err := BuildFromIndex(vectorFixture(t), "", BuildOptions{})
	if err != nil {
		t.Fatal(err)
	}
	for _, fast := range []bool{false, true} {
		hits, err := idx.HybridSearch(t.Context(), "---", HybridSearchOptions{Top: 2, Kind: "function_definition", FastScan: fast})
		if err != nil || len(hits) != 2 || hits[0].Name != "WriteCacheFile" || hits[1].Name != "EncodeImage" {
			t.Fatalf("tie order (FastScan %t) = %+v, %v", fast, hits, err)
		}
	}
	empty, err := idx.HybridSearch(t.Context(), "cache", HybridSearchOptions{Language: "rust"})
	if err != nil || empty == nil || len(empty) != 0 {
		t.Fatalf("empty search = %v, %v", empty, err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := idx.HybridSearch(ctx, "cache", HybridSearchOptions{}); err != context.Canceled {
		t.Fatalf("canceled search error = %v", err)
	}
}
