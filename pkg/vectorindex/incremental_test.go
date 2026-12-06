package vectorindex

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"m31labs.dev/canopy/pkg/model"
)

func TestIncrementalLoadOrBuild(t *testing.T) {
	snapshot := vectorFixture(t)
	cache := DefaultVectorCachePath(filepath.Join(t.TempDir(), ".canopyindex"))
	if filepath.Base(cache) != ".canopyvectors" {
		t.Fatalf("companion path = %q", cache)
	}
	embedder, err := NewHTTPEmbedder("https://embeddings.example/v1", "test-model", "")
	if err != nil {
		t.Fatal(err)
	}
	var inputs []string
	embedder.client.Transport = testTransport(func(req *http.Request) (*http.Response, error) {
		var payload struct{ Input []string }
		if err := json.NewDecoder(req.Body).Decode(&payload); err != nil {
			return nil, err
		}
		inputs = append(inputs, payload.Input...)
		data := make([]map[string]any, len(payload.Input))
		for i := range data {
			vec := make([]float32, Dimension)
			vec[0] = 1
			data[i] = map[string]any{"index": i, "embedding": vec}
		}
		body, err := json.Marshal(map[string]any{"data": data})
		return &http.Response{StatusCode: 200, Body: io.NopCloser(bytes.NewReader(body))}, err
	})
	opts := BuildOptions{Context: t.Context(), Embedder: embedder}
	load := func() *Index {
		t.Helper()
		idx, err := LoadOrBuild(snapshot, snapshot.Root, cache, opts)
		if err != nil {
			t.Fatal(err)
		}
		return idx
	}

	first := load()
	if len(inputs) != len(first.entries) {
		t.Fatalf("initial embedding inputs = %d, want %d", len(inputs), len(first.entries))
	}
	timestamp := time.Unix(1000, 0)
	if err := os.Chtimes(cache, timestamp, timestamp); err != nil {
		t.Fatal(err)
	}
	inputs = nil
	load()
	info, err := os.Stat(cache)
	if err != nil {
		t.Fatal(err)
	}
	if len(inputs) != 0 || !info.ModTime().Equal(timestamp) {
		t.Fatalf("matched cache was rewritten or re-embedded: %d inputs, mtime %v", len(inputs), info.ModTime())
	}

	path := filepath.Join(snapshot.Root, "a/cache.go")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	writeVectorFixture(t, path, strings.Replace(string(data), "eviction ledger", "planetary orbit", 1))
	updated := load()
	if len(inputs) != 3 || !strings.Contains(strings.Join(inputs, " "), "planetary orbit") {
		t.Fatalf("refresh embedding inputs = %q", inputs)
	}
	assertVectorFile(t, updated, "ab/other.go", "WriteCache")

	snapshot.Files = append(snapshot.Files[:1], snapshot.Files[2:]...)
	writeVectorFixture(t, filepath.Join(snapshot.Root, "z.go"), "package p\nfunc NewFile() {}\n")
	snapshot.Files = append(snapshot.Files, model.FileSummary{
		Path: "z.go", Language: "go", Symbols: []model.Symbol{{Name: "NewFile", Kind: "function_definition", StartLine: 2}},
	})
	inputs = nil
	updated = load()
	if len(inputs) != 2 || !strings.Contains(strings.Join(inputs, " "), "NewFile") {
		t.Fatalf("add/delete embedding inputs = %q", inputs)
	}
	assertVectorFile(t, updated, "ab/other.go", "")
	assertVectorFile(t, updated, "z.go", "NewFile")
	reopened, err := Open(cache)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(updated.entries, reopened.entries) || !bytes.Equal(updated.remote.packed, reopened.remote.packed) {
		t.Fatal("persisted rows or remote vectors differ from refreshed index")
	}
}

func TestIncrementalFileEditsArePersisted(t *testing.T) {
	snapshot := vectorFixture(t)
	dir := t.TempDir()
	cache := filepath.Join(dir, "cache.ctqv")
	idx, err := LoadOrBuild(snapshot, snapshot.Root, cache, BuildOptions{})
	if err != nil {
		t.Fatal(err)
	}
	idx = mustOpenVector(t, cache)
	file := snapshot.Files[2]
	file.Symbols = []model.Symbol{{Name: "Renamed", Kind: "function_definition", StartLine: 2}}
	writeVectorFixture(t, filepath.Join(snapshot.Root, file.Path), "package p\nfunc Renamed() {}\n")
	if err := idx.UpsertFile(file, snapshot.Root, BuildOptions{}); err != nil {
		t.Fatal(err)
	}
	if !idx.DeleteFile("ab/other.go") || idx.DeleteFile("ab/other.go") {
		t.Fatal("delete did not report the first removal only")
	}
	for _, current := range []*Index{idx, mustOpenVector(t, cache)} {
		assertVectorFile(t, current, "a/cache.go", "Renamed")
		assertVectorFile(t, current, "ab/other.go", "")
	}
	if err := os.Remove(cache); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(cache, 0700); err != nil {
		t.Fatal(err)
	}
	file.Symbols[0].Name = "FailedWrite"
	if err := idx.UpsertFile(file, snapshot.Root, BuildOptions{}); err == nil {
		t.Fatal("upsert succeeded over a directory")
	}
	if idx.DeleteFile(file.Path) {
		t.Fatal("deletion succeeded over a directory")
	}
	assertVectorFile(t, idx, "a/cache.go", "Renamed")
}

func TestIncrementalConcurrentUpdatesAndSearch(t *testing.T) {
	snapshot := vectorFixture(t)
	idx, err := BuildFromIndex(snapshot, snapshot.Root, BuildOptions{})
	if err != nil {
		t.Fatal(err)
	}
	var group sync.WaitGroup
	for _, name := range []string{"RequestedOne", "RequestedTwo"} {
		file := model.FileSummary{
			Path: name + ".go", Language: "go",
			Symbols: []model.Symbol{{Name: name, Kind: "function_definition", StartLine: 2}},
		}
		writeVectorFixture(t, filepath.Join(snapshot.Root, file.Path), "package p\nfunc "+name+"() {}\n")
		group.Go(func() {
			if err := idx.UpsertFile(file, snapshot.Root, BuildOptions{Context: t.Context()}); err != nil {
				t.Error(err)
			}
		})
	}
	group.Go(func() {
		for range 20 {
			if _, err := idx.HybridSearch(t.Context(), "cache", HybridSearchOptions{Top: 3}); err != nil {
				t.Error(err)
			}
		}
	})
	group.Wait()
	assertVectorFile(t, idx, "RequestedOne.go", "RequestedOne")
	assertVectorFile(t, idx, "RequestedTwo.go", "RequestedTwo")
}

func TestIncrementalLegacyAndCorruptCache(t *testing.T) {
	snapshot := vectorFixture(t)
	idx, err := BuildFromIndex(snapshot, snapshot.Root, BuildOptions{})
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "legacy.ctqv")
	idx.fileHashes = nil
	if err := idx.Save(path); err != nil {
		t.Fatal(err)
	}
	assertVectorFile(t, mustOpenVector(t, path), "ab/other.go", "WriteCache")
	for _, legacy := range []bool{true, false} {
		if !legacy {
			writeVectorFixture(t, path, "invalid CTQV")
		}
		rebuilt, err := LoadOrBuild(snapshot, snapshot.Root, path, BuildOptions{})
		if err != nil {
			t.Fatal(err)
		}
		if len(rebuilt.fileHashes) != len(snapshot.Files) || len(mustOpenVector(t, path).fileHashes) != len(snapshot.Files) {
			t.Fatal("cache was not rebuilt with a manifest")
		}
	}
}

func mustOpenVector(t *testing.T, path string) *Index {
	t.Helper()
	idx, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	return idx
}

func assertVectorFile(t *testing.T, idx *Index, path, want string) {
	t.Helper()
	hits, err := idx.Search(t.Context(), "identifier", SearchOptions{Path: path, Kind: "function_definition"})
	if err != nil {
		t.Fatal(err)
	}
	if want == "" && len(hits) == 0 || want != "" && len(hits) == 1 && hits[0].Name == want {
		return
	}
	t.Fatalf("search %q = %+v, want symbol %q", path, hits, want)
}

func writeVectorFixture(t *testing.T, path, contents string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(contents), 0600); err != nil {
		t.Fatal(err)
	}
}
