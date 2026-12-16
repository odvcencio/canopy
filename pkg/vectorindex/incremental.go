package vectorindex

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"m31labs.dev/canopy/pkg/model"
)

// DefaultVectorCachePath returns the CTQV companion to a structural cache.
func DefaultVectorCachePath(indexCachePath string) string {
	if indexCachePath == "" {
		return ""
	}
	if strings.HasSuffix(indexCachePath, ".canopyvectors") {
		return indexCachePath
	}
	ext := filepath.Ext(indexCachePath)
	return strings.TrimSuffix(indexCachePath, ext) + ".canopyvectors"
}

// LoadOrBuild reuses packed vectors for files whose source and symbol metadata
// match the cache. Missing, outdated, or corrupt caches are replaced atomically.
// An empty vecCachePath builds an index in memory.
func LoadOrBuild(idx *model.Index, root, vecCachePath string, opts BuildOptions) (*Index, error) {
	if idx == nil {
		return nil, fmt.Errorf("structural index is nil")
	}
	ctx := buildContext(opts)
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if root == "" {
		root = idx.Root
	}
	source, err := openSourceRoot(root)
	if err != nil {
		return nil, err
	}
	defer source.Close()

	var base *indexData
	if vecCachePath != "" {
		vecCachePath, err = filepath.Abs(vecCachePath)
		if err != nil {
			return nil, err
		}
		if cached, err := Open(vecCachePath); err == nil && cached.fileHashes != nil && cached.provider == providerID(opts.Embedder) {
			base = cached.indexData
		}
	}
	data, err := refreshFiles(ctx, source, idx.Files, base, opts.Embedder)
	if err != nil {
		return nil, err
	}
	result := &Index{indexData: data, cachePath: vecCachePath}
	if vecCachePath != "" && data != base {
		if err := data.save(vecCachePath); err != nil {
			return nil, fmt.Errorf("save semantic index: %w", err)
		}
	}
	return result, nil
}

func refreshFiles(ctx context.Context, source *os.Root, files []model.FileSummary, base *indexData, embedder *HTTPEmbedder) (*indexData, error) {
	files = slices.Clone(files)
	for i := range files {
		path, err := normalizedFilePath(files[i].Path)
		if err != nil {
			return nil, err
		}
		files[i].Path = path
	}
	slices.SortFunc(files, func(a, b model.FileSummary) int { return cmp.Compare(a.Path, b.Path) })
	hashes := make(map[string][sha256.Size]byte, len(files))
	var builder *indexBuilder
	for _, file := range files {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if _, ok := hashes[file.Path]; ok {
			return nil, fmt.Errorf("duplicate semantic source %q", file.Path)
		}
		body, hash, err := readFileState(source, file)
		if err != nil {
			return nil, err
		}
		hashes[file.Path] = hash
		if base != nil && sameFileHash(base.fileHashes, file.Path, hash) {
			continue
		}
		if builder == nil {
			if base != nil {
				builder = newIndexBuilder(ctx, base.q, embedder)
			} else {
				builder = newIndexBuilder(ctx, nil, embedder)
			}
		}
		if err := builder.add(sourceDocuments(body, file)); err != nil {
			return nil, err
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if base != nil && builder == nil && len(hashes) == len(base.fileHashes) {
		base.embedder = embedder // The freshly opened index has no other readers.
		return base, nil
	}
	if builder == nil && base == nil {
		builder = newIndexBuilder(ctx, nil, embedder)
	}
	var delta *indexData
	if builder != nil {
		if err := builder.flushRemote(); err != nil {
			return nil, err
		}
		delta = builder.result
	}
	if base == nil {
		delta.fileHashes = hashes
		return delta, nil
	}
	if delta == nil {
		delta = &indexData{provider: base.provider, embedder: embedder}
	}
	return mergeFiles(ctx, base, delta, hashes, func(path string) bool {
		hash, exists := hashes[path]
		return exists && sameFileHash(base.fileHashes, path, hash)
	})
}

// UpsertFile replaces all rows for file. A file-backed index publishes the
// new snapshot only after the CTQV write succeeds. To refresh remote vectors,
// use the existing embedding provider.
func (idx *Index) UpsertFile(file model.FileSummary, root string, opts BuildOptions) error {
	path, err := normalizedFilePath(file.Path)
	if err != nil {
		return err
	}
	file.Path = path
	ctx := buildContext(opts)
	idx.mu.Lock()
	defer idx.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	source, err := openSourceRoot(root)
	if err != nil {
		return err
	}
	defer source.Close()
	body, hash, err := readFileState(source, file)
	if err != nil {
		return err
	}

	base := idx.indexData
	embedder := opts.Embedder
	if base == nil {
		base = &indexData{}
	}
	if embedder == nil {
		embedder = base.embedder
	}
	if len(base.entries) != 0 && embedder != nil && providerID(embedder) != base.provider {
		return fmt.Errorf("semantic embedding provider changed; reload the vector index")
	}
	if sameFileHash(base.fileHashes, path, hash) {
		return nil
	}
	builder := newIndexBuilder(ctx, base.q, embedder)
	if err := builder.add(sourceDocuments(body, file)); err != nil {
		return err
	}
	if err := builder.flushRemote(); err != nil {
		return err
	}
	next := builder.result
	if len(base.entries) == 0 {
		next.fileHashes = map[string][sha256.Size]byte{path: hash}
	} else {
		hashes := maps.Clone(base.fileHashes)
		if hashes != nil {
			hashes[path] = hash
		}
		next, err = mergeFiles(ctx, base, next, hashes, func(file string) bool { return file != path })
		if err != nil {
			return err
		}
	}
	return idx.publish(next)
}

// DeleteFile removes all rows for path. It returns false if the path was
// absent or if a persistent cache update failed, leaving the snapshot intact.
func (idx *Index) DeleteFile(path string) bool {
	path, err := normalizedFilePath(path)
	if err != nil {
		return false
	}
	idx.mu.Lock()
	defer idx.mu.Unlock()
	base := idx.indexData
	if base == nil {
		return false
	}
	_, found := slices.BinarySearchFunc(base.entries, path, func(hit SearchHit, path string) int {
		return cmp.Compare(hit.File, path)
	})
	if !found {
		return false
	}
	hashes := maps.Clone(base.fileHashes)
	delete(hashes, path)
	delta := &indexData{provider: base.provider, embedder: base.embedder}
	next, err := mergeFiles(context.Background(), base, delta, hashes, func(file string) bool { return file != path })
	return err == nil && idx.publish(next) == nil
}

func (idx *Index) publish(data *indexData) error {
	if idx.cachePath != "" {
		if err := data.save(idx.cachePath); err != nil {
			return fmt.Errorf("save semantic index: %w", err)
		}
	}
	idx.indexData = data
	return nil
}

// The TurboQuant corpus is append-only. Repack its scan layout once per
// update from the existing CTQV records, without re-embedding unchanged files.
func mergeFiles(ctx context.Context, base, delta *indexData, hashes map[string][sha256.Size]byte, keep func(string) bool) (*indexData, error) {
	count := len(delta.entries)
	for _, hit := range base.entries {
		if keep(hit.File) {
			count++
		}
	}
	if count > maxEntries {
		return nil, fmt.Errorf("semantic index exceeds %d entries", maxEntries)
	}
	next := &indexData{
		q: base.q, entries: make([]SearchHit, 0, count), fileHashes: hashes,
		provider: delta.provider, embedder: delta.embedder,
	}
	size := next.q.EncodedSize()
	structural := make([]byte, 0, count*size)
	var remote []byte
	if next.provider != ([sha256.Size]byte{}) {
		remote = make([]byte, 0, count*size)
	}
	for i, j := 0, 0; i < len(base.entries) || j < len(delta.entries); {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if i < len(base.entries) && !keep(base.entries[i].File) {
			i++
			continue
		}
		rows, row := base, i
		if j < len(delta.entries) && (i == len(base.entries) || compareHits(delta.entries[j], base.entries[i]) < 0) {
			rows, row = delta, j
			j++
		} else {
			i++
		}
		next.entries = append(next.entries, rows.entries[row])
		structural = append(structural, rows.structural.packed[row*size:(row+1)*size]...)
		if remote != nil {
			remote = append(remote, rows.remote.packed[row*size:(row+1)*size]...)
		}
	}
	var err error
	next.structural, err = openVectors(next.q, structural, count)
	if err == nil && remote != nil {
		next.remote, err = openVectors(next.q, remote, count)
	}
	if err != nil {
		return nil, err
	}
	return next, ctx.Err()
}

func sameFileHash(hashes map[string][sha256.Size]byte, path string, hash [sha256.Size]byte) bool {
	previous, exists := hashes[path]
	return exists && previous == hash
}

func buildContext(opts BuildOptions) context.Context {
	if opts.Context != nil {
		return opts.Context
	}
	return context.Background()
}

func providerID(embedder *HTTPEmbedder) [sha256.Size]byte {
	if embedder != nil {
		return embedder.identity
	}
	return [sha256.Size]byte{}
}

func openSourceRoot(root string) (*os.Root, error) {
	if root == "" {
		root = "."
	}
	source, err := os.OpenRoot(root)
	if err != nil {
		return nil, fmt.Errorf("open semantic source root: %w", err)
	}
	return source, nil
}

func normalizedFilePath(path string) (string, error) {
	name := filepath.Clean(filepath.FromSlash(path))
	if !filepath.IsLocal(name) || name == "." {
		return "", fmt.Errorf("expected a workspace-relative file path, got %q", path)
	}
	return filepath.ToSlash(name), nil
}

func readFileState(root *os.Root, file model.FileSummary) (string, [sha256.Size]byte, error) {
	body, err := readSource(root, filepath.FromSlash(file.Path))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return "", [sha256.Size]byte{}, fmt.Errorf("index semantic source %q: %w", file.Path, err)
	}
	// Hash the complete source stream for cache invalidation; readSource bounds
	// the in-memory body used for extraction and embeddings.
	h := sha256.New()
	metadata := struct {
		Language string
		Symbols  []model.Symbol
	}{file.Language, file.Symbols}
	if err := json.NewEncoder(h).Encode(metadata); err != nil {
		return "", [sha256.Size]byte{}, err
	}
	f, err := root.Open(filepath.FromSlash(file.Path))
	if err == nil {
		if _, err := io.CopyBuffer(h, f, make([]byte, 32*1024)); err != nil {
			_ = f.Close()
			return "", [sha256.Size]byte{}, err
		}
		if err := f.Close(); err != nil {
			return "", [sha256.Size]byte{}, err
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", [sha256.Size]byte{}, fmt.Errorf("hash semantic source %q: %w", file.Path, err)
	}
	var hash [sha256.Size]byte
	h.Sum(hash[:0])
	return body, hash, nil
}
