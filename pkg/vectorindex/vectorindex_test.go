package vectorindex

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"m31labs.dev/canopy/pkg/model"
)

func TestVectorStructuralEmbedding(t *testing.T) {
	words := identifierWords("loadHTTPConfig snake_case résuméCache")
	if !slices.Equal(words, []string{"load", "http", "config", "snake", "case", "résumé", "cache"}) {
		t.Fatalf("words = %v", words)
	}
	first := structuralEmbedding(structuralField{"writeCacheFile", 1})
	second := structuralEmbedding(structuralField{"write_cache_file", 1})
	if len(first) != Dimension || !slices.Equal(first, second) {
		t.Fatal("identifier forms produced different vectors")
	}
	var norm float64
	for _, value := range first {
		norm += float64(value) * float64(value)
	}
	if math.Abs(norm-1) > 1e-6 {
		t.Fatalf("squared L2 norm = %f", norm)
	}
}

func TestVectorSearchAndRoundTrip(t *testing.T) {
	idx, err := BuildFromIndex(vectorFixture(t), "", BuildOptions{})
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "index.ctqv")
	if err := idx.Save(path); err != nil {
		t.Fatal(err)
	}
	reopened, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, fast := range []bool{false, true} {
		t.Run(fmt.Sprintf("fastscan=%t", fast), func(t *testing.T) {
			opts := SearchOptions{Top: 2, Language: "GO", Kind: "function_definition", Path: "a", FastScan: fast}
			hits, err := idx.Search(t.Context(), "write cache file", opts)
			if err != nil || len(hits) != 2 || hits[0].Name != "WriteCacheFile" || hits[0].StartLine != 2 || hits[1].Name != "EncodeImage" {
				t.Fatalf("filtered search = %+v, %v", hits, err)
			}
			loaded, err := reopened.Search(t.Context(), "write cache file", opts)
			if err != nil || !slices.Equal(hits, loaded) {
				t.Fatalf("reopened search = %+v, %v; want %+v", loaded, err, hits)
			}
			tied, err := reopened.Search(t.Context(), "---", SearchOptions{Top: 1, Kind: opts.Kind, FastScan: fast})
			if err != nil || len(tied) != 1 || tied[0].File != "a/cache.go" || tied[0].StartLine != 2 {
				t.Fatalf("tied search = %+v, %v", tied, err)
			}
		})
	}

	body, err := reopened.Search(t.Context(), "eviction ledger", SearchOptions{Top: 1, Kind: "function_definition"})
	if err != nil || len(body) != 1 || body[0].Name != "EncodeImage" {
		t.Fatalf("body-only term search = %+v, %v", body, err)
	}
	chunks, err := reopened.Search(t.Context(), "delegation", SearchOptions{Top: 1, Kind: "file"})
	if err != nil || len(chunks) != 1 || chunks[0].File != "docs.txt" || chunks[0].StartLine != 81 {
		t.Fatalf("chunk search = %+v, %v", chunks, err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := idx.Search(ctx, "cache", SearchOptions{}); err != context.Canceled {
		t.Fatalf("canceled search error = %v", err)
	}
	empty, err := reopened.Search(t.Context(), "cache", SearchOptions{Language: "rust"})
	if err != nil || empty == nil || len(empty) != 0 {
		t.Fatalf("empty search = %v, %v", empty, err)
	}
}

func TestVectorRejectsCorruptIndex(t *testing.T) {
	idx, err := BuildFromIndex(vectorFixture(t), "", BuildOptions{})
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "index.ctqv")
	if err := idx.Save(path); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		name   string
		change func([]byte)
		want   string
	}{
		{"checksum", nil, "checksum"},
		{"magic", func(b []byte) { b[0]++ }, "magic"},
		{"version", func(b []byte) { b[4]++ }, "version"},
		{"dimension", func(b []byte) { b[6]++ }, "dimension"},
		{"seed", func(b []byte) { b[8]++ }, "seed"},
		{"entry count", func(b []byte) { binary.LittleEndian.PutUint32(b[16:], maxEntries+1) }, "entry count"},
		{"field length", func(b []byte) { binary.LittleEndian.PutUint16(b[binary.Size(indexHeader{})+8:], 65535) }, "unexpected EOF"},
		{"vector", func(b []byte) { b[len(b)-idx.q.EncodedSize()]++ }, "decode CTQV vector"},
	} {
		t.Run(test.name, func(t *testing.T) {
			corrupt := bytes.Clone(data)
			if test.change == nil {
				corrupt[len(corrupt)-1]++
			} else {
				payload := corrupt[:len(corrupt)-sha256.Size]
				test.change(payload)
				digest := sha256.Sum256(payload)
				copy(corrupt[len(payload):], digest[:])
			}
			if err := os.WriteFile(path, corrupt, 0600); err != nil {
				t.Fatal(err)
			}
			if _, err := Open(path); err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("Open error = %v, want %q", err, test.want)
			}
		})
	}
}

func TestVectorRemoteEmbeddingAndCircuitFallback(t *testing.T) {
	embedder, err := NewHTTPEmbedder("https://embeddings.example/v1", "test-model", "test-key")
	if err != nil {
		t.Fatal(err)
	}
	calls, fail := 0, false
	embedder.client.Transport = testTransport(func(req *http.Request) (*http.Response, error) {
		calls++
		if req.Method != http.MethodPost || req.URL.Path != "/v1/embeddings" || req.Header.Get("Authorization") != "Bearer test-key" {
			t.Fatalf("unexpected embedding request %s %s", req.Method, req.URL)
		}
		var payload struct {
			Model      string
			Dimensions int
			Input      []string
		}
		if err := json.NewDecoder(req.Body).Decode(&payload); err != nil || payload.Dimensions != Dimension || payload.Model != "test-model" || len(payload.Input) == 0 {
			t.Fatalf("request = %+v, %v", payload, err)
		}
		if fail {
			return &http.Response{StatusCode: 503, Body: io.NopCloser(strings.NewReader(""))}, nil
		}
		data := make([]map[string]any, 0, len(payload.Input))
		for i := len(payload.Input) - 1; i >= 0; i-- {
			embedding := make([]float32, Dimension)
			if strings.Contains(payload.Input[i], "EncodeImage") || payload.Input[i] == "write cache" {
				embedding[0] = 1
			} else {
				embedding[0] = -1
			}
			data = append(data, map[string]any{"index": i, "embedding": embedding})
		}
		body, err := json.Marshal(map[string]any{"data": data})
		return &http.Response{StatusCode: 200, Body: io.NopCloser(bytes.NewReader(body))}, err
	})

	snapshot := vectorFixture(t)
	idx, err := BuildFromIndex(snapshot, "", BuildOptions{Context: t.Context(), Embedder: embedder})
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "remote.ctqv")
	if err := idx.Save(path); err != nil {
		t.Fatal(err)
	}
	idx, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	opts := SearchOptions{Top: 1, Path: "a", Kind: "function_definition", Embedder: embedder}
	check := func(want string, wantCalls int) {
		t.Helper()
		hits, err := idx.Search(t.Context(), "write cache", opts)
		if err != nil || len(hits) != 1 || hits[0].Name != want || calls != wantCalls {
			t.Fatalf("search = %+v, %v, requests = %d; want %s with %d requests", hits, err, calls, want, wantCalls)
		}
	}
	check("EncodeImage", 2)
	fail = true
	check("WriteCacheFile", 3)
	check("WriteCacheFile", 3)
	fallback, err := BuildFromIndex(snapshot, "", BuildOptions{Embedder: embedder})
	if err != nil || fallback.remote.corpus != nil || calls != 3 {
		t.Fatalf("build during outage = %v, requests = %d", err, calls)
	}
	fail = false
	embedder.retryAt = time.Now().Add(-time.Second)
	check("EncodeImage", 4)
}

type testTransport func(*http.Request) (*http.Response, error)

func (f testTransport) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

func vectorFixture(t *testing.T) *model.Index {
	t.Helper()
	root := t.TempDir()
	for name, contents := range map[string]string{
		"a/cache.go":  "package p\nfunc WriteCacheFile() {}\nfunc EncodeImage() { /* eviction ledger */ }\n",
		"ab/other.go": "package p\nfunc WriteCache() {}\n",
		"docs.txt":    strings.Repeat("\n", 80) + "delegation\n",
	} {
		path := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(contents), 0600); err != nil {
			t.Fatal(err)
		}
	}
	return &model.Index{Root: root, Files: []model.FileSummary{
		{Path: "docs.txt", Language: "text"},
		{Path: "ab/other.go", Language: "go", Symbols: []model.Symbol{
			{Kind: "function_definition", Name: "WriteCache", StartLine: 2, EndLine: 2},
		}},
		{Path: "a/cache.go", Language: "go", Symbols: []model.Symbol{
			{Kind: "function_definition", Name: "EncodeImage", StartLine: 3, EndLine: 3},
			{Kind: "function_definition", Name: "WriteCacheFile", Signature: "func WriteCacheFile()", StartLine: 2, EndLine: 2},
		}},
	}}
}
