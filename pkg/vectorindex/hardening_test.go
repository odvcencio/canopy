package vectorindex

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"

	"m31labs.dev/canopy/pkg/model"
)

func TestVectorCachePathIdempotentHardening(t *testing.T) {
	for input, want := range map[string]string{
		"":                    "",
		"index":               "index.canopyvectors",
		"index.ctqv":          "index.canopyvectors",
		".canopyindex":        ".canopyvectors",
		"index.canopyindex":   "index.canopyvectors",
		"index.canopyvectors": "index.canopyvectors",
		"a/b.canopyvectors":   "a/b.canopyvectors",
	} {
		if got := DefaultVectorCachePath(input); got != want {
			t.Errorf("DefaultVectorCachePath(%q) = %q, want %q", input, got, want)
		}
		if got := DefaultVectorCachePath(DefaultVectorCachePath(input)); got != want {
			t.Errorf("DefaultVectorCachePath not idempotent for %q: %q, want %q", input, got, want)
		}
	}
	if strings.HasSuffix(DefaultVectorCachePath("x.canopyvectors"), ".canopyvectors.canopyvectors") {
		t.Fatal("double .canopyvectors suffix appended")
	}
}

func TestBoundedTextNeverSplitsRuneHardening(t *testing.T) {
	// A 2-byte rune straddling the limit must be dropped, not split.
	split2 := strings.Repeat("a", maxEmbeddingInput-1) + "é" + strings.Repeat("b", 8)
	got := boundedText(split2)
	if !utf8.ValidString(got) {
		t.Fatal("boundedText produced invalid UTF-8 at a 2-byte boundary")
	}
	if len(got) != maxEmbeddingInput-1 || strings.Contains(got, "é") {
		t.Fatalf("boundedText(2-byte split) len = %d, want %d without the split rune", len(got), maxEmbeddingInput-1)
	}
	// A 4-byte rune straddling the limit must likewise be dropped whole.
	split4 := strings.Repeat("a", maxEmbeddingInput-2) + "😀" + "b"
	got = boundedText(split4)
	if !utf8.ValidString(got) {
		t.Fatal("boundedText produced invalid UTF-8 at a 4-byte boundary")
	}
	if len(got) != maxEmbeddingInput-2 {
		t.Fatalf("boundedText(4-byte split) len = %d, want %d", len(got), maxEmbeddingInput-2)
	}
	// A rune that exactly fits is kept intact.
	exact := strings.Repeat("a", maxEmbeddingInput-2) + "é" + "b"
	got = boundedText(exact)
	if !utf8.ValidString(got) || len(got) != maxEmbeddingInput || !strings.HasSuffix(got, "é") {
		t.Fatalf("boundedText(exact fit) len = %d, want %d ending in é", len(got), maxEmbeddingInput)
	}
	// Short text, including multi-byte runes, is returned unchanged.
	if got := boundedText("résumé 😀"); got != "résumé 😀" {
		t.Fatalf("boundedText(short) = %q", got)
	}
	if got := truncateUTF8("ééé", 3); got != "é" || !utf8.ValidString(got) {
		t.Fatalf("truncateUTF8 = %q, want %q", got, "é")
	}
	if got := truncateUTF8("abc", 0); got != "" {
		t.Fatalf("truncateUTF8 zero limit = %q, want empty", got)
	}
}

func TestFileHashIncludesBytesPastSourceLimitHardening(t *testing.T) {
	rootPath := t.TempDir()
	root, err := os.OpenRoot(rootPath)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()

	name := "large.go"
	prefix := strings.Repeat("a", maxSourceSize+4096)
	if err := os.WriteFile(filepath.Join(rootPath, name), []byte(prefix+"before"), 0o600); err != nil {
		t.Fatal(err)
	}
	file := model.FileSummary{Path: name, Language: "go"}
	_, first, err := readFileState(root, file)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(rootPath, name), []byte(prefix+"after!"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, second, err := readFileState(root, file)
	if err != nil {
		t.Fatal(err)
	}
	if first == second {
		t.Fatal("file hash did not change after an edit beyond maxSourceSize")
	}
}

func TestSourceDocumentsGapChunksHardening(t *testing.T) {
	var lines []string
	add := func(line string) int {
		lines = append(lines, line)
		return len(lines)
	}
	add("package p")
	alphaLine := add("func Alpha() {}")
	gapStartLine := len(lines) + 1
	for i := range 30 {
		line := fmt.Sprintf("// filler %d", i)
		if i == 5 {
			line = "var gapWombatTable = 1"
		}
		add(line)
	}
	gapEndLine := len(lines)
	betaLine := add("func Beta() {}")
	smallStartLine := len(lines) + 1
	add("var smallGapTerm = 1")
	add("// spacing")
	add("// spacing")
	smallEndLine := len(lines)
	gammaLine := add("func Gamma() {}")
	trailingStartLine := len(lines) + 1
	for i := range 30 {
		line := fmt.Sprintf("// trailing filler %d", i)
		if i == 7 {
			line = "var trailingQuokkaTable = 1"
		}
		add(line)
	}
	trailingEndLine := len(lines)
	source := strings.Join(lines, "\n") + "\n"
	file := model.FileSummary{
		Path:     "gap.go",
		Language: "go",
		Symbols: []model.Symbol{
			{Kind: "function_definition", Name: "Gamma", StartLine: gammaLine, EndLine: gammaLine},
			{Kind: "function_definition", Name: "Alpha", StartLine: alphaLine, EndLine: alphaLine},
			{Kind: "function_definition", Name: "Beta", StartLine: betaLine, EndLine: betaLine},
		},
	}

	docs := sourceDocuments(source, file)
	if !slices.IsSortedFunc(docs, func(a, b document) int { return compareHits(a.hit, b.hit) }) {
		t.Fatal("sourceDocuments are not in compareHits order")
	}
	var gapDocs int
	foundGap, foundTrailing := false, false
	for _, doc := range docs {
		if strings.Contains(doc.body, "smallGapTerm") {
			t.Fatalf("small gap below threshold was indexed: %+v", doc.hit)
		}
		if doc.hit.StartLine >= smallStartLine && doc.hit.EndLine <= smallEndLine {
			t.Fatalf("doc inside small gap: %+v", doc.hit)
		}
		if doc.hit.Kind != "file_gap" {
			continue
		}
		gapDocs++
		if strings.Contains(doc.body, "gapWombatTable") {
			foundGap = true
			if doc.hit.StartLine < gapStartLine || doc.hit.EndLine > gapEndLine {
				t.Fatalf("inter-symbol gap doc range %+v outside %d-%d", doc.hit, gapStartLine, gapEndLine)
			}
		}
		if strings.Contains(doc.body, "trailingQuokkaTable") {
			foundTrailing = true
			if doc.hit.StartLine < trailingStartLine || doc.hit.EndLine > trailingEndLine {
				t.Fatalf("trailing gap doc range %+v outside %d-%d", doc.hit, trailingStartLine, trailingEndLine)
			}
		}
	}
	if !foundGap {
		t.Fatal("no file_gap chunk contains the inter-symbol gap term")
	}
	if !foundTrailing {
		t.Fatal("no file_gap chunk contains the trailing gap term")
	}
	if gapDocs < 2 {
		t.Fatalf("file_gap chunks = %d, want at least inter-symbol and trailing chunks", gapDocs)
	}

	// The gap chunks must be end-to-end searchable, not just present.
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "gap.go"), []byte(source), 0o600); err != nil {
		t.Fatal(err)
	}
	file.Path = "gap.go"
	idx, err := BuildFromIndex(&model.Index{Root: root, Files: []model.FileSummary{file}}, root, BuildOptions{})
	if err != nil {
		t.Fatal(err)
	}
	for query, startMin := range map[string]int{"wombat table": gapStartLine, "quokka table": trailingStartLine} {
		hits, err := idx.Search(t.Context(), query, SearchOptions{Top: 1, Kind: "file_gap"})
		if err != nil || len(hits) != 1 || hits[0].Kind != "file_gap" || hits[0].StartLine < startMin {
			t.Fatalf("search %q = %+v, %v; want a file_gap hit at or after line %d", query, hits, err, startMin)
		}
		hybrid, err := idx.HybridSearch(t.Context(), query, HybridSearchOptions{Top: 1, Kind: "file_gap"})
		if err != nil || len(hybrid) != 1 || hybrid[0].StartLine < startMin {
			t.Fatalf("hybrid search %q = %+v, %v; want a file_gap hit at or after line %d", query, hybrid, err, startMin)
		}
	}
}
