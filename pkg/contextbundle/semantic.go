package contextbundle

import (
	"math"
	"strings"

	"m31labs.dev/canopy/pkg/similarity"
	"m31labs.dev/turboquant"
)

const (
	semanticSnippetBytes = 512
	semanticSnippetLines = 12
	semanticQuantBits    = 4
	// Small positive scores can arise from feature hashing and quantization.
	// This noise floor is the only gate on semantic points: a candidate whose
	// quantized cosine does not clear it earns nothing, and one whose
	// structural similarity does clear it earns points even when it shares
	// no exact query term (e.g. a synonym query).
	semanticNoiseFloor = 0.12
)

// Candidate field weights for semantic scoring, expressed as field
// repetitions because similarity.StructuralVector is unweighted: repeating a
// field scales its term and token-n-gram features by the same factor.
// Identity fields (name, receiver, signature, path) outweigh prose/body
// fields (doc comment, body snippet), which are noisier evidence.
const (
	semanticRepeatName      = 3
	semanticRepeatReceiver  = 2
	semanticRepeatSignature = 2
	semanticRepeatPath      = 2
	semanticRepeatDoc       = 1
	semanticRepeatBody      = 1
)

var semanticQuantizer = turboquant.NewIPSRHTWithSeed(similarity.StructuralVectorSize, semanticQuantBits, 1)

func semanticTaskPoints(query, root string, candidates []*candidateItem) []int {
	if strings.TrimSpace(root) == "" {
		return semanticTaskPointsWithCache(query, nil, candidates)
	}
	return semanticTaskPointsWithCache(query, newSourceCache(root), candidates)
}

// semanticTaskPointsWithCache is semanticTaskPoints reading bounded body
// snippets through the shared per-build sourceCache (when supplied), so a
// file already loaded for doc comments or variant construction is not
// re-read for scoring. Body lines are included alongside the doc comment,
// bounded to semanticSnippetLines lines / semanticSnippetBytes bytes, and
// weighted below the identity fields. There is deliberately no exact-term
// gate: similarity that clears the noise floor scores even when the query
// shares no token with the candidate.
func semanticTaskPointsWithCache(query string, cache *sourceCache, candidates []*candidateItem) []int {
	terms := semanticTerms(query)
	if len(terms) == 0 || len(candidates) == 0 {
		return nil
	}
	prepared := semanticQuantizer.PrepareQuery(similarity.StructuralVector(terms))
	quantized := turboquant.AllocIPQuantized(similarity.StructuralVectorSize, semanticQuantBits)
	points := make([]int, len(candidates))
	for i, c := range candidates {
		var fields [][]string
		addField := func(text string, repeats int) {
			fieldTerms := semanticTerms(text)
			for r := 0; r < repeats && len(fieldTerms) > 0; r++ {
				fields = append(fields, fieldTerms)
			}
		}
		addField(c.Name, semanticRepeatName)
		addField(c.Receiver, semanticRepeatReceiver)
		addField(c.Signature, semanticRepeatSignature)
		addField(c.Path, semanticRepeatPath)
		addField(c.DocComment[:min(len(c.DocComment), semanticSnippetBytes)], semanticRepeatDoc)

		if cache != nil && c.Kind != "file" && c.StartLine > 0 {
			if lines, err := cache.lines(c.Path); err == nil {
				addField(semanticBodySnippet(lines, c.StartLine, c.EndLine), semanticRepeatBody)
			}
		}

		vector := similarity.StructuralVector(fields...)
		semanticQuantizer.QuantizeTo(&quantized, vector)
		cosine := float64(semanticQuantizer.InnerProductPrepared(quantized, prepared))
		strength := min(1, max(0, (cosine-semanticNoiseFloor)/(1-semanticNoiseFloor)))
		points[i] = int(math.Round(scoreSemanticMax * strength))
	}
	return points
}

func semanticTerms(text string) []string {
	var terms []string
	forEachTerm(text, func(term string) { terms = append(terms, term) })
	return terms
}

func semanticBodySnippet(lines []string, start, end int) string {
	if start < 1 || start > len(lines) || end < start {
		return ""
	}
	var snippet strings.Builder
	for _, line := range lines[start-1 : min(end, len(lines), start-1+semanticSnippetLines)] {
		remaining := semanticSnippetBytes - snippet.Len()
		if remaining <= 0 {
			break
		}
		snippet.WriteString(line[:min(len(line), remaining)])
		snippet.WriteByte('\n')
	}
	return snippet.String()
}
