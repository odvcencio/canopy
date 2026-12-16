// Package proxy manages backend LSP server processes and routes requests.
package proxy

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
)

// maxLSPMessageBytes caps the body size accepted from a backend. A
// larger (or negative/zero) Content-Length is rejected instead of being
// used to allocate an unbounded buffer.
const maxLSPMessageBytes = 64 << 20

// Backend represents a running backend LSP server process.
type Backend struct {
	Name         string
	Lang         string
	Command      string
	Args         []string
	Capabilities json.RawMessage

	stdin  io.WriteCloser
	stdout io.Reader
	// stdoutReader is the persistent buffered reader over stdout. It is
	// created once so buffered bytes are never lost between messages.
	stdoutReader *bufio.Reader
	// readMu serializes request/response cycles so that responses are
	// read by the caller that wrote the matching request.
	readMu sync.Mutex
	ready  chan struct{}
	// initErr is set before ready is closed when initialization fails.
	initErr  error
	mu       sync.Mutex
	nextID   atomic.Int64
	process  *exec.Cmd
	killOnce sync.Once
}

type lspMessage struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Params  json.RawMessage `json:"params,omitempty"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *lspError       `json:"error,omitempty"`
}

type lspError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

// waitReady blocks until initialization finishes and returns its error.
func (b *Backend) waitReady() error {
	<-b.ready
	return b.initErr
}

// terminate closes stdin, kills the process and reaps it. It is safe to
// call multiple times and from multiple goroutines.
func (b *Backend) terminate() {
	b.killOnce.Do(func() {
		if b.stdin != nil {
			b.stdin.Close()
		}
		if b.process != nil && b.process.Process != nil {
			b.process.Process.Kill()
			b.process.Wait()
		}
	})
}

// Request sends a JSON-RPC request and waits for the response.
// Server-initiated notifications received while waiting are skipped.
func (b *Backend) Request(method string, params json.RawMessage) (json.RawMessage, error) {
	if err := b.waitReady(); err != nil {
		return nil, fmt.Errorf("backend %s not initialized: %w", b.Name, err)
	}
	id := b.nextID.Add(1)
	req := map[string]any{
		"jsonrpc": "2.0",
		"id":      id,
		"method":  method,
		"params":  params,
	}

	b.readMu.Lock()
	defer b.readMu.Unlock()
	if b.stdoutReader == nil {
		b.stdoutReader = bufio.NewReader(b.stdout)
	}

	b.mu.Lock()
	err := writeLSPMessage(b.stdin, req)
	b.mu.Unlock()
	if err != nil {
		return nil, fmt.Errorf("write to backend %s: %w", b.Name, err)
	}

	want := strconv.FormatInt(id, 10)
	for {
		msg, err := readLSPMessage(b.stdoutReader)
		if err != nil {
			return nil, fmt.Errorf("read from backend %s: %w", b.Name, err)
		}
		if len(msg.ID) == 0 || string(msg.ID) != want {
			// Server-initiated notification (or unrelated message): skip.
			continue
		}
		if msg.Error != nil {
			return nil, fmt.Errorf("backend %s error: %s", b.Name, msg.Error.Message)
		}
		return msg.Result, nil
	}
}

// Notify sends a JSON-RPC notification (no response expected).
func (b *Backend) Notify(method string, params json.RawMessage) error {
	if err := b.waitReady(); err != nil {
		return fmt.Errorf("backend %s not initialized: %w", b.Name, err)
	}
	msg := map[string]any{
		"jsonrpc": "2.0",
		"method":  method,
		"params":  params,
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	return writeLSPMessage(b.stdin, msg)
}

func readLSPMessage(r io.Reader) (lspMessage, error) {
	br, ok := r.(*bufio.Reader)
	if !ok {
		br = bufio.NewReader(r)
	}
	var contentLen int
	for {
		line, err := br.ReadString('\n')
		if err != nil {
			return lspMessage{}, err
		}
		line = strings.TrimSpace(line)
		if line == "" {
			break
		}
		if strings.HasPrefix(line, "Content-Length:") {
			val := strings.TrimSpace(strings.TrimPrefix(line, "Content-Length:"))
			n, err := strconv.Atoi(val)
			if err != nil {
				return lspMessage{}, fmt.Errorf("invalid Content-Length %q: %w", val, err)
			}
			contentLen = n
		}
	}
	if contentLen <= 0 {
		return lspMessage{}, fmt.Errorf("missing or non-positive Content-Length (%d)", contentLen)
	}
	if contentLen > maxLSPMessageBytes {
		return lspMessage{}, fmt.Errorf("Content-Length %d exceeds limit %d", contentLen, maxLSPMessageBytes)
	}
	body := make([]byte, contentLen)
	if _, err := io.ReadFull(br, body); err != nil {
		return lspMessage{}, err
	}
	var msg lspMessage
	if err := json.Unmarshal(body, &msg); err != nil {
		return lspMessage{}, err
	}
	return msg, nil
}

func writeLSPMessage(w io.Writer, msg any) error {
	body, err := json.Marshal(msg)
	if err != nil {
		return err
	}
	header := fmt.Sprintf("Content-Length: %d\r\n\r\n", len(body))
	if _, err := io.WriteString(w, header); err != nil {
		return err
	}
	_, err = w.Write(body)
	return err
}
