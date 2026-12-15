package similarity

import (
	"math"
	"math/bits"
	"regexp"

	"m31labs.dev/turboquant"
)

// StructuralVectorSize is the dimension of Canopy's structural embeddings.
const StructuralVectorSize = 384

const defaultNeighbors = 64

var (
	codeToken           = regexp.MustCompile(`[\pL_][\pL\pN_]*|\pN+|[^\s]`)
	structuralQuantizer = turboquant.NewIPSRHTWithSeed(StructuralVectorSize, 4, 1)
)

// StructuralVector hashes tokens and their local order into a deterministic,
// L2-normalized vector. Each field starts a new sequence of token n-grams.
// Empty input produces a zero vector.
func StructuralVector(fields ...[]string) []float32 {
	vector := make([]float32, StructuralVectorSize)
	add := func(hash uint64, weight float32) {
		if hash>>63 != 0 {
			weight = -weight
		}
		vector[(hash>>1)%StructuralVectorSize] += weight
	}
	for _, tokens := range fields {
		var previous, older uint64
		for i, token := range tokens {
			current := tokenHash(token)
			add(current, 1)
			if i > 0 {
				add(bits.RotateLeft64(previous, 17)^current, 0.75)
			}
			if i > 1 {
				add(bits.RotateLeft64(older, 33)^bits.RotateLeft64(previous, 17)^current, 0.5)
			}
			older, previous = previous, current
		}
	}

	var squaredNorm float64
	for _, value := range vector {
		squaredNorm += float64(value) * float64(value)
	}
	if squaredNorm > 0 {
		inverseNorm := float32(1 / math.Sqrt(squaredNorm))
		for i := range vector {
			vector[i] *= inverseNorm
		}
	}
	return vector
}

func tokenHash(token string) uint64 {
	// FNV-1a with a final mix so short, similar tokens use both signs.
	const prime uint64 = 1099511628211
	hash := uint64(14695981039346656037)
	for i := 0; i < len(token); i++ {
		hash = (hash ^ uint64(token[i])) * prime
	}
	hash ^= hash >> 33
	hash *= 0xff51afd7ed558ccd
	return hash ^ (hash >> 33)
}

func functionVector(print FunctionPrint) []float32 {
	return StructuralVector(codeToken.FindAllString(print.normalizedBody, -1),
		codeToken.FindAllString(NormalizeBody(print.signature), -1))
}

func cosine(a, b []float32) float64 {
	var dot float64
	for i, x := range a {
		dot += float64(x) * float64(b[i])
	}
	return min(1, max(0, dot))
}

func turboQuantPairs(a, b []FunctionPrint, threshold float64, top int, mode string) []Pair {
	if len(a) == 0 || len(b) == 0 {
		return nil
	}

	var pairs []Pair
	hybrid := mode == ModeHybrid
	if hybrid {
		pairs = exactPairs(a, b)
	}
	corpusVectors := make([][]float32, len(b))
	quantized := make([]turboquant.IPQuantized, len(b))
	// Precompute B-side n-grams once in hybrid mode instead of recomputing
	// them for every hit of every query.
	var corpusGrams []map[string]bool
	if hybrid {
		corpusGrams = make([]map[string]bool, len(b))
	}
	for i, print := range b {
		corpusVectors[i] = functionVector(print)
		quantized[i] = structuralQuantizer.Quantize(corpusVectors[i])
		if hybrid {
			corpusGrams[i] = Ngrams(print.normalizedBody, 3)
		}
	}
	corpus := structuralQuantizer.NewFastScanCorpus(quantized)
	query := structuralQuantizer.AllocFastScanQuery()
	neighbors := min(len(b), max(defaultNeighbors, top))
	for _, ap := range a {
		vector := functionVector(ap)
		structuralQuantizer.PrepareFastScanQueryTo(&query, vector)
		hits := corpus.TopKFiltered(query, neighbors, func(i int) bool {
			return comparable(ap, b[i]) && (!hybrid || ap.BodyHash != b[i].BodyHash)
		})
		var aGrams map[string]bool
		if hybrid && len(hits) > 0 {
			aGrams = Ngrams(ap.normalizedBody, 3)
		}
		for _, hit := range hits {
			bp := b[hit.Index]
			score := cosine(vector, corpusVectors[hit.Index])
			if hybrid {
				score = 0.75*score + 0.25*Jaccard(aGrams, corpusGrams[hit.Index])
			}
			if score >= threshold {
				pairs = append(pairs, Pair{A: ap, B: bp, Score: score, Method: mode})
			}
		}
	}
	return pairs
}
