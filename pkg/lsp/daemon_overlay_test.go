package lsp

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"m31labs.dev/canopy/pkg/model"
	"m31labs.dev/canopy/pkg/socket"
)

func TestOpenDocumentOverlayLifecycle(t *testing.T) {
	s := NewService(nil)
	uri := "file:///tmp/overlay.go"
	s.handleDidOpen(json.RawMessage(`{"textDocument":{"uri":"file:///tmp/overlay.go","text":"open"}}`))
	if got, ok := s.OpenDocumentText(uri); !ok || got != "open" {
		t.Fatalf("open = %q, %v", got, ok)
	}
	s.handleDidChange(json.RawMessage(`{"textDocument":{"uri":"file:///tmp/overlay.go"},"contentChanges":[{"text":"changed"}]}`))
	if got, ok := s.OpenDocumentText("/tmp/overlay.go"); !ok || got != "changed" {
		t.Fatalf("change = %q, %v", got, ok)
	}
	s.handleDidClose(json.RawMessage(`{"textDocument":{"uri":"file:///tmp/overlay.go"}}`))
	if _, ok := s.OpenDocumentText(uri); ok {
		t.Fatal("document still open")
	}
}

func TestProxyHandlersWithoutManager(t *testing.T) {
	s := NewService(nil)
	for _, method := range []string{"textDocument/completion", "textDocument/signatureHelp", "textDocument/formatting", "textDocument/codeAction"} {
		result, handled := s.proxyRequest(method, json.RawMessage(`{"textDocument":{"uri":"file:///tmp/a.go"}}`), "file:///tmp/a.go")
		if handled || result != nil {
			t.Fatalf("%s unexpectedly handled: %v", method, result)
		}
	}
}

func TestHandleDriverRequestWithPrebuiltIndex(t *testing.T) {
	idx := &model.Index{Files: []model.FileSummary{{Path: "pkg/main.go", Language: "go"}}}
	resp, err := HandleDriverRequestWithIndex(t.TempDir(), idx, DriverRequest{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if resp.NotHandled || len(resp.Packages) != 1 {
		t.Fatalf("unexpected response: %+v", resp)
	}
}

func TestStartSocketPingAndStatus(t *testing.T) {
	runtimeDir, err := os.MkdirTemp("", "lsps")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(runtimeDir) })
	t.Setenv("XDG_RUNTIME_DIR", runtimeDir)

	root := t.TempDir()
	s := NewService(nil)
	s.rootPath = root
	srv := s.StartSocket()
	if srv == nil {
		t.Fatal("StartSocket returned nil")
	}
	t.Cleanup(srv.Stop)
	client, err := socket.Dial(root)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()

	ping, err := client.Call("ping", nil)
	if err != nil {
		t.Fatal(err)
	}
	var pingResult map[string]bool
	if err := json.Unmarshal(ping, &pingResult); err != nil || !pingResult["ok"] {
		t.Fatalf("ping result = %s, err = %v", ping, err)
	}
	status, err := client.Call("status", nil)
	if err != nil {
		t.Fatal(err)
	}
	var statusResult map[string]any
	if err := json.Unmarshal(status, &statusResult); err != nil {
		t.Fatal(err)
	}
	if statusResult["root"] != root || statusResult["indexed_files"] != float64(0) || statusResult["symbols"] != float64(0) || statusResult["open_docs"] != float64(0) || statusResult["feeds"] != float64(1) {
		t.Fatalf("unexpected status: %v", statusResult)
	}
}

func TestDocumentSymbolsUseUnsavedGoOverlay(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "overlay.go")
	s := NewService(nil)
	s.rootPath = root
	uri := pathToURI(path, root)
	open := func(text string) {
		raw, _ := json.Marshal(map[string]any{"textDocument": map[string]any{"uri": uri, "text": text}})
		s.handleDidOpen(raw)
	}
	change := func(text string) {
		raw, _ := json.Marshal(map[string]any{"textDocument": map[string]any{"uri": uri}, "contentChanges": []any{map[string]string{"text": text}}})
		s.handleDidChange(raw)
	}
	open("package overlay\nfunc Old() {}\n")
	change("package overlay\nfunc NewUnsaved() {}\n")
	result, err := s.handleDocumentSymbol(json.RawMessage(`{"textDocument":{"uri":"` + uri + `"}}`))
	if err != nil {
		t.Fatal(err)
	}
	syms, ok := result.([]DocumentSymbol)
	if !ok {
		t.Fatalf("symbol result type = %T", result)
	}
	for _, sym := range syms {
		if sym.Name == "NewUnsaved" {
			if _, err := os.Stat(path); !os.IsNotExist(err) {
				t.Fatalf("overlay unexpectedly written to disk: %v", err)
			}
			return
		}
	}
	t.Fatalf("unsaved symbol absent: %+v", syms)
}
