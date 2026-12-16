package vectorindex

import (
	"math"
	"testing"
)

func assertFiniteVector(t *testing.T, label string, vector []float32) {
	t.Helper()
	if len(vector) != Dimension {
		t.Fatalf("%s: got dimension %d, want %d", label, len(vector), Dimension)
	}
	for i, value := range vector {
		f := float64(value)
		if math.IsNaN(f) || math.IsInf(f, 0) {
			t.Fatalf("%s: component %d is not finite: %v", label, i, value)
		}
	}
}

func TestNormalizeRejectsDegenerateVectors(t *testing.T) {
	cases := map[string][]float32{
		"zero": make([]float32, Dimension),
		"nan":  nanVector(),
		"inf":  infVector(),
	}
	for name, vector := range cases {
		if normalize(vector) {
			t.Fatalf("normalize(%s) = true, want false", name)
		}
	}
}

func TestNormalizeAcceptsFiniteVector(t *testing.T) {
	vector := make([]float32, Dimension)
	vector[0] = 3
	vector[1] = 4
	if !normalize(vector) {
		t.Fatal("normalize returned false for finite non-zero vector")
	}
	assertFiniteVector(t, "normalized", vector)
}

func TestStructuralEmbeddingPunctuationAndEmptyAreFinite(t *testing.T) {
	assertFiniteVector(t, "empty", structuralEmbedding())
	assertFiniteVector(t, "empty text", structuralEmbedding(structuralField{text: "", weight: 1}))
	assertFiniteVector(t, "punctuation", structuralEmbedding(structuralField{text: "---", weight: 1}))
}

func TestSearchPunctuationQueryHasFiniteScores(t *testing.T) {
	idx, err := BuildFromIndex(vectorFixture(t), "", BuildOptions{})
	if err != nil {
		t.Fatal(err)
	}
	hits, err := idx.Search(t.Context(), "---", SearchOptions{Top: 5})
	if err != nil {
		t.Fatalf("Search returned error: %v", err)
	}
	for _, hit := range hits {
		s := float64(hit.Score)
		if math.IsNaN(s) || math.IsInf(s, 0) {
			t.Fatalf("Search score for %s is not finite: %v", hit.Name, hit.Score)
		}
	}
	hybrid, err := idx.HybridSearch(t.Context(), "---", HybridSearchOptions{Top: 5})
	if err != nil {
		t.Fatalf("HybridSearch returned error: %v", err)
	}
	for _, hit := range hybrid {
		s := float64(hit.Score)
		if math.IsNaN(s) || math.IsInf(s, 0) {
			t.Fatalf("HybridSearch score for %s is not finite: %v", hit.Name, hit.Score)
		}
	}
}

func nanVector() []float32 {
	vector := make([]float32, Dimension)
	vector[0] = float32(math.NaN())
	return vector
}

func infVector() []float32 {
	vector := make([]float32, Dimension)
	vector[0] = float32(math.Inf(1))
	return vector
}
