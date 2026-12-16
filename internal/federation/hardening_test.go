package federation

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"m31labs.dev/canopy/pkg/model"
)

func TestLoadFileGzipLimitHardening(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "bomb.canopyindex")
	exported := &ExportedIndex{
		RepoName:   strings.Repeat("a", 100_000),
		ExportedAt: time.Now().Truncate(time.Second),
		Index:      model.Index{Version: "1", Root: "/tmp/repo"},
	}
	if err := Save(path, exported); err != nil {
		t.Fatalf("Save: %v", err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	// The compressed form is tiny; only the decompressed size is bounded.
	if info.Size() >= 4096 {
		t.Fatalf("compressed fixture = %d bytes, want a small gzip bomb", info.Size())
	}
	if _, err := loadFile(path, 4096); err == nil || !strings.Contains(err.Error(), "exceeds 4096 bytes") {
		t.Fatalf("loadFile over limit error = %v, want expanded-size failure", err)
	}
	loaded, err := loadFile(path, 1<<20)
	if err != nil || loaded.RepoName != exported.RepoName {
		t.Fatalf("loadFile within limit = %+v, %v", loaded, err)
	}
	// The public entry point uses the 256 MiB cap and still loads small files.
	smallPath := filepath.Join(dir, "small.canopyindex")
	if err := Save(smallPath, &ExportedIndex{RepoName: "small", Index: model.Index{Version: "1"}}); err != nil {
		t.Fatal(err)
	}
	if loaded, err := LoadFile(smallPath); err != nil || loaded.RepoName != "small" {
		t.Fatalf("LoadFile(small) = %+v, %v", loaded, err)
	}
	if _, err := loadFile(smallPath, -1); err == nil {
		t.Fatal("loadFile with negative limit accepted")
	}
}

func TestSemanticIndexCacheEvictsOldestWhenFull(t *testing.T) {
	clearSemanticIndexCache()
	defer clearSemanticIndexCache()
	keyFor := func(i int) semanticIndexCacheKey {
		return semanticIndexCacheKey{repo: fmt.Sprintf("repo-%d", i), built: true}
	}
	for i := range maxSemanticIndexCacheEntries + 8 {
		storeSemanticIndex(keyFor(i), nil)
	}
	semanticIndexCache.RLock()
	size := len(semanticIndexCache.entries)
	semanticIndexCache.RUnlock()
	if size != maxSemanticIndexCacheEntries {
		t.Fatalf("cache size = %d, want bound %d", size, maxSemanticIndexCacheEntries)
	}
	for i := range 8 {
		if _, ok := cachedSemanticIndex(keyFor(i)); ok {
			t.Fatalf("oldest entry %d was not evicted", i)
		}
	}
	if _, ok := cachedSemanticIndex(keyFor(maxSemanticIndexCacheEntries + 7)); !ok {
		t.Fatal("newest entry missing after eviction")
	}
}

func TestSemanticVectorIndexPathValidation(t *testing.T) {
	clearSemanticIndexCache()
	defer clearSemanticIndexCache()
	_, index := semanticFixture(t)
	for _, bad := range []string{"../escape.canopyvectors", "sub/../../escape.canopyvectors"} {
		entry := ExportedEntry{RepoName: "alpha", VectorIndexPath: bad, Index: index}
		if _, err := openSemanticIndex(context.Background(), entry, nil); err == nil || !strings.Contains(err.Error(), "escapes") {
			t.Fatalf("openSemanticIndex(%q) error = %v, want escape rejection", bad, err)
		}
		if _, err := openSemanticIndexUncached(context.Background(), entry, nil); err == nil {
			t.Fatalf("openSemanticIndexUncached(%q) accepted escaping path", bad)
		}
	}
	// Clean relative paths remain valid: a missing companion falls back to build.
	entry := ExportedEntry{RepoName: "alpha", VectorIndexPath: "missing/index.canopyvectors", Index: index}
	if err := validateVectorIndexPath(entry.VectorIndexPath); err != nil {
		t.Fatalf("valid relative path rejected: %v", err)
	}
	if err := validateVectorIndexPath("/abs/index.canopyvectors"); err != nil {
		t.Fatalf("absolute path rejected: %v", err)
	}
}

func TestFederatedSemanticCacheAndHybridHardening(t *testing.T) {
	clearSemanticIndexCache()
	defer clearSemanticIndexCache()
	ctx := context.Background()
	root, index := semanticFixture(t)
	entry := ExportedEntry{RepoName: "alpha", Index: index}
	fed := &FederatedIndex{Indexes: []ExportedEntry{entry}}

	first, err := openSemanticIndex(ctx, entry, nil)
	if err != nil {
		t.Fatal(err)
	}
	second, err := openSemanticIndex(ctx, entry, nil)
	if err != nil {
		t.Fatal(err)
	}
	if first != second {
		t.Fatal("repeated openSemanticIndex rebuilt the built index instead of hitting the cache")
	}

	// HybridSearch scores are RRF fusions: with no exact full-name token in
	// the query a hit can earn at most one semantic and one lexical rank
	// contribution (plus no boost), i.e. at most 2/(60+1) at rank zero.
	hits, err := SearchFederatedSemantic(ctx, fed, nil, "calculate checksum", 3)
	if err != nil || len(hits) == 0 || hits[0].Name != "CalculateChecksum" {
		t.Fatalf("federated hybrid search = %+v, %v", hits, err)
	}
	if hits[0].Score <= 0 || hits[0].Score > 2.0/61.0+1e-6 {
		t.Fatalf("federated hit score = %v, want an RRF hybrid score in (0, 2/61]", hits[0].Score)
	}
	again, err := SearchFederatedSemantic(ctx, fed, nil, "calculate checksum", 3)
	if err != nil || !reflect.DeepEqual(hits, again) {
		t.Fatalf("cached search = %+v, %v; want %+v", again, err, hits)
	}

	// Concurrent repeated queries reuse the cached index race-free.
	var group sync.WaitGroup
	for range 8 {
		group.Go(func() {
			got, err := SearchFederatedSemantic(ctx, fed, nil, "calculate checksum", 3)
			if err != nil || !reflect.DeepEqual(hits, got) {
				t.Errorf("concurrent cached search = %+v, %v; want %+v", got, err, hits)
			}
		})
	}
	group.Wait()

	// A changed structural snapshot (index metadata) must miss the cache
	// and rebuild rather than serve the stale built index.
	changedIndex := *index
	changedIndex.Files = append(append([]model.FileSummary{}, index.Files...), model.FileSummary{
		Path:     "extra.go",
		Language: "go",
		Symbols:  []model.Symbol{{File: "extra.go", Kind: "function_definition", Name: "Extra", StartLine: 1, EndLine: 1}},
	})
	changedEntry := ExportedEntry{RepoName: "alpha", Index: &changedIndex}
	// extra.go is absent on disk; its metadata-only row is still indexable.
	rebuilt, err := openSemanticIndex(ctx, changedEntry, map[string]string{"alpha": root})
	if err != nil {
		t.Fatal(err)
	}
	if rebuilt == first {
		t.Fatal("changed index metadata served the stale cached index")
	}
	// The original entry still resolves to its own cached index.
	third, err := openSemanticIndex(ctx, entry, nil)
	if err != nil || third != first {
		t.Fatalf("original entry after rebuild = %p, want cached %p (%v)", third, first, err)
	}
}
