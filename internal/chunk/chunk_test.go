package chunk

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"

	"m31labs.dev/canopy/pkg/index"
	"m31labs.dev/canopy/pkg/model"
)

func TestBuild_ASTBoundaryChunks(t *testing.T) {
	tmpDir := t.TempDir()
	sourcePath := filepath.Join(tmpDir, "sample.go")
	source := `package sample

import "fmt"

type Service struct{}

func A() {
	fmt.Println("a")
}

func B() {
	fmt.Println("b")
}
`
	if err := os.WriteFile(sourcePath, []byte(source), 0o644); err != nil {
		t.Fatalf("WriteFile failed: %v", err)
	}

	idx, err := index.NewBuilder().BuildPath(tmpDir)
	if err != nil {
		t.Fatalf("BuildPath returned error: %v", err)
	}

	report, err := Build(idx, Options{TokenBudget: 400})
	if err != nil {
		t.Fatalf("Build returned error: %v", err)
	}
	if report.ChunkCount < 3 {
		t.Fatalf("expected at least 3 chunks, got %d", report.ChunkCount)
	}
	if !hasChunkKind(report, "file_header") {
		t.Fatal("expected file_header chunk")
	}
	if !hasChunkKind(report, "function_definition") {
		t.Fatal("expected function_definition chunk")
	}
	if !hasChunkKind(report, "type_definition") {
		t.Fatal("expected type_definition chunk")
	}
}

func TestBuild_TruncatesToTokenBudget(t *testing.T) {
	tmpDir := t.TempDir()
	sourcePath := filepath.Join(tmpDir, "sample.go")
	source := `package sample

func Long() {
	println("one")
	println("two")
	println("three")
	println("four")
	println("five")
}
`
	if err := os.WriteFile(sourcePath, []byte(source), 0o644); err != nil {
		t.Fatalf("WriteFile failed: %v", err)
	}

	idx, err := index.NewBuilder().BuildPath(tmpDir)
	if err != nil {
		t.Fatalf("BuildPath returned error: %v", err)
	}

	report, err := Build(idx, Options{TokenBudget: 5})
	if err != nil {
		t.Fatalf("Build returned error: %v", err)
	}

	foundTruncated := false
	for _, chunk := range report.Chunks {
		if chunk.Kind != "function_definition" {
			continue
		}
		if chunk.Truncated {
			foundTruncated = true
		}
	}
	if !foundTruncated {
		t.Fatal("expected at least one truncated function chunk")
	}
}

func hasChunkKind(report Report, kind string) bool {
	for _, chunk := range report.Chunks {
		if chunk.Kind == kind {
			return true
		}
	}
	return false
}

func TestBuild_PaginationAndStaleFiles(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "sample.go")
	if err := os.WriteFile(path, []byte("package sample\nfunc A() {}\nfunc B() {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	idx, err := index.NewBuilder().BuildPath(root)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("package sample\nfunc A() {}\nfunc B() {}\n// changed\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	all, err := Build(idx, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if all.TotalChunks != all.ChunkCount || len(all.StaleFiles) != 1 || all.StaleFiles[0] != "sample.go" {
		t.Fatalf("unexpected full report: %+v", all)
	}
	page, err := Build(idx, Options{Offset: 1, Limit: 1})
	if err != nil {
		t.Fatal(err)
	}
	if page.ChunkCount != 1 || page.TotalChunks != all.TotalChunks || !page.Truncated || page.OmittedCount != all.TotalChunks-1 || page.NextOffset != 2 {
		t.Fatalf("unexpected page: %+v", page)
	}
}

func TestBuild_RejectsPathTraversal(t *testing.T) {
	base := t.TempDir()
	root := filepath.Join(base, "root")
	if err := os.Mkdir(root, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(base, "secret.go"), []byte("package secret\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	idx := &model.Index{
		Root:  root,
		Files: []model.FileSummary{{Path: "../secret.go"}},
	}
	if _, err := Build(idx, Options{}); err == nil {
		t.Fatal("expected Build to reject a path escaping the index root")
	}
}

func TestMakeChunk_TruncatesOnRuneBoundary(t *testing.T) {
	// "a" followed by 2-byte runes: byte offset 8 falls inside a rune.
	line := "a" + strings.Repeat("\u00e9", 50)
	chunk := makeChunk("x.go", "function_definition", "x", []string{line}, 1, 1, 2)
	if !chunk.Truncated {
		t.Fatal("expected chunk to be truncated")
	}
	if !utf8.ValidString(chunk.Content) {
		t.Fatalf("truncated content is not valid UTF-8: %q", chunk.Content)
	}
}
