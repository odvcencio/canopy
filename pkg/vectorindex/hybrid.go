package vectorindex

import (
	"cmp"
	"context"
	"math"
	"slices"
	"strings"
	"unicode"
)

// HybridSearchOptions uses the same result limit, filters, and embedding
// options as SearchOptions.
type HybridSearchOptions SearchOptions

const (
	rrfK           = 60
	hybridMinRanks = 64
	exactNameBoost = 2.0 / (rrfK + 1)
)

type posting struct {
	row       int
	frequency int
}

type lexicalIndex struct {
	terms   map[string][]posting
	names   map[string][]int
	lengths []int
	mean    float64
}

func (idx *indexData) buildLexicalIndex() {
	lexical := lexicalIndex{
		terms: make(map[string][]posting), names: make(map[string][]int),
		lengths: make([]int, len(idx.entries)),
	}
	counts := make(map[string]int)
	total := 0
	for row, hit := range idx.entries {
		words := identifierWords(boundedText(hit.Name + " " + hit.File + " " + hit.Kind + " " + hit.Signature))
		lexical.lengths[row] = len(words)
		total += len(words)
		name := strings.ToLower(hit.Name)
		lexical.names[name] = append(lexical.names[name], row)
		for _, word := range words {
			counts[word]++
		}
		for word, count := range counts {
			lexical.terms[word] = append(lexical.terms[word], posting{row, count})
		}
		clear(counts)
	}
	lexical.mean = max(1, float64(total)/float64(len(idx.entries)))
	idx.lexical = lexical
}

type rankedRow struct {
	row   int
	score float64
}

func (idx *indexData) sortRanks(scores map[int]float64) []rankedRow {
	ranked := make([]rankedRow, 0, len(scores))
	for row, score := range scores {
		ranked = append(ranked, rankedRow{row, score})
	}
	slices.SortFunc(ranked, func(a, b rankedRow) int {
		return cmp.Or(cmp.Compare(b.score, a.score), compareHits(idx.entries[a.row], idx.entries[b.row]), cmp.Compare(a.row, b.row))
	})
	return ranked
}

// HybridSearch fuses TurboQuant ranks and BM25 ranks over symbol metadata.
// Exact identifier tokens in the query also boost matching symbol names.
func (idx *Index) HybridSearch(ctx context.Context, query string, opts HybridSearchOptions) ([]SearchHit, error) {
	data := idx.snapshot()
	query, top, err := searchInputs(ctx, query, opts.Top, len(data.entries))
	if err != nil {
		return nil, err
	}
	if top == 0 {
		return []SearchHit{}, nil
	}
	depth := min(len(data.entries), max(top, hybridMinRanks))
	filter := data.searchFilter(ctx, SearchOptions(opts))
	semantic, err := data.rankSemantic(ctx, query, SearchOptions(opts), depth, filter)
	if err != nil {
		return nil, err
	}
	data.lexicalOnce.Do(data.buildLexicalIndex)
	lexical := data.rankLexical(query, filter)
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	fused := make(map[int]float64, len(semantic)+min(depth, len(lexical)))
	for rank, hit := range semantic {
		fused[hit.Index] = 1 / float64(rrfK+rank+1)
	}
	for rank, hit := range lexical[:min(depth, len(lexical))] {
		fused[hit.row] += 1 / float64(rrfK+rank+1)
	}
	for _, name := range uniqueWords(strings.FieldsFunc(strings.ToLower(query), func(r rune) bool {
		return r != '_' && r != '$' && !unicode.IsLetter(r) && !unicode.IsDigit(r) && !unicode.IsMark(r)
	})) {
		for _, row := range data.lexical.names[name] {
			if filter(row) {
				fused[row] += exactNameBoost
			}
		}
	}
	ranked := data.sortRanks(fused)
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	hits := make([]SearchHit, min(top, len(ranked)))
	for i := range hits {
		hits[i] = data.entries[ranked[i].row]
		hits[i].Score = float32(ranked[i].score)
	}
	return hits, nil
}

func (idx *indexData) rankLexical(query string, accept func(int) bool) []rankedRow {
	const k1, b = 1.2, 0.75
	lexical := &idx.lexical
	scores := make(map[int]float64)
	for _, word := range uniqueWords(identifierWords(query)) {
		postings := lexical.terms[word]
		df := float64(len(postings))
		idf := math.Log1p((float64(len(idx.entries)) - df + 0.5) / (df + 0.5))
		for _, post := range postings {
			if accept(post.row) {
				tf := float64(post.frequency)
				length := float64(lexical.lengths[post.row]) / lexical.mean
				scores[post.row] += idf * tf * (k1 + 1) / (tf + k1*(1-b+b*length))
			}
		}
	}
	return idx.sortRanks(scores)
}

func uniqueWords(words []string) []string {
	seen := make(map[string]bool, len(words))
	result := words[:0]
	for _, word := range words {
		if !seen[word] {
			seen[word] = true
			result = append(result, word)
		}
	}
	return result
}
