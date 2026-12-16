package lsp

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"m31labs.dev/canopy/pkg/model"
	"m31labs.dev/canopy/pkg/proxy"
)

// frame builds one Content-Length framed message from a raw JSON body.
func frame(body string) string {
	return fmt.Sprintf("Content-Length: %d\r\n\r\n%s", len(body), body)
}

// decodeFrames parses every Content-Length framed response in out.
func decodeFrames(t *testing.T, out string) []rpcResponse {
	t.Helper()
	var resps []rpcResponse
	rest := out
	for len(strings.TrimSpace(rest)) > 0 {
		idx := strings.Index(rest, "\r\n\r\n")
		if idx < 0 {
			t.Fatalf("unterminated header in %q", rest)
		}
		header := rest[:idx]
		var length int
		if _, err := fmt.Sscanf(header, "Content-Length: %d", &length); err != nil {
			t.Fatalf("bad header %q: %v", header, err)
		}
		rest = rest[idx+4:]
		if len(rest) < length {
			t.Fatalf("short body in %q", out)
		}
		var resp rpcResponse
		if err := json.Unmarshal([]byte(rest[:length]), &resp); err != nil {
			t.Fatalf("decode response %q: %v", rest[:length], err)
		}
		resps = append(resps, resp)
		rest = rest[length:]
	}
	return resps
}

func TestServerRecoversFromMalformedJSONFrame(t *testing.T) {
	good := frame(`{"jsonrpc":"2.0","id":7,"method":"ping","params":{}}`)
	input := frame(`{not json`) + good

	var out bytes.Buffer
	srv := NewServer(strings.NewReader(input), &out, io.Discard)
	srv.Handle("ping", func(params json.RawMessage) (any, error) {
		return "pong", nil
	})

	if err := srv.Serve(); err != nil {
		t.Fatalf("Serve must survive a malformed frame and end on EOF, got %v", err)
	}
	resps := decodeFrames(t, out.String())
	if len(resps) != 2 {
		t.Fatalf("expected parse-error + pong responses, got %d: %s", len(resps), out.String())
	}
	if resps[0].Error == nil || resps[0].Error.Code != -32700 {
		t.Fatalf("first response must be a -32700 parse error, got %+v", resps[0])
	}
	if string(resps[0].ID) != "null" {
		t.Fatalf("parse error id must be null, got %s", resps[0].ID)
	}
	if resps[1].Error != nil || !strings.Contains(string(resps[1].ID), "7") {
		t.Fatalf("second response must be the ping result, got %+v", resps[1])
	}
}

func TestServerRecoversFromMalformedContentLength(t *testing.T) {
	good := frame(`{"jsonrpc":"2.0","id":3,"method":"ping"}`)
	cases := map[string]string{
		"non-numeric": "Content-Length: abc\r\n\r\n",
		"negative":    "Content-Length: -12\r\n\r\n",
		"missing":     "Content-Type: application/vscode-jsonrpc; charset=utf-8\r\n\r\n",
	}
	for name, bad := range cases {
		t.Run(name, func(t *testing.T) {
			var out bytes.Buffer
			srv := NewServer(strings.NewReader(bad+good), &out, io.Discard)
			srv.Handle("ping", func(params json.RawMessage) (any, error) {
				return "pong", nil
			})
			if err := srv.Serve(); err != nil {
				t.Fatalf("Serve: %v", err)
			}
			resps := decodeFrames(t, out.String())
			if len(resps) != 2 {
				t.Fatalf("expected parse-error + pong, got %d responses: %s", len(resps), out.String())
			}
			if resps[0].Error == nil || resps[0].Error.Code != -32700 {
				t.Fatalf("first response must be -32700, got %+v", resps[0])
			}
			if resps[1].Error != nil {
				t.Fatalf("valid frame after malformed header must succeed, got %+v", resps[1])
			}
		})
	}
}

func TestServerReturnsCleanlyOnEOF(t *testing.T) {
	var out bytes.Buffer
	srv := NewServer(strings.NewReader(""), &out, io.Discard)
	if err := srv.Serve(); err != nil {
		t.Fatalf("Serve on empty input: %v", err)
	}
	if out.Len() != 0 {
		t.Fatalf("no responses expected on EOF, got %q", out.String())
	}
}

func TestServiceShutdownRejectsRequestsUntilExit(t *testing.T) {
	dir := t.TempDir()
	uri := "file://" + dir

	input := lspRequest(1, "initialize", map[string]string{"rootUri": uri})
	input += lspRequest(2, "shutdown", nil)
	input += lspRequest(3, "textDocument/documentSymbol", map[string]any{
		"textDocument": map[string]string{"uri": uri + "/main.go"},
	})
	input += lspNotify("exit", struct{}{})
	// After exit the server has terminated: this request must never
	// be answered.
	input += lspRequest(4, "textDocument/documentSymbol", map[string]any{
		"textDocument": map[string]string{"uri": uri + "/main.go"},
	})

	var out bytes.Buffer
	svc := NewService(nil)
	srv := NewServer(strings.NewReader(input), &out, io.Discard)
	svc.Register(srv)
	if err := srv.Serve(); err != nil {
		t.Fatalf("Serve must terminate cleanly on exit, got %v", err)
	}

	if !svc.IsShutdown() {
		t.Fatal("shutdown flag must be set after a shutdown request")
	}
	if !svc.HasExited() {
		t.Fatal("exit flag must be set after the exit notification")
	}

	resps := decodeFrames(t, out.String())
	if len(resps) != 3 {
		t.Fatalf("expected responses for ids 1,2,3 only (exit ends serving), got %d: %s", len(resps), out.String())
	}
	for _, resp := range resps {
		if string(resp.ID) == "4" {
			t.Fatalf("request after exit must not be answered: %+v", resp)
		}
	}
	if resps[2].Error == nil || resps[2].Error.Code != -32600 {
		t.Fatalf("request after shutdown must be rejected with -32600, got %+v", resps[2])
	}
	if resps[1].Error != nil {
		t.Fatalf("shutdown must succeed, got %+v", resps[1])
	}
}

func TestServiceHandlersAfterShutdownReturnInvalidRequest(t *testing.T) {
	svc := NewService(nil)
	if _, err := svc.handleShutdown(nil); err != nil {
		t.Fatalf("handleShutdown: %v", err)
	}
	if !svc.IsShutdown() {
		t.Fatal("shutdown flag not set")
	}
	params, _ := json.Marshal(map[string]any{
		"textDocument": map[string]string{"uri": "file:///repo/main.go"},
	})
	_, err := svc.handleDocumentSymbol(params)
	var coded *rpcCodedError
	if !errors.As(err, &coded) || coded.Code != -32600 {
		t.Fatalf("documentSymbol after shutdown must fail with -32600, got %v", err)
	}
	// A repeated shutdown stays idempotent.
	if _, err := svc.handleShutdown(nil); err != nil {
		t.Fatalf("repeated shutdown: %v", err)
	}
}

func TestURIToPathUnescapesPercentSequences(t *testing.T) {
	cases := []struct {
		uri  string
		want string
	}{
		{"file:///repo/my%20file.go", "/repo/my file.go"},
		{"file:///repo/a%2Fb.go", "/repo/a/b.go"},
		{"file:///repo/%E2%9C%93.go", "/repo/✓.go"},
		{"file://localhost/repo/a.go", "/repo/a.go"},
		{"file:///repo/plain.go", "/repo/plain.go"},
		// Malformed escape: left untouched instead of failing.
		{"file:///repo/bad%zz.go", "/repo/bad%zz.go"},
		// Plain paths pass through unchanged.
		{"/repo/plain.go", "/repo/plain.go"},
		{"relative/path.go", "relative/path.go"},
	}
	for _, tc := range cases {
		if got := uriToPath(tc.uri); got != tc.want {
			t.Errorf("uriToPath(%q) = %q, want %q", tc.uri, got, tc.want)
		}
	}
}

func TestPathToURIEscapesAndRoundTrips(t *testing.T) {
	if got, want := pathToURI("my file.go", "/repo"), "file:///repo/my%20file.go"; got != want {
		t.Fatalf("pathToURI escaped = %q, want %q", got, want)
	}
	if got, want := pathToURI("a.go", "/repo/"), "file:///repo/a.go"; got != want {
		t.Fatalf("pathToURI trailing-slash root = %q, want %q", got, want)
	}
	root := filepath.Join(string(filepath.Separator), "repo")
	uri := pathToURI(filepath.Join("sub", "my file.go"), root)
	if got, want := uriToPath(uri), filepath.Join(root, "sub", "my file.go"); got != want {
		t.Fatalf("round trip %q -> %q, want %q", uri, got, want)
	}
}

func TestRelativeToEnforcesSeparatorBoundary(t *testing.T) {
	cases := []struct {
		abs, root, want string
	}{
		{"/repo/a/b.go", "/repo", "a/b.go"},
		{"/repo/a.go", "/repo/", "a.go"},
		// /repo2 shares the "/repo" string prefix but is not inside /repo.
		{"/repo2/a.go", "/repo", "/repo2/a.go"},
		{"/repo2", "/repo", "/repo2"},
		{"/other/a.go", "/repo", "/other/a.go"},
		{"/repo/../repo2/a.go", "/repo", "/repo2/a.go"},
		{"/repo", "/repo", "."},
		{"/repo/a.go", "", "/repo/a.go"},
		{"a.go", "", "a.go"},
	}
	for _, tc := range cases {
		if got := relativeTo(tc.abs, tc.root); got != tc.want {
			t.Errorf("relativeTo(%q, %q) = %q, want %q", tc.abs, tc.root, got, tc.want)
		}
	}
}

func TestSymbolNameAtPositionIsColumnAware(t *testing.T) {
	svc := &Service{
		idx: &model.Index{Files: []model.FileSummary{{
			Path: "main.go",
			Symbols: []model.Symbol{
				{Name: "Alpha", Kind: "function_definition", StartLine: 1, EndLine: 3},
				{Name: "Beta", Kind: "function_definition", StartLine: 5, EndLine: 7},
			},
			References: []model.Reference{
				// 1-based columns: "\tAlpha()" -> Alpha spans model cols 2..7,
				// i.e. LSP characters 1..5.
				{Name: "Alpha", Kind: "reference.call", StartLine: 3, EndLine: 3, StartColumn: 2, EndColumn: 7},
				{Name: "Beta", Kind: "reference.call", StartLine: 3, EndLine: 3, StartColumn: 9, EndColumn: 13},
			},
		}}},
	}

	cases := []struct {
		line, col int
		want      string
		why       string
	}{
		{3, 1, "Alpha", "first character of Alpha reference"},
		{3, 5, "Alpha", "last character of Alpha reference"},
		{3, 8, "Beta", "first character of Beta reference on same line"},
		{3, 11, "Beta", "last character of Beta reference"},
		{3, 12, "", "just past Beta (end-exclusive)"},
		{3, 0, "", "tab before Alpha"},
		{3, 6, "", "gap between the two references"},
		{3, 13, "", "beyond Beta"},
		{5, 0, "Beta", "definition line of Beta"},
		{4, 0, "", "line with no symbol or reference"},
		{6, 0, "", "interior line of Beta with no reference must not resolve to Beta"},
	}
	for _, tc := range cases {
		if got := svc.symbolNameAtPosition("main.go", tc.line, tc.col); got != tc.want {
			t.Errorf("symbolNameAtPosition(line=%d, col=%d) = %q, want %q (%s)", tc.line, tc.col, got, tc.want, tc.why)
		}
	}
	if got := svc.symbolNameAtPosition("missing.go", 3, 1); got != "" {
		t.Fatalf("unknown file must not resolve, got %q", got)
	}
}

func TestRPCResponseWireEncoding(t *testing.T) {
	ok, err := json.Marshal(rpcResponse{JSONRPC: "2.0", ID: json.RawMessage("1")})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(ok), `"result":null`) {
		t.Fatalf("success response with nil result must carry \"result\":null, got %s", ok)
	}

	failResp, err := json.Marshal(rpcResponse{JSONRPC: "2.0", ID: json.RawMessage("2"), Error: &rpcError{Code: -32600, Message: "x"}})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(failResp), `"result"`) {
		t.Fatalf("error response must omit result, got %s", failResp)
	}
	if !strings.Contains(string(failResp), `"error"`) {
		t.Fatalf("error response must carry error, got %s", failResp)
	}

	val, err := json.Marshal(rpcResponse{JSONRPC: "2.0", ID: json.RawMessage("3"), Result: map[string]int{"a": 1}})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(val), `"result":{"a":1}`) {
		t.Fatalf("non-nil result must be serialized, got %s", val)
	}

	// End-to-end: a handler returning nil yields "result":null on the wire.
	var out bytes.Buffer
	srv := NewServer(strings.NewReader(frame(`{"jsonrpc":"2.0","id":9,"method":"nothing"}`)), &out, io.Discard)
	srv.Handle("nothing", func(params json.RawMessage) (any, error) { return nil, nil })
	if err := srv.Serve(); err != nil {
		t.Fatalf("Serve: %v", err)
	}
	if !strings.Contains(out.String(), `"result":null`) {
		t.Fatalf("wire response for nil handler result must contain \"result\":null, got %s", out.String())
	}
}

func TestServerOnNotifyPanicIsRecovered(t *testing.T) {
	input := frame(`{"jsonrpc":"2.0","method":"boom","params":{}}`) +
		frame(`{"jsonrpc":"2.0","id":5,"method":"ping"}`)
	var out, logBuf bytes.Buffer
	srv := NewServer(strings.NewReader(input), &out, &logBuf)
	srv.OnNotify("boom", func(params json.RawMessage) { panic("kaboom") })
	srv.Handle("ping", func(params json.RawMessage) (any, error) { return "pong", nil })

	if err := srv.Serve(); err != nil {
		t.Fatalf("Serve must survive a panicking notification, got %v", err)
	}
	if !strings.Contains(logBuf.String(), "notification handler panic: kaboom") {
		t.Fatalf("panic must be logged, got %q", logBuf.String())
	}
	resps := decodeFrames(t, out.String())
	if len(resps) != 1 || resps[0].Error != nil {
		t.Fatalf("expected one successful ping response and no notification reply, got %s", out.String())
	}
}

func TestServiceShutdownAndExitStopProxyManager(t *testing.T) {
	cases := map[string]func(svc *Service){
		"shutdown": func(svc *Service) {
			if _, err := svc.handleShutdown(nil); err != nil {
				t.Fatalf("handleShutdown: %v", err)
			}
		},
		"exit": func(svc *Service) { svc.handleExit(nil) },
	}
	for name, invoke := range cases {
		t.Run(name, func(t *testing.T) {
			var logBuf bytes.Buffer
			mgr := proxy.NewManager(slog.New(slog.NewTextHandler(&logBuf, nil)))
			mgr.Register(&proxy.Backend{Lang: "go"})
			svc := NewService(mgr)
			invoke(svc)
			if !strings.Contains(logBuf.String(), "shutting down backend") {
				t.Fatalf("%s must call proxyMgr.Shutdown, log was %q", name, logBuf.String())
			}
		})
	}
}

func TestSymbolNameAtPositionUsesSourceToken(t *testing.T) {
	dir := t.TempDir()
	src := "package sample\n\nfunc Alpha() {}\n\nfunc Beta() { Alpha() }\n"
	if err := os.WriteFile(filepath.Join(dir, "main.go"), []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}
	svc := &Service{
		rootPath: dir,
		idx: &model.Index{Files: []model.FileSummary{{
			Path: "main.go",
			Symbols: []model.Symbol{
				{Name: "Alpha", Kind: "function_definition", StartLine: 3, EndLine: 3},
				{Name: "Beta", Kind: "function_definition", StartLine: 5, EndLine: 5},
			},
			References: []model.Reference{
				{Name: "Alpha", Kind: "reference.call", StartLine: 5, EndLine: 5, StartColumn: 16, EndColumn: 21},
			},
		}}},
	}
	// Line 5 is "func Beta() { Alpha() }": Beta at LSP chars 5..8,
	// Alpha at 15..19.
	cases := []struct {
		line, col int
		want      string
	}{
		{5, 6, "Beta"},
		{5, 16, "Alpha"},
		{5, 0, ""},  // "func" keyword
		{5, 13, ""}, // "{" between the identifiers
		{3, 6, "Alpha"},
	}
	for _, tc := range cases {
		if got := svc.symbolNameAtPosition("main.go", tc.line, tc.col); got != tc.want {
			t.Errorf("symbolNameAtPosition(line=%d, col=%d) = %q, want %q", tc.line, tc.col, got, tc.want)
		}
	}
}
