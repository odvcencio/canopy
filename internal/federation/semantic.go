package federation

import (
	"cmp"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"m31labs.dev/canopy/pkg/model"
	"m31labs.dev/canopy/pkg/similarity"
	"m31labs.dev/canopy/pkg/vectorindex"
)

// FederatedSemanticHit identifies a search hit by repo and repo-relative path.
type FederatedSemanticHit struct {
	RepoName string `json:"repo_name"`
	vectorindex.SearchHit
}

// SearchFederatedSemantic ranks hits from all repositories on the same local
// embedding model, fusing TurboQuant and BM25 ranks via HybridSearch. It
// opens each CTQV companion when present and otherwise builds an in-memory
// index from the structural snapshot and checkout, caching per-repo indexes
// in memory (keyed on companion/index metadata) across repeated queries.
// Load looks for a .canopyvectors or .ctqv file beside each .canopyindex
// export. repoRoots overrides the roots recorded in the exported indexes.
func SearchFederatedSemantic(ctx context.Context, fed *FederatedIndex, repoRoots map[string]string, query string, top int) ([]FederatedSemanticHit, error) {
	query = strings.TrimSpace(query)
	if query == "" {
		return nil, fmt.Errorf("semantic query is required")
	}
	if top < 0 {
		return nil, fmt.Errorf("top must be non-negative")
	}
	if top == 0 {
		top = vectorindex.DefaultTop
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	hits := []FederatedSemanticHit{}
	if fed == nil {
		return hits, nil
	}
	for _, entry := range fed.Indexes {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		idx, err := openSemanticIndex(ctx, entry, repoRoots)
		if err != nil {
			return nil, fmt.Errorf("semantic index for repo %q: %w", entry.RepoName, err)
		}
		repoHits, err := idx.HybridSearch(ctx, query, vectorindex.HybridSearchOptions{Top: top})
		if err != nil {
			return nil, fmt.Errorf("semantic search in repo %q: %w", entry.RepoName, err)
		}
		for _, hit := range repoHits {
			hits = append(hits, FederatedSemanticHit{RepoName: entry.RepoName, SearchHit: hit})
		}
	}
	slices.SortStableFunc(hits, func(a, b FederatedSemanticHit) int {
		return cmp.Or(cmp.Compare(b.Score, a.Score), cmp.Compare(a.RepoName, b.RepoName),
			cmp.Compare(a.File, b.File), cmp.Compare(a.StartLine, b.StartLine), cmp.Compare(a.EndLine, b.EndLine),
			cmp.Compare(a.Kind, b.Kind), cmp.Compare(a.Name, b.Name), cmp.Compare(a.Signature, b.Signature),
			cmp.Compare(a.Language, b.Language))
	})
	return hits[:min(top, len(hits))], ctx.Err()
}

// semanticIndexCacheKey identifies a cached per-repo semantic index. For a
// CTQV companion it is keyed on the repo name, the resolved companion path,
// and that file's size/modification time, so a replaced or corrupt companion
// is reopened rather than served stale. For an index built from a checkout
// it is keyed on the repo name, the absolute checkout root, and a fingerprint
// of the structural index metadata (root, generation time, and per-file
// path/language/size/mtime plus symbol ranges), so a changed snapshot or
// checkout root rebuilds while repeated queries reuse the built index.
type semanticIndexCacheKey struct {
	repo              string
	vectorPath        string
	vectorSize        int64
	vectorModUnixNano int64
	root              string
	fingerprint       [sha256.Size]byte
	built             bool
}

// maxSemanticIndexCacheEntries bounds the in-memory semantic index cache so
// long-lived processes do not grow without limit across repositories.
const maxSemanticIndexCacheEntries = 32

var semanticIndexCache = struct {
	sync.RWMutex
	entries map[semanticIndexCacheKey]*vectorindex.Index
	// order records insertion order for FIFO eviction of the oldest entry.
	order []semanticIndexCacheKey
}{entries: make(map[semanticIndexCacheKey]*vectorindex.Index)}

func clearSemanticIndexCache() {
	semanticIndexCache.Lock()
	defer semanticIndexCache.Unlock()
	semanticIndexCache.entries = make(map[semanticIndexCacheKey]*vectorindex.Index)
	semanticIndexCache.order = nil
}

func cachedSemanticIndex(key semanticIndexCacheKey) (*vectorindex.Index, bool) {
	semanticIndexCache.RLock()
	defer semanticIndexCache.RUnlock()
	idx, ok := semanticIndexCache.entries[key]
	return idx, ok
}

// storeSemanticIndex caches idx under key, returning the canonical cached
// index if a concurrent caller populated the cache first.
func storeSemanticIndex(key semanticIndexCacheKey, idx *vectorindex.Index) *vectorindex.Index {
	semanticIndexCache.Lock()
	defer semanticIndexCache.Unlock()
	if existing, ok := semanticIndexCache.entries[key]; ok {
		return existing
	}
	for len(semanticIndexCache.order) >= maxSemanticIndexCacheEntries {
		oldest := semanticIndexCache.order[0]
		semanticIndexCache.order = semanticIndexCache.order[1:]
		delete(semanticIndexCache.entries, oldest)
	}
	semanticIndexCache.entries[key] = idx
	semanticIndexCache.order = append(semanticIndexCache.order, key)
	return idx
}

// validateVectorIndexPath rejects relative companion paths that escape their
// export directory via parent traversal. Absolute paths are allowed.
func validateVectorIndexPath(path string) error {
	if filepath.IsAbs(path) {
		return nil
	}
	if !filepath.IsLocal(filepath.Clean(path)) {
		return fmt.Errorf("vector index path %q escapes its export directory", path)
	}
	return nil
}

func vectorCandidatePaths(vectorIndexPath string) []string {
	paths := []string{vectorIndexPath}
	if stem, exact := strings.CutSuffix(vectorIndexPath, ".canopyvectors"); exact {
		paths = append(paths, stem+".ctqv")
	}
	return paths
}

func semanticCacheKeyForEntry(entry ExportedEntry, roots map[string]string) (semanticIndexCacheKey, error) {
	key := semanticIndexCacheKey{repo: entry.RepoName}
	if entry.VectorIndexPath != "" {
		if err := validateVectorIndexPath(entry.VectorIndexPath); err != nil {
			return key, err
		}
		for _, path := range vectorCandidatePaths(entry.VectorIndexPath) {
			info, err := os.Stat(path)
			if err != nil {
				continue
			}
			if abs, err := filepath.Abs(path); err == nil {
				path = abs
			}
			key.vectorPath = path
			key.vectorSize = info.Size()
			key.vectorModUnixNano = info.ModTime().UnixNano()
			return key, nil
		}
	}
	root, err := checkoutRoot(entry, roots)
	if err != nil {
		return key, err
	}
	if abs, err := filepath.Abs(root); err == nil {
		root = abs
	}
	key.built = true
	key.root = root
	key.fingerprint = structuralFingerprint(entry.Index)
	return key, nil
}

// structuralFingerprint hashes the structural-index fields that determine a
// built semantic index: identity/root, generation metadata, and per-file
// metadata with symbol ranges.
func structuralFingerprint(idx *model.Index) [sha256.Size]byte {
	var sum [sha256.Size]byte
	if idx == nil {
		return sum
	}
	h := sha256.New()
	_, _ = fmt.Fprintf(h, "%q\x00%q\x00%d\x00%d\x00", idx.Version, idx.Root, idx.GeneratedAt.UnixNano(), len(idx.Files))
	for _, file := range idx.Files {
		_, _ = fmt.Fprintf(h, "%q\x00%q\x00%d\x00%d\x00%d\x00", file.Path, file.Language, file.SizeBytes, file.ModTimeUnixNano, len(file.Symbols))
		for _, symbol := range file.Symbols {
			_, _ = fmt.Fprintf(h, "%q\x00%q\x00%q\x00%q\x00%q\x00%d\x00%d\x00",
				symbol.File, symbol.Kind, symbol.Name, symbol.Signature, symbol.Receiver, symbol.StartLine, symbol.EndLine)
		}
	}
	copy(sum[:], h.Sum(nil))
	return sum
}

func openSemanticIndex(ctx context.Context, entry ExportedEntry, roots map[string]string) (*vectorindex.Index, error) {
	key, err := semanticCacheKeyForEntry(entry, roots)
	if err != nil {
		return nil, err
	}
	if idx, ok := cachedSemanticIndex(key); ok {
		return idx, nil
	}
	idx, err := openSemanticIndexUncached(ctx, entry, roots)
	if err != nil {
		return nil, err
	}
	return storeSemanticIndex(key, idx), nil
}

func openSemanticIndexUncached(ctx context.Context, entry ExportedEntry, roots map[string]string) (*vectorindex.Index, error) {
	if entry.VectorIndexPath != "" {
		if err := validateVectorIndexPath(entry.VectorIndexPath); err != nil {
			return nil, err
		}
		for _, path := range vectorCandidatePaths(entry.VectorIndexPath) {
			idx, err := vectorindex.Open(path)
			if !errors.Is(err, os.ErrNotExist) {
				return idx, err
			}
		}
	}
	root, err := checkoutRoot(entry, roots)
	if err != nil {
		return nil, err
	}
	return vectorindex.BuildFromIndex(entry.Index, root, vectorindex.BuildOptions{Context: ctx})
}

// FederatedClone is a similar pair from two distinct repositories.
// A and B retain repo-relative file paths.
type FederatedClone struct {
	RepoA string `json:"repo_a"`
	RepoB string `json:"repo_b"`
	similarity.Pair
}

// FindFederatedClones compares function bodies across repositories using
// TurboQuant. A zero limit returns all matches from the similarity shortlist.
// repoRoots overrides the roots recorded in the exported indexes.
func FindFederatedClones(fed *FederatedIndex, repoRoots map[string]string, threshold float64, limit int) ([]FederatedClone, error) {
	if math.IsNaN(threshold) || math.IsInf(threshold, 0) {
		return nil, fmt.Errorf("threshold must be finite")
	}
	if limit < 0 {
		return nil, fmt.Errorf("limit must be non-negative")
	}
	clones := []FederatedClone{}
	if fed == nil || len(fed.Indexes) < 2 {
		return clones, nil
	}
	entries := slices.Clone(fed.Indexes)
	slices.SortStableFunc(entries, func(a, b ExportedEntry) int { return cmp.Compare(a.RepoName, b.RepoName) })
	sources := make([]cloneSource, len(entries))
	for i, entry := range entries {
		source, err := loadCloneSource(entry, repoRoots)
		if err != nil {
			return nil, fmt.Errorf("clone source for repo %q: %w", entry.RepoName, err)
		}
		sources[i] = source
	}
	for i, a := range sources {
		for _, b := range sources[i+1:] {
			if a.repo == b.repo {
				continue
			}
			pairs, err := similarity.CompareWithMode(&a.index, &b.index, "", "", threshold, limit, 0, similarity.ModeTurboQuant)
			if err != nil {
				return nil, fmt.Errorf("compare repos %q and %q: %w", a.repo, b.repo, err)
			}
			for _, pair := range pairs {
				pair.A.File = a.relativeFiles[pair.A.File]
				pair.B.File = b.relativeFiles[pair.B.File]
				clones = append(clones, FederatedClone{RepoA: a.repo, RepoB: b.repo, Pair: pair})
			}
		}
	}
	slices.SortStableFunc(clones, func(a, b FederatedClone) int {
		return cmp.Or(cmp.Compare(b.Score, a.Score), cmp.Compare(a.RepoA, b.RepoA), cmp.Compare(a.RepoB, b.RepoB),
			cmp.Compare(a.A.File, b.A.File), cmp.Compare(a.A.StartLine, b.A.StartLine), cmp.Compare(a.A.EndLine, b.A.EndLine), cmp.Compare(a.A.Name, b.A.Name),
			cmp.Compare(a.B.File, b.B.File), cmp.Compare(a.B.StartLine, b.B.StartLine), cmp.Compare(a.B.EndLine, b.B.EndLine), cmp.Compare(a.B.Name, b.B.Name))
	})
	if limit > 0 {
		clones = clones[:min(limit, len(clones))]
	}
	return clones, nil
}

func checkoutRoot(entry ExportedEntry, roots map[string]string) (string, error) {
	if entry.Index == nil {
		return "", fmt.Errorf("structural index is missing")
	}
	if root := roots[entry.RepoName]; root != "" {
		return root, nil
	}
	if entry.Index.Root == "" {
		return "", fmt.Errorf("checkout root is required")
	}
	return entry.Index.Root, nil
}

type cloneSource struct {
	repo          string
	index         model.Index
	relativeFiles map[string]string
}

func loadCloneSource(entry ExportedEntry, roots map[string]string) (cloneSource, error) {
	root, err := checkoutRoot(entry, roots)
	if err != nil {
		return cloneSource{}, err
	}
	root, err = filepath.Abs(root)
	if err != nil {
		return cloneSource{}, err
	}
	if info, err := os.Stat(root); err != nil {
		return cloneSource{}, err
	} else if !info.IsDir() {
		return cloneSource{}, fmt.Errorf("checkout root %q is not a directory", root)
	}
	source := cloneSource{
		repo: entry.RepoName, index: *entry.Index,
		relativeFiles: make(map[string]string, len(entry.Index.Files)),
	}
	source.index.Files = slices.Clone(entry.Index.Files)
	for i := range source.index.Files {
		file := &source.index.Files[i]
		path := filepath.Clean(filepath.FromSlash(file.Path))
		if !filepath.IsLocal(path) || path == "." {
			return cloneSource{}, fmt.Errorf("expected a repo-relative source file, got %q", file.Path)
		}
		// Similarity uses the file path to identify symbols from the same body.
		// Absolute paths distinguish the same relative path in two checkouts.
		file.Path = filepath.Join(root, path)
		source.relativeFiles[file.Path] = filepath.ToSlash(path)
	}
	return source, nil
}
