package proxy

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"sync"
	"testing"
)

func TestReadLSPMessageRejectsInvalidContentLength(t *testing.T) {
	cases := map[string]string{
		"negative":  "Content-Length: -5\r\n\r\n{}",
		"zero":      "Content-Length: 0\r\n\r\n{}",
		"non-numer": "Content-Length: abc\r\n\r\n{}",
		"oversized": fmt.Sprintf("Content-Length: %d\r\n\r\n", int64(maxLSPMessageBytes)+1),
		"huge":      "Content-Length: 99999999999999999999\r\n\r\n",
	}
	for name, input := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := readLSPMessage(strings.NewReader(input)); err == nil {
				t.Fatal("expected error for invalid Content-Length")
			}
		})
	}
}

func TestBackendRequestSkipsInterleavedNotifications(t *testing.T) {
	clientRead, serverWrite := io.Pipe()
	serverRead, clientWrite := io.Pipe()

	b := &Backend{
		Name:   "test",
		stdin:  clientWrite,
		stdout: clientRead,
		ready:  make(chan struct{}),
	}
	close(b.ready)

	go func() {
		msg, err := readLSPMessage(serverRead)
		if err != nil {
			return
		}
		_ = writeLSPMessage(serverWrite, map[string]any{
			"jsonrpc": "2.0",
			"method":  "window/logMessage",
			"params":  map[string]string{"message": "one"},
		})
		_ = writeLSPMessage(serverWrite, map[string]any{
			"jsonrpc": "2.0",
			"method":  "textDocument/publishDiagnostics",
			"params":  map[string]any{},
		})
		_ = writeLSPMessage(serverWrite, map[string]any{
			"jsonrpc": "2.0",
			"id":      json.RawMessage(msg.ID),
			"result":  map[string]string{"name": "mock-server"},
		})
	}()

	result, err := b.Request("initialize", json.RawMessage(`{}`))
	if err != nil {
		t.Fatalf("Request error: %v", err)
	}
	var res map[string]string
	if err := json.Unmarshal(result, &res); err != nil {
		t.Fatalf("unmarshal result: %v", err)
	}
	if res["name"] != "mock-server" {
		t.Errorf("result.name = %q, want mock-server", res["name"])
	}
}

func TestBackendConcurrentRequests(t *testing.T) {
	const n = 20
	clientRead, serverWrite := io.Pipe()
	serverRead, clientWrite := io.Pipe()

	b := &Backend{
		Name:   "test",
		stdin:  clientWrite,
		stdout: clientRead,
		ready:  make(chan struct{}),
	}
	close(b.ready)

	// Mock server: echo each request's params back as its result.
	go func() {
		br := bufio.NewReader(serverRead)
		for i := 0; i < n; i++ {
			msg, err := readLSPMessage(br)
			if err != nil {
				return
			}
			if err := writeLSPMessage(serverWrite, map[string]any{
				"jsonrpc": "2.0",
				"method":  "window/logMessage",
				"params":  map[string]string{},
			}); err != nil {
				return
			}
			if err := writeLSPMessage(serverWrite, map[string]any{
				"jsonrpc": "2.0",
				"id":      json.RawMessage(msg.ID),
				"result":  msg.Params,
			}); err != nil {
				return
			}
		}
	}()

	var wg sync.WaitGroup
	errs := make(chan error, n)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			params := json.RawMessage(fmt.Sprintf(`{"n":%d}`, i))
			res, err := b.Request("test/echo", params)
			if err != nil {
				errs <- err
				return
			}
			if string(res) != string(params) {
				errs <- fmt.Errorf("request %d: got result %s, want %s", i, res, params)
			}
		}(i)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Error(err)
	}
}

func TestBackendRequestReturnsInitError(t *testing.T) {
	initErr := fmt.Errorf("init failed")
	b := &Backend{Name: "test", ready: make(chan struct{}), initErr: initErr}
	close(b.ready)

	if _, err := b.Request("textDocument/hover", nil); err == nil {
		t.Error("Request: expected init error")
	}
	if err := b.Notify("initialized", nil); err == nil {
		t.Error("Notify: expected init error")
	}
}

func TestBackendSendReceive(t *testing.T) {
	clientRead, serverWrite := io.Pipe()
	serverRead, clientWrite := io.Pipe()

	b := &Backend{
		Name:   "test",
		stdin:  clientWrite,
		stdout: clientRead,
		ready:  make(chan struct{}),
	}
	close(b.ready)

	go func() {
		msg, err := readLSPMessage(serverRead)
		if err != nil {
			return
		}
		resp := map[string]any{
			"jsonrpc": "2.0",
			"id":      json.RawMessage(msg.ID),
			"result":  map[string]string{"name": "mock-server"},
		}
		writeLSPMessage(serverWrite, resp)
	}()

	result, err := b.Request("initialize", json.RawMessage(`{}`))
	if err != nil {
		t.Fatalf("Request error: %v", err)
	}

	var res map[string]string
	if err := json.Unmarshal(result, &res); err != nil {
		t.Fatalf("unmarshal result: %v", err)
	}
	if res["name"] != "mock-server" {
		t.Errorf("result.name = %q, want mock-server", res["name"])
	}
}

func TestBackendNotify(t *testing.T) {
	_, serverWrite := io.Pipe()
	serverRead, clientWrite := io.Pipe()

	b := &Backend{
		Name:  "test",
		stdin: clientWrite,
		ready: make(chan struct{}),
	}
	close(b.ready)

	errCh := make(chan error, 1)
	go func() {
		errCh <- b.Notify("textDocument/didSave", json.RawMessage(`{"textDocument":{"uri":"file:///test.go"}}`))
	}()

	msg, err := readLSPMessage(serverRead)
	if err != nil {
		t.Fatalf("readLSPMessage: %v", err)
	}
	if msg.Method != "textDocument/didSave" {
		t.Errorf("method = %q, want textDocument/didSave", msg.Method)
	}

	if err := <-errCh; err != nil {
		t.Fatalf("Notify error: %v", err)
	}
	_ = serverWrite
}
