package contextbundle

import (
	"math"
	"os"
	"path/filepath"
	"strings"

	"m31labs.dev/canopy/pkg/similarity"
	"m31labs.dev/turboquant"
)

const (
	semanticSnippetBytes = 512
	semanticSnippetLines = 12
	semanticQuantBits    = 4
	// Small positive scores can arise from feature hashing and quantization.
	semanticNoiseFloor = 0.12
)

var semanticQuantizer = turboquant.NewIPSRHTWithSeed(similarity.StructuralVectorSize, semanticQuantBits, 1)

func semanticTaskPoints(query, root string, candidates []*candidateItem) []int {
	terms := semanticTerms(query)
	if len(terms) == 0 || len(candidates) == 0 {
		return nil
	}
	queryTerms := make(map[string]bool, len(terms))
	for _, term := range terms {
		queryTerms[term] = true
	}
	prepared := semanticQuantizer.PrepareQuery(similarity.StructuralVector(terms))
	quantized := turboquant.AllocIPQuantized(similarity.StructuralVectorSize, semanticQuantBits)
	points := make([]int, len(candidates))
	linesByFile := make(map[string][]string)
	for i, c := range candidates {
		snippet := c.DocComment
		if snippet == "" && root != "" && c.Kind != "file" && c.StartLine > 0 {
			path := normalizeRelPath(c.Path)
			lines, loaded := linesByFile[path]
			if !loaded {
				if data, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(path))); err == nil {
					lines = splitSourceLines(data)
				}
				linesByFile[path] = lines
			}
			snippet = semanticBodySnippet(lines, c.StartLine, c.EndLine)
		}

		fields := [][]string{semanticTerms(c.Name), semanticTerms(c.Receiver),
			semanticTerms(c.Signature), semanticTerms(c.Path), semanticTerms(snippet[:min(len(snippet), semanticSnippetBytes)])}
		// Disjoint term sets share no token features. Ignore scores caused solely
		// by hash collisions or quantization error.
		if !sharesSemanticTerm(queryTerms, fields) {
			continue
		}
		vector := similarity.StructuralVector(fields...)
		semanticQuantizer.QuantizeTo(&quantized, vector)
		cosine := float64(semanticQuantizer.InnerProductPrepared(quantized, prepared))
		strength := min(1, max(0, (cosine-semanticNoiseFloor)/(1-semanticNoiseFloor)))
		points[i] = int(math.Round(scoreSemanticMax * strength))
	}
	return points
}

func sharesSemanticTerm(query map[string]bool, fields [][]string) bool {
	for _, terms := range fields {
		for _, term := range terms {
			if query[term] {
				return true
			}
		}
	}
	return false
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
