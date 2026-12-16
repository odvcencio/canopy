package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"m31labs.dev/canopy/pkg/index"
)

func TestGraphTraceCmdFormats(t *testing.T) {
	tmpDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(tmpDir, "app.go"), []byte(`package sample

func Entry() int {
	return middle()
}

func middle() int {
	return Leaf()
}

func Leaf() int {
	return 7
}
`), 0o644); err != nil {
		t.Fatal(err)
	}

	rawJSON := runContractCmd(t, newTraceCmd(), []string{"--no-cache", "--json", "Entry", "Leaf", tmpDir})
	var res traceResult
	if err := json.Unmarshal([]byte(rawJSON), &res); err != nil {
		t.Fatalf("unmarshal trace json: %v (raw=%s)", err, rawJSON)
	}
	if !res.Found || res.Hops != 2 || len(res.Path) != 3 {
		t.Fatalf("unexpected trace result: %+v", res)
	}
	if res.Path[0].Name != "Entry" || res.Path[2].Name != "Leaf" {
		t.Fatalf("unexpected trace endpoints: %+v", res.Path)
	}

	rawMermaid := runContractCmd(t, newTraceCmd(), []string{"--no-cache", "--format", "mermaid", "Entry", "Leaf", tmpDir})
	if !strings.Contains(rawMermaid, "flowchart LR") || !strings.Contains(rawMermaid, "n0 --> n1") {
		t.Fatalf("unexpected mermaid output:\n%s", rawMermaid)
	}

	rawMiss := runContractCmd(t, newTraceCmd(), []string{"--no-cache", "--json", "--max-depth", "1", "Entry", "Leaf", tmpDir})
	var miss traceResult
	if err := json.Unmarshal([]byte(rawMiss), &miss); err != nil {
		t.Fatalf("unmarshal miss json: %v", err)
	}
	if miss.Found {
		t.Fatalf("expected no path with max-depth=1, got %+v", miss)
	}
}

func TestIndexBuildBinaryFlag(t *testing.T) {
	tmpDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(tmpDir, "main.go"), []byte("package sample\nfunc Hello() {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	binOut := filepath.Join(tmpDir, "index.bin")
	_ = runContractCmd(t, newIndexBuildCmd(), []string{"--binary", "--out", binOut, tmpDir})
	data, err := os.ReadFile(binOut)
	if err != nil {
		t.Fatalf("ReadFile(%s): %v", binOut, err)
	}
	if !bytes.HasPrefix(data, []byte("CNPYIDX1")) {
		t.Fatalf("expected binary magic header CNPYIDX1, got %q", data[:min(len(data), 16)])
	}
	loaded, err := index.Load(binOut)
	if err != nil {
		t.Fatalf("Load(%s): %v", binOut, err)
	}
	if loaded == nil || loaded.FileCount() == 0 {
		t.Fatalf("expected non-empty binary index, got %+v", loaded)
	}
}
