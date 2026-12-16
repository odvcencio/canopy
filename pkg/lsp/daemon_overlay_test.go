package lsp

import (
	"encoding/json"
	"testing"

	"m31labs.dev/canopy/pkg/model"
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
