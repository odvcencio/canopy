// Package vectorindex builds and searches compact semantic indexes of Canopy
// symbols and source chunks.
package vectorindex

import (
	"cmp"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"m31labs.dev/canopy/pkg/model"
	"m31labs.dev/turboquant"
)

const (
	DefaultTop    = 10
	quantizerSeed = 0x43545156
	maxEntries    = 500_000
	maxSourceSize = 8 << 20
	chunkLines    = 80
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

// Index is immutable after BuildFromIndex or Open and can serve concurrent searches.
type Index struct {
	q          *turboquant.MatryoshkaIPQuantizer
	entries    []SearchHit
	structural vectors
	remote     vectors
	provider   [sha256.Size]byte
	embedder   *HTTPEmbedder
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
	return text[:min(len(text), maxEmbeddingInput)]
}

// BuildFromIndex embeds symbol ranges, file headers, and chunks from files
// without symbols. An empty root uses the structural snapshot's root. Missing
// source files retain searchable symbol metadata.
func BuildFromIndex(idx *model.Index, root string, opts BuildOptions) (*Index, error) {
	if idx == nil {
		return nil, fmt.Errorf("structural index is nil")
	}
	ctx := opts.Context
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if root == "" {
		root = idx.Root
	}
	if root == "" {
		root = "."
	}
	source, err := os.OpenRoot(root)
	if err != nil {
		return nil, fmt.Errorf("open semantic source root: %w", err)
	}
	defer source.Close()

	q := newQuantizer()
	result := &Index{q: q, structural: vectors{corpus: q.NewCorpus(nil)}}
	buffer := q.AllocQuantized()
	remoteInput := make([]string, 0, embeddingBatch)
	if opts.Embedder != nil {
		result.embedder = opts.Embedder
		result.provider = opts.Embedder.identity
		result.remote.corpus = q.NewCorpus(nil)
	}
	// A failed batch discards the remote corpus and leaves local search usable.
	flushRemote := func() error {
		if len(remoteInput) == 0 {
			return nil
		}
		embedded, err := result.embedder.embed(ctx, remoteInput)
		if err != nil {
			result.embedder = nil
			result.remote = vectors{}
			result.provider = [sha256.Size]byte{}
		}
		for _, vector := range embedded {
			result.remote.append(q, &buffer, vector)
		}
		clear(remoteInput)
		remoteInput = remoteInput[:0]
		return ctx.Err()
	}

	files := slices.Clone(idx.Files)
	slices.SortStableFunc(files, func(a, b model.FileSummary) int { return cmp.Compare(a.Path, b.Path) })
	for _, file := range files {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		docs, err := sourceDocuments(source, file)
		if err != nil {
			return nil, fmt.Errorf("index semantic source %q: %w", file.Path, err)
		}
		if len(docs) > maxEntries-len(result.entries) {
			return nil, fmt.Errorf("semantic index exceeds %d entries", maxEntries)
		}
		for _, doc := range docs {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			result.entries = append(result.entries, doc.hit)
			result.structural.append(q, &buffer, doc.structuralVector())
			if result.embedder != nil {
				remoteInput = append(remoteInput, doc.embeddingInput())
				if len(remoteInput) == embeddingBatch {
					if err := flushRemote(); err != nil {
						return nil, err
					}
				}
			}
		}
	}
	if err := flushRemote(); err != nil {
		return nil, err
	}
	return result, ctx.Err()
}

func sourceDocuments(root *os.Root, file model.FileSummary) ([]document, error) {
	name := filepath.FromSlash(file.Path)
	if !filepath.IsLocal(name) || name == "." {
		return nil, fmt.Errorf("expected a workspace-relative file path")
	}
	source, err := readSource(root, name)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	lines := strings.Split(strings.TrimSuffix(source, "\n"), "\n")
	metadata := SearchHit{File: filepath.ToSlash(filepath.Clean(name)), Language: file.Language}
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
				prefix.WriteString(line[:min(len(line), remaining-1)])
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
		return chunks, nil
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
	if end := min(docs[0].hit.StartLine-1, len(lines)); end > 0 && source != "" {
		docs = slices.Insert(docs, 0, makeChunk("file_header", 1, end))
	}
	return docs, nil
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
	query = strings.TrimSpace(query)
	if query == "" {
		return nil, fmt.Errorf("semantic query is required")
	}
	if opts.Top < 0 {
		return nil, fmt.Errorf("top must be positive")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if len(idx.entries) == 0 {
		return []SearchHit{}, nil
	}
	top := opts.Top
	if top == 0 {
		top = DefaultTop
	}
	top = min(top, len(idx.entries))
	path := filepath.ToSlash(filepath.Clean(filepath.FromSlash(opts.Path)))
	accept := func(i int) bool {
		hit := idx.entries[i]
		return ctx.Err() == nil &&
			(opts.Language == "" || strings.EqualFold(hit.Language, opts.Language)) &&
			(opts.Kind == "" || hit.Kind == opts.Kind) &&
			(path == "." || hit.File == path || strings.HasPrefix(hit.File, path+"/"))
	}

	query = boundedText(query)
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

	hits := make([]SearchHit, min(top, len(ranked)))
	for i := range hits {
		hits[i] = idx.entries[ranked[i].Index]
		hits[i].Score = ranked[i].Score
	}
	return hits, nil
}
