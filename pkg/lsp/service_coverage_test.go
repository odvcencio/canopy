package lsp

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"m31labs.dev/canopy/pkg/socket"
)

// covGoSource is the Go fixture. Line numbers (1-based):
//
//	6  func Greet(...) declaration (LSP line 6, character 5 is on "Greet")
//	13 fmt.Println(Greet(g.Name)) call site (LSP line 12, character 13)
const covGoSource = `package main

import "fmt"

type Greeter struct{ Name string }

func Greet(name string) string {
	return fmt.Sprintf("hi %s", name)
}

func main() {
	g := Greeter{Name: "x"}
	fmt.Println(Greet(g.Name))
}
`

const covPySource = `def compute(x):
    return x * 2


class Widget:
    def render(self):
        return compute(3)
`

// covBuffer is a goroutine-safe sink for server output.
type covBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *covBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *covBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// covResponse is a decoded JSON-RPC response frame.
type covResponse struct {
	ID     json.RawMessage `json:"id"`
	Result json.RawMessage `json:"result"`
	Error  *covError       `json:"error"`
}

type covError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

// covParseFrames decodes every complete Content-Length framed response in out.
// Incomplete trailing frames are ignored so callers can poll.
func covParseFrames(out string) ([]covResponse, error) {
	var frames []covResponse
	rest := out
	for {
		sep := strings.Index(rest, "\r\n\r\n")
		if sep < 0 {
			return frames, nil
		}
		n := -1
		for _, line := range strings.Split(rest[:sep], "\r\n") {
			name, value, ok := strings.Cut(line, ":")
			if ok && strings.EqualFold(strings.TrimSpace(name), "Content-Length") {
				v, err := strconv.Atoi(strings.TrimSpace(value))
				if err != nil {
					return nil, err
				}
				n = v
			}
		}
		if n < 0 {
			return nil, fmt.Errorf("frame without Content-Length: %q", rest[:sep])
		}
		start := sep + 4
		if len(rest) < start+n {
			return frames, nil
		}
		var resp covResponse
		if err := json.Unmarshal([]byte(rest[start:start+n]), &resp); err != nil {
			return nil, err
		}
		frames = append(frames, resp)
		rest = rest[start+n:]
	}
}

func covFrame(body string) string {
	return fmt.Sprintf("Content-Length: %d\r\n\r\n%s", len(body), body)
}

func covRequestFrame(id int, method string, params any) string {
	body, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": id, "method": method, "params": params})
	return covFrame(string(body))
}

func covNotifyFrame(method string, params any) string {
	body, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "method": method, "params": params})
	return covFrame(string(body))
}

// covWorkspace writes the Go and Python fixtures into a fresh temp dir.
func covWorkspace(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "main.go"), []byte(covGoSource), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "helper.py"), []byte(covPySource), 0o644); err != nil {
		t.Fatal(err)
	}
	return dir
}

func covFileURI(dir, rel string) string {
	return "file://" + filepath.Join(dir, rel)
}

// covSocketDir points XDG_RUNTIME_DIR at a short temp dir so the Unix
// socket path stays under the sun_path length limit.
func covSocketDir(t *testing.T) {
	t.Helper()
	dir, err := os.MkdirTemp("", "cov")
	if err != nil {
		t.Fatal(err)
	}
	// Registered first so it runs last, after the server has stopped.
	t.Cleanup(func() { os.RemoveAll(dir) })
	t.Setenv("XDG_RUNTIME_DIR", dir)
}

// covHarness drives a Service through a Server over an in-memory pipe.
type covHarness struct {
	t        *testing.T
	svc      *Service
	pw       *io.PipeWriter
	out      *covBuffer
	done     chan error
	nextID   int
	finished bool
}

func covStartHarness(t *testing.T) *covHarness {
	t.Helper()
	pr, pw := io.Pipe()
	h := &covHarness{
		t:      t,
		svc:    NewService(nil),
		pw:     pw,
		out:    &covBuffer{},
		done:   make(chan error, 1),
		nextID: 1,
	}
	srv := NewServer(pr, h.out, io.Discard)
	h.svc.Register(srv)
	go func() { h.done <- srv.Serve() }()

	t.Cleanup(func() {
		h.svc.stopSocket()
		if !h.finished {
			pw.Close()
			select {
			case <-h.done:
			case <-time.After(5 * time.Second):
				t.Error("server did not terminate")
			}
		}
	})
	return h
}

func (h *covHarness) send(frame string) {
	h.t.Helper()
	if h.finished {
		h.t.Fatal("cannot send after server exit")
	}
	if _, err := io.WriteString(h.pw, frame); err != nil {
		h.t.Fatalf("write frame: %v", err)
	}
}

// call sends a request and waits for its response.
func (h *covHarness) call(method string, params any) covResponse {
	h.t.Helper()
	id := h.nextID
	h.nextID++
	h.send(covRequestFrame(id, method, params))
	return h.awaitResponse(id)
}

func (h *covHarness) awaitResponse(id int) covResponse {
	h.t.Helper()
	want := strconv.Itoa(id)
	deadline := time.Now().Add(10 * time.Second)
	for {
		frames, err := covParseFrames(h.out.String())
		if err != nil {
			h.t.Fatalf("parse server output: %v", err)
		}
		for _, f := range frames {
			if string(f.ID) == want {
				return f
			}
		}
		if time.Now().After(deadline) {
			h.t.Fatalf("timed out waiting for response %d; output: %s", id, h.out.String())
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func (h *covHarness) notify(method string, params any) {
	h.t.Helper()
	h.send(covNotifyFrame(method, params))
}

// exit sends the exit notification and waits for Serve to return.
func (h *covHarness) exit() {
	h.t.Helper()
	h.notify("exit", nil)
	h.wait()
}

func (h *covHarness) wait() {
	h.t.Helper()
	select {
	case err := <-h.done:
		h.finished = true
		if err != nil {
			h.t.Fatalf("Serve returned error: %v", err)
		}
	case <-time.After(10 * time.Second):
		h.t.Fatal("server did not terminate after exit")
	}
}

// covOK fails the test if r carries a JSON-RPC error.
func covOK(t *testing.T, r covResponse) covResponse {
	t.Helper()
	if r.Error != nil {
		t.Fatalf("unexpected error response: code=%d message=%s", r.Error.Code, r.Error.Message)
	}
	return r
}

// covErrCode fails the test unless r is an error response with code.
func covErrCode(t *testing.T, r covResponse, code int) {
	t.Helper()
	if r.Error == nil {
		t.Fatalf("expected error code %d, got result %s", code, r.Result)
	}
	if r.Error.Code != code {
		t.Fatalf("error code = %d (%s), want %d", r.Error.Code, r.Error.Message, code)
	}
}

func covContains(t *testing.T, r covResponse, sub string) {
	t.Helper()
	if !strings.Contains(string(r.Result), sub) {
		t.Fatalf("result %s does not contain %q", r.Result, sub)
	}
}

func covIsNull(r covResponse) bool {
	s := strings.TrimSpace(string(r.Result))
	return s == "" || s == "null"
}

func covPosition(line, character int) map[string]int {
	return map[string]int{"line": line, "character": character}
}

func covTextDocument(uri string) map[string]string {
	return map[string]string{"uri": uri}
}

// covDialSocket retries the socket dial until the server has bound it.
func covDialSocket(t *testing.T, root string) *socket.Client {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		c, err := socket.Dial(root)
		if err == nil {
			t.Cleanup(func() { c.Close() })
			return c
		}
		if time.Now().After(deadline) {
			t.Fatalf("socket never became ready: %v", err)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// covExpectDialFails asserts the socket has been torn down.
func covExpectDialFails(t *testing.T, root string) {
	t.Helper()
	if c, err := socket.Dial(root); err == nil {
		c.Close()
		t.Fatal("socket still accepting connections after teardown")
	}
}

func TestCovLifecycleDocumentAndWorkspaceQueries(t *testing.T) {
	dir := covWorkspace(t)
	h := covStartHarness(t)
	goURI := covFileURI(dir, "main.go")
	pyURI := covFileURI(dir, "helper.py")

	init := covOK(t, h.call("initialize", map[string]any{"rootUri": covFileURI(dir, "")}))
	covContains(t, init, `"renameProvider":true`)
	covContains(t, init, `"canopyls"`)
	h.notify("initialized", map[string]any{})

	ds := covOK(t, h.call("textDocument/documentSymbol", map[string]any{"textDocument": covTextDocument(goURI)}))
	covContains(t, ds, `"Greet"`)
	covContains(t, ds, `"Greeter"`)

	ws := covOK(t, h.call("workspace/symbol", map[string]any{"query": "greet"}))
	covContains(t, ws, `"Greet"`)
	wsAll := covOK(t, h.call("workspace/symbol", map[string]any{"query": ""}))
	covContains(t, wsAll, `"Greet"`)

	covOK(t, h.call("textDocument/documentSymbol", map[string]any{"textDocument": covTextDocument(pyURI)}))
	covOK(t, h.call("workspace/symbol", map[string]any{"query": "widget"}))

	covOK(t, h.call("textDocument/definition", map[string]any{
		"textDocument": covTextDocument(goURI),
		"position":     covPosition(12, 13),
	}))
	covOK(t, h.call("textDocument/references", map[string]any{
		"textDocument": covTextDocument(goURI),
		"position":     covPosition(6, 5),
	}))

	hover := covOK(t, h.call("textDocument/hover", map[string]any{
		"textDocument": covTextDocument(goURI),
		"position":     covPosition(6, 5),
	}))
	covContains(t, hover, "Greet")

	// A position on the package keyword resolves to nothing.
	none := covOK(t, h.call("textDocument/hover", map[string]any{
		"textDocument": covTextDocument(goURI),
		"position":     covPosition(0, 0),
	}))
	if !covIsNull(none) {
		t.Errorf("hover on keyword = %s, want null", none.Result)
	}

	rename := covOK(t, h.call("textDocument/rename", map[string]any{
		"textDocument": covTextDocument(goURI),
		"position":     covPosition(6, 5),
		"newName":      "Salute",
	}))
	covContains(t, rename, `"changes"`)
	covContains(t, rename, `"Salute"`)

	// Document sync notifications are forwarded only when a proxy is
	// configured; without one they must be accepted silently.
	h.notify("textDocument/didOpen", map[string]any{"textDocument": map[string]any{
		"uri": goURI, "languageId": "go", "version": 1, "text": covGoSource,
	}})
	h.notify("textDocument/didChange", map[string]any{
		"textDocument":   map[string]any{"uri": goURI, "version": 2},
		"contentChanges": []map[string]string{{"text": covGoSource}},
	})
	h.notify("textDocument/didSave", map[string]any{"textDocument": covTextDocument(goURI)})
	h.notify("textDocument/didClose", map[string]any{"textDocument": covTextDocument(goURI)})

	ds2 := covOK(t, h.call("textDocument/documentSymbol", map[string]any{"textDocument": covTextDocument(goURI)}))
	covContains(t, ds2, `"Greet"`)

	shutdown := covOK(t, h.call("shutdown", nil))
	if !covIsNull(shutdown) {
		t.Errorf("shutdown result = %s, want null", shutdown.Result)
	}
	if !h.svc.IsShutdown() {
		t.Error("IsShutdown() = false after shutdown request")
	}
	if h.svc.HasExited() {
		t.Error("HasExited() = true before exit notification")
	}

	h.exit()
	if !h.svc.HasExited() {
		t.Error("HasExited() = false after exit notification")
	}
}

func TestCovRequestsBeforeInitializeAreEmpty(t *testing.T) {
	h := covStartHarness(t)

	ds := covOK(t, h.call("textDocument/documentSymbol", map[string]any{
		"textDocument": covTextDocument("file:///nowhere/main.go"),
	}))
	if s := strings.TrimSpace(string(ds.Result)); s != "[]" {
		t.Errorf("documentSymbol before init = %s, want []", s)
	}
	ws := covOK(t, h.call("workspace/symbol", map[string]any{"query": "x"}))
	if s := strings.TrimSpace(string(ws.Result)); s != "[]" {
		t.Errorf("workspace/symbol before init = %s, want []", s)
	}
	def := covOK(t, h.call("textDocument/definition", map[string]any{
		"textDocument": covTextDocument("file:///nowhere/main.go"),
		"position":     covPosition(0, 0),
	}))
	if !covIsNull(def) {
		t.Errorf("definition before init = %s, want null", def.Result)
	}

	// initialized without a root URI or path: buildIndex has nothing to do.
	covOK(t, h.call("initialize", map[string]any{}))
	h.notify("initialized", map[string]any{})
	ws2 := covOK(t, h.call("workspace/symbol", map[string]any{"query": "x"}))
	if s := strings.TrimSpace(string(ws2.Result)); s != "[]" {
		t.Errorf("workspace/symbol without root = %s, want []", s)
	}

	covOK(t, h.call("shutdown", nil))
	h.exit()
}

func TestCovInitializeRootPathFallback(t *testing.T) {
	dir := covWorkspace(t)
	h := covStartHarness(t)

	// No rootUri: the service must fall back to rootPath.
	covOK(t, h.call("initialize", map[string]any{"rootPath": dir}))
	h.notify("initialized", map[string]any{})

	ws := covOK(t, h.call("workspace/symbol", map[string]any{"query": "Greet"}))
	covContains(t, ws, `"Greet"`)

	covOK(t, h.call("shutdown", nil))
	h.exit()
}

func TestCovPostShutdownRequestsAreRejected(t *testing.T) {
	dir := covWorkspace(t)
	h := covStartHarness(t)
	goURI := covFileURI(dir, "main.go")

	covOK(t, h.call("initialize", map[string]any{"rootUri": covFileURI(dir, "")}))
	h.notify("initialized", map[string]any{})
	covOK(t, h.call("shutdown", nil))

	// Every request other than a repeated shutdown must get -32600.
	rejected := []struct {
		method string
		params any
	}{
		{"initialize", map[string]any{"rootUri": covFileURI(dir, "")}},
		{"textDocument/documentSymbol", map[string]any{"textDocument": covTextDocument(goURI)}},
		{"workspace/symbol", map[string]any{"query": "Greet"}},
		{"textDocument/definition", map[string]any{"textDocument": covTextDocument(goURI), "position": covPosition(12, 13)}},
		{"textDocument/references", map[string]any{"textDocument": covTextDocument(goURI), "position": covPosition(6, 5)}},
		{"textDocument/hover", map[string]any{"textDocument": covTextDocument(goURI), "position": covPosition(6, 5)}},
		{"textDocument/rename", map[string]any{"textDocument": covTextDocument(goURI), "position": covPosition(6, 5), "newName": "X"}},
	}
	for _, tc := range rejected {
		covErrCode(t, h.call(tc.method, tc.params), -32600)
	}

	// A repeated shutdown is still accepted.
	again := covOK(t, h.call("shutdown", nil))
	if !covIsNull(again) {
		t.Errorf("repeated shutdown result = %s, want null", again.Result)
	}

	// Notifications after shutdown are dropped without a reply.
	h.notify("textDocument/didOpen", map[string]any{"textDocument": covTextDocument(goURI)})

	h.exit()
	if !h.svc.IsShutdown() || !h.svc.HasExited() {
		t.Errorf("state after exit: shutdown=%v exited=%v", h.svc.IsShutdown(), h.svc.HasExited())
	}
}

func TestCovExitWithoutShutdownStopsSocket(t *testing.T) {
	dir := covWorkspace(t)
	covSocketDir(t)
	h := covStartHarness(t)

	covOK(t, h.call("initialize", map[string]any{"rootUri": covFileURI(dir, "")}))
	h.notify("initialized", map[string]any{})
	// The request round-trip guarantees buildIndex has started the socket.
	covOK(t, h.call("workspace/symbol", map[string]any{"query": "Greet"}))
	c := covDialSocket(t, dir)
	if _, err := c.Call("feeds", nil); err != nil {
		t.Fatalf("feeds before exit: %v", err)
	}

	h.exit()
	if h.svc.IsShutdown() {
		t.Error("IsShutdown() = true without a shutdown request")
	}
	if !h.svc.HasExited() {
		t.Error("HasExited() = false after exit")
	}
	covExpectDialFails(t, dir)
}

func TestCovSocketQueriesAndShutdownTeardown(t *testing.T) {
	dir := covWorkspace(t)
	covSocketDir(t)
	h := covStartHarness(t)

	covOK(t, h.call("initialize", map[string]any{"rootUri": covFileURI(dir, "")}))
	h.notify("initialized", map[string]any{})
	covOK(t, h.call("textDocument/documentSymbol", map[string]any{
		"textDocument": covTextDocument(covFileURI(dir, "main.go")),
	}))

	c := covDialSocket(t, dir)

	if _, err := c.Call("feeds", nil); err != nil {
		t.Errorf("feeds: %v", err)
	}

	refs, err := c.Call("refs", map[string]string{"symbol": "Greet"})
	if err != nil {
		t.Errorf("refs: %v", err)
	}
	if s := strings.TrimSpace(string(refs)); s != "null" && !strings.HasPrefix(s, "[") {
		t.Errorf("refs result = %s, want array", s)
	}
	if _, err := c.Call("refs", map[string]string{}); err == nil || !strings.Contains(err.Error(), "symbol required") {
		t.Errorf("refs without symbol: err=%v, want 'symbol required'", err)
	}

	blame, err := c.Call("blame", map[string]string{"file": "main.go"})
	if err != nil {
		t.Errorf("blame: %v", err)
	}
	if s := strings.TrimSpace(string(blame)); s != "null" && !strings.HasPrefix(s, "[") {
		t.Errorf("blame result = %s, want array", s)
	}
	if _, err := c.Call("blame", map[string]string{}); err == nil || !strings.Contains(err.Error(), "file required") {
		t.Errorf("blame without file: err=%v, want 'file required'", err)
	}

	impact, err := c.Call("impact", map[string]string{"symbol": "Greet"})
	if err != nil {
		t.Errorf("impact: %v", err)
	}
	if !strings.Contains(string(impact), `"symbol":"Greet"`) {
		t.Errorf("impact result = %s, want symbol Greet", impact)
	}
	if _, err := c.Call("impact", map[string]string{}); err == nil || !strings.Contains(err.Error(), "symbol required") {
		t.Errorf("impact without symbol: err=%v, want 'symbol required'", err)
	}

	if _, err := c.Call("no-such-method", nil); err == nil || !strings.Contains(err.Error(), "unknown method") {
		t.Errorf("unknown method: err=%v, want 'unknown method'", err)
	}

	// Shutdown tears down the socket server.
	covOK(t, h.call("shutdown", nil))
	covExpectDialFails(t, dir)

	h.exit()
}
