// Package vectorindex builds and searches compact semantic indexes of Canopy
// symbols and source chunks.
package vectorindex

import (
	"cmp"
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"unicode/utf8"

	"m31labs.dev/canopy/pkg/model"
	"m31labs.dev/turboquant"
)

const (
	DefaultTop    = 10
	quantizerSeed = 0x43545156
	maxEntries    = 500_000
	maxSourceSize = 8 << 20
	chunkLines    = 80
	// minGapLines is the smallest inter-symbol gap (in lines) worth indexing
	// as its own chunk. Shorter gaps are ordinary spacing between symbols.
	minGapLines = 20
)

type BuildOptions struct {
	Context  context.Context
	Embedder *HTTPEmbedder
}

type SearchOptions struct {
	Top      int
	Language string
	Path     string // Workspace-relative file or directory.
	Kind     string
	FastScan bool
	Embedder *HTTPEmbedder // Reconnect a saved index to its embedding provider.
}

type SearchHit struct {
	File      string  `json:"file"`
	Language  string  `json:"language"`
	Kind      string  `json:"kind"`
	Name      string  `json:"name"`
	Signature string  `json:"signature,omitempty"`
	StartLine int     `json:"start_line"`
	EndLine   int     `json:"end_line"`
	Score     float32 `json:"score"`
}

type vectors struct {
	packed []byte
	corpus *turboquant.MatryoshkaCorpus
}

func (v *vectors) append(q *turboquant.MatryoshkaIPQuantizer, buffer *turboquant.MatryoshkaIPQuantized, vector []float32) {
	q.QuantizeTo(buffer, vector)
	v.corpus.Append(*buffer)
	start := len(v.packed)
	v.packed = slices.Grow(v.packed, q.EncodedSize())[:start+q.EncodedSize()]
	q.EncodeTo(v.packed[start:], *buffer)
}

// Index serves concurrent searches and serializes file updates.
type Index struct {
	mu sync.RWMutex
	*indexData
	cachePath string
}

type indexData struct {
	q          *turboquant.MatryoshkaIPQuantizer
	entries    []SearchHit
	structural vectors
	remote     vectors
	provider   [sha256.Size]byte
	embedder   *HTTPEmbedder
	fileHashes map[string][sha256.Size]byte

	lexicalOnce sync.Once
	lexical     lexicalIndex
}

func (idx *Index) snapshot() *indexData {
	idx.mu.RLock()
	defer idx.mu.RUnlock()
	if idx.indexData == nil {
		return &indexData{}
	}
	return idx.indexData
}

func newQuantizer() *turboquant.MatryoshkaIPQuantizer {
	return turboquant.NewMatryoshkaIPWithSeed(turboquant.MatryoshkaSpec{
		BandDims: []int{64, 64, 128, 128},
		BandBits: []int{4, 4, 3, 3},
	}, quantizerSeed)
}

type document struct {
	hit  SearchHit
	body string
}

func (d document) structuralVector() []float32 {
	return structuralEmbedding(
		structuralField{d.hit.Name, 5},
		structuralField{d.hit.Signature, 2},
		structuralField{d.hit.Kind, 0.5},
		structuralField{d.hit.File, 1.5},
		structuralField{d.hit.Language, 0.5},
		structuralField{d.body, 0.6},
	)
}

func (d document) embeddingInput() string {
	return boundedText(strings.Join([]string{
		d.hit.Language, d.hit.File, d.hit.Kind, d.hit.Name, d.hit.Signature, d.body,
	}, "\n"))
}

func boundedText(text string) string {
	return truncateUTF8(text, maxEmbeddingInput)
}

// truncateUTF8 slices text to at most maxBytes bytes without splitting a
// multi-byte UTF-8 sequence. A trailing incomplete rune is dropped.
func truncateUTF8(text string, maxBytes int) string {
	if maxBytes <= 0 {
		return ""
	}
	if len(text) <= maxBytes {
		return text
	}
	text = text[:maxBytes]
	for len(text) > 0 {
		r, size := utf8.DecodeLastRuneInString(text)
		if r != utf8.RuneError || size != 1 {
			break
		}
		text = text[:len(text)-1]
	}
	return text
}

// BuildFromIndex embeds symbol ranges, file headers, inter-symbol gap
// chunks, and chunks from files without symbols. An empty root uses the
// structural snapshot's root. Missing source files retain searchable symbol
// metadata.
func BuildFromIndex(idx *model.Index, root string, opts BuildOptions) (*Index, error) {
	return LoadOrBuild(idx, root, "", opts)
}

type indexBuilder struct {
	ctx         context.Context
	result      *indexData
	buffer      turboquant.MatryoshkaIPQuantized
	remoteInput []string
}

func newIndexBuilder(ctx context.Context, q *turboquant.MatryoshkaIPQuantizer, embedder *HTTPEmbedder) *indexBuilder {
	if q == nil {
		q = newQuantizer()
	}
	result := &indexData{q: q, structural: vectors{corpus: q.NewCorpus(nil)}, embedder: embedder}
	if embedder != nil {
		result.provider = embedder.identity
		result.remote.corpus = q.NewCorpus(nil)
	}
	return &indexBuilder{ctx: ctx, result: result, buffer: q.AllocQuantized()}
}

// A failed batch discards the remote corpus and leaves local search usable.
func (b *indexBuilder) flushRemote() error {
	if len(b.remoteInput) != 0 {
		embedded, err := b.result.embedder.embed(b.ctx, b.remoteInput)
		if err != nil {
			b.result.embedder = nil
			b.result.remote = vectors{}
			b.result.provider = [sha256.Size]byte{}
		}
		for _, vector := range embedded {
			b.result.remote.append(b.result.q, &b.buffer, vector)
		}
		clear(b.remoteInput)
		b.remoteInput = b.remoteInput[:0]
	}
	return b.ctx.Err()
}

func (b *indexBuilder) add(docs []document) error {
	if len(docs) > maxEntries-len(b.result.entries) {
		return fmt.Errorf("semantic index exceeds %d entries", maxEntries)
	}
	for _, doc := range docs {
		if err := b.ctx.Err(); err != nil {
			return err
		}
		b.result.entries = append(b.result.entries, doc.hit)
		b.result.structural.append(b.result.q, &b.buffer, doc.structuralVector())
		if b.result.embedder != nil {
			b.remoteInput = append(b.remoteInput, doc.embeddingInput())
			if len(b.remoteInput) == embeddingBatch {
				if err := b.flushRemote(); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

func sourceDocuments(source string, file model.FileSummary) []document {
	lines := strings.Split(strings.TrimSuffix(source, "\n"), "\n")
	metadata := SearchHit{File: file.Path, Language: file.Language}
	makeDocument := func(hit SearchHit) document {
		body := ""
		if source != "" && hit.StartLine <= len(lines) {
			const maxBodyLines = 256
			end := min(hit.EndLine, len(lines), hit.StartLine+maxBodyLines-1)
			var prefix strings.Builder
			for _, line := range lines[hit.StartLine-1 : end] {
				remaining := maxEmbeddingInput - prefix.Len()
				if remaining == 0 {
					break
				}
				prefix.WriteString(truncateUTF8(line, remaining-1))
				prefix.WriteByte('\n')
			}
			body = prefix.String()
		}
		return document{hit: hit, body: body}
	}
	makeChunk := func(kind string, start, end int) document {
		hit := metadata
		hit.Kind, hit.Name = kind, filepath.Base(file.Path)
		hit.StartLine, hit.EndLine = start, end
		return makeDocument(hit)
	}

	if len(file.Symbols) == 0 {
		chunks := make([]document, 0, (len(lines)-1)/chunkLines+1)
		for start := 1; start <= len(lines); start += chunkLines {
			chunks = append(chunks, makeChunk("file", start, min(start+chunkLines-1, len(lines))))
		}
		return chunks
	}

	docs := make([]document, 0, len(file.Symbols)+1)
	for _, symbol := range file.Symbols {
		hit := metadata
		hit.Name, hit.Kind, hit.Signature = symbol.Name, symbol.Kind, symbol.Signature
		hit.StartLine = max(1, symbol.StartLine)
		hit.EndLine = max(hit.StartLine, symbol.EndLine)
		docs = append(docs, makeDocument(hit))
	}
	slices.SortStableFunc(docs, func(a, b document) int { return compareHits(a.hit, b.hit) })
	if source != "" {
		// Index large gaps between and after symbols so top-level code,
		// trailing tables, and other non-symbol regions are searchable.
		// The cursor tracks the furthest symbol end so far, which keeps
		// nested or overlapping symbols from producing spurious gaps.
		appendGap := func(start, end int) {
			start = max(start, 1)
			end = min(end, len(lines))
			if end-start+1 < minGapLines {
				return
			}
			for chunkStart := start; chunkStart <= end; chunkStart += chunkLines {
				chunkEnd := min(chunkStart+chunkLines-1, end)
				nonBlank := false
				for _, line := range lines[chunkStart-1 : chunkEnd] {
					if strings.TrimSpace(line) != "" {
						nonBlank = true
						break
					}
				}
				if !nonBlank {
					continue
				}
				docs = append(docs, makeChunk("file_gap", chunkStart, chunkEnd))
			}
		}
		symbolCount := len(docs)
		cursor := 0
		for i := 0; i < symbolCount; i++ {
			if i > 0 {
				appendGap(cursor+1, docs[i].hit.StartLine-1)
			}
			cursor = max(cursor, docs[i].hit.EndLine)
		}
		appendGap(cursor+1, len(lines))
		slices.SortStableFunc(docs, func(a, b document) int { return compareHits(a.hit, b.hit) })
	}
	if end := min(docs[0].hit.StartLine-1, len(lines)); end > 0 && source != "" {
		docs = slices.Insert(docs, 0, makeChunk("file_header", 1, end))
	}
	return docs
}

func readSource(root *os.Root, name string) (string, error) {
	info, err := root.Stat(name)
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() {
		return "", fmt.Errorf("source is not a regular file")
	}
	file, err := root.Open(name)
	if err != nil {
		return "", err
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, maxSourceSize))
	return string(data), err
}

func compareHits(a, b SearchHit) int {
	return cmp.Or(cmp.Compare(a.File, b.File), cmp.Compare(a.StartLine, b.StartLine),
		cmp.Compare(a.EndLine, b.EndLine), cmp.Compare(a.Kind, b.Kind),
		cmp.Compare(a.Name, b.Name), cmp.Compare(a.Signature, b.Signature),
		cmp.Compare(a.Language, b.Language))
}

// Search ranks matching records by estimated inner product. The default mode
// refines the FastScan shortlist with float32 Matryoshka scoring. FastScan
// mode returns the approximate scores directly.
func (idx *Index) Search(ctx context.Context, query string, opts SearchOptions) ([]SearchHit, error) {
	data := idx.snapshot()
	query, top, err := searchInputs(ctx, query, opts.Top, len(data.entries))
	if err != nil {
		return nil, err
	}
	ranked, err := data.rankSemantic(ctx, query, opts, top, data.searchFilter(ctx, opts))
	if err != nil {
		return nil, err
	}
	hits := make([]SearchHit, len(ranked))
	for i, row := range ranked {
		hits[i] = data.entries[row.Index]
		hits[i].Score = row.Score
	}
	return hits, nil
}

func searchInputs(ctx context.Context, query string, top, count int) (string, int, error) {
	query = strings.TrimSpace(query)
	if query == "" {
		return "", 0, fmt.Errorf("semantic query is required")
	}
	if top < 0 {
		return "", 0, fmt.Errorf("top must be positive")
	}
	if err := ctx.Err(); err != nil {
		return "", 0, err
	}
	if top == 0 {
		top = DefaultTop
	}
	return boundedText(query), min(top, count), nil
}

func (idx *indexData) searchFilter(ctx context.Context, opts SearchOptions) func(int) bool {
	path := filepath.ToSlash(filepath.Clean(filepath.FromSlash(opts.Path)))
	return func(i int) bool {
		hit := idx.entries[i]
		return ctx.Err() == nil &&
			(opts.Language == "" || strings.EqualFold(hit.Language, opts.Language)) &&
			(opts.Kind == "" || hit.Kind == opts.Kind) &&
			(path == "." || hit.File == path || strings.HasPrefix(hit.File, path+"/"))
	}
}

func (idx *indexData) rankSemantic(ctx context.Context, query string, opts SearchOptions, top int, accept func(int) bool) ([]turboquant.FastScanHit, error) {
	if top == 0 {
		return nil, nil
	}
	vec := structuralEmbedding(structuralField{query, 1})
	corpus := idx.structural.corpus
	embedder := opts.Embedder
	if embedder == nil {
		embedder = idx.embedder
	}
	if idx.remote.corpus != nil && embedder != nil && idx.provider == embedder.identity {
		embedded, err := embedder.embed(ctx, []string{query})
		if err == nil {
			vec, corpus = embedded[0], idx.remote.corpus
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	prepared := idx.q.PrepareQuery(vec)
	limit := top
	if !opts.FastScan {
		// Hashed features cover all bands, so shortlist on the full vector.
		limit = min(len(idx.entries), max(64, top*8))
	}
	ranked := corpus.ShortlistPrefixFiltered(prepared, idx.q.NumBands(), limit, accept)
	if !opts.FastScan {
		// Refine the whole shortlist so ties use corpus order at the cutoff.
		ranked = corpus.ExpandTopK(ranked, prepared, len(ranked))
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	return ranked[:min(top, len(ranked))], nil
}
