// Package socket provides a Unix socket server for CLI client queries
// against the running canopyls LSP server's enriched scope graph.
package socket

import (
	"bufio"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

const defaultIOTimeout = 30 * time.Second

var (
	ioTimeoutMu sync.RWMutex
	ioTimeout   = defaultIOTimeout
)

func currentIOTimeout() time.Duration {
	ioTimeoutMu.RLock()
	defer ioTimeoutMu.RUnlock()
	return ioTimeout
}

func setIOTimeout(d time.Duration) func() {
	ioTimeoutMu.Lock()
	prev := ioTimeout
	ioTimeout = d
	ioTimeoutMu.Unlock()
	return func() {
		ioTimeoutMu.Lock()
		ioTimeout = prev
		ioTimeoutMu.Unlock()
	}
}

// Request is a CLI client query.
type Request struct {
	Method string          `json:"method"`
	Params json.RawMessage `json:"params,omitempty"`
}

// Response is the server's reply.
type Response struct {
	Result any    `json:"result,omitempty"`
	Error  string `json:"error,omitempty"`
}

// Handler processes a socket request.
type Handler func(params json.RawMessage) (any, error)

// Server listens on a Unix socket and dispatches queries to handlers.
type Server struct {
	path     string
	listener net.Listener
	stopped  bool
	handlers map[string]Handler
	logger   *slog.Logger
	mu       sync.RWMutex
	done     chan struct{}
	doneOnce sync.Once
}

// SocketPath computes the socket path for a workspace root.
// The socket lives inside a per-user directory rather than a world-writable
// shared /tmp prefix: $XDG_RUNTIME_DIR/canopy when set and absolute, else
// $UserCacheDir/canopy, else an os.TempDir() subdirectory namespaced by uid.
// The parent directory is created with 0o700 by Start.
func SocketPath(workspaceRoot string) string {
	h := sha256.Sum256([]byte(workspaceRoot))
	name := fmt.Sprintf("canopyls-%x.sock", h[:8])
	if dir := os.Getenv("XDG_RUNTIME_DIR"); dir != "" && filepath.IsAbs(dir) {
		return filepath.Join(dir, "canopy", name)
	}
	if cacheDir, err := os.UserCacheDir(); err == nil && cacheDir != "" {
		return filepath.Join(cacheDir, "canopy", name)
	}
	return filepath.Join(os.TempDir(), fmt.Sprintf("canopy-%d", os.Getuid()), name)
}

// NewServer creates a socket server for the given workspace.
func NewServer(workspaceRoot string, logger *slog.Logger) *Server {
	if logger == nil {
		logger = slog.Default()
	}
	return &Server{
		path:     SocketPath(workspaceRoot),
		handlers: make(map[string]Handler),
		logger:   logger,
		done:     make(chan struct{}),
	}
}

// Handle registers a handler for a method name.
func (s *Server) Handle(method string, h Handler) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.handlers == nil {
		s.handlers = make(map[string]Handler)
	}
	s.handlers[method] = h
}

// Path returns the socket file path.
func (s *Server) Path() string {
	return s.path
}

// Start begins listening on the Unix socket. Non-blocking — serves in a goroutine.
func (s *Server) Start() error {
	if s.logger == nil {
		s.logger = slog.Default()
	}
	// Ensure the per-user parent directory exists with owner-only access.
	if dir := filepath.Dir(s.path); dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return fmt.Errorf("socket dir: %w", err)
		}
		if err := os.Chmod(dir, 0o700); err != nil {
			s.logger.Warn("socket dir chmod failed", "path", dir, "error", err)
		}
	}
	// Remove stale socket
	os.Remove(s.path)

	ln, err := net.Listen("unix", s.path)
	if err != nil {
		return fmt.Errorf("socket listen: %w", err)
	}
	if err := os.Chmod(s.path, 0o600); err != nil {
		ln.Close()
		os.Remove(s.path)
		return fmt.Errorf("socket chmod: %w", err)
	}

	s.mu.Lock()
	if s.stopped {
		s.mu.Unlock()
		ln.Close()
		os.Remove(s.path)
		return errors.New("socket server already stopped")
	}
	s.listener = ln
	s.mu.Unlock()
	s.logger.Info("socket server started", "path", s.path)

	go s.acceptLoop(ln)
	return nil
}

// Stop closes the socket server. It is idempotent: duplicate calls, or a
// call after a failed Start, are no-ops rather than panicking on close.
func (s *Server) Stop() {
	s.mu.Lock()
	s.stopped = true
	ln := s.listener
	s.listener = nil
	s.mu.Unlock()

	s.doneOnce.Do(func() {
		if s.done != nil {
			close(s.done)
		}
		if ln != nil {
			ln.Close()
		}
		if s.path != "" {
			os.Remove(s.path)
		}
	})
}

func (s *Server) acceptLoop(ln net.Listener) {
	for {
		conn, err := ln.Accept()
		if err != nil {
			select {
			case <-s.done:
				return
			default:
				if s.logger != nil {
					s.logger.Warn("socket accept error", "error", err)
				}
				// Brief backoff so a persistent Accept failure does not spin.
				time.Sleep(20 * time.Millisecond)
				continue
			}
		}
		go s.handleConn(conn)
	}
}

func (s *Server) handleConn(conn net.Conn) {
	defer conn.Close()
	defer func() {
		if r := recover(); r != nil && s.logger != nil {
			s.logger.Error("socket handler panic", "panic", r)
		}
	}()
	scanner := bufio.NewScanner(conn)
	// Allow large responses
	scanner.Buffer(make([]byte, 1024*1024), 1024*1024)

	timeout := currentIOTimeout()
	if timeout > 0 {
		_ = conn.SetReadDeadline(time.Now().Add(timeout))
	}
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			if timeout > 0 {
				_ = conn.SetReadDeadline(time.Now().Add(timeout))
			}
			continue
		}

		var req Request
		if err := json.Unmarshal([]byte(line), &req); err != nil {
			writeResponse(conn, Response{Error: "invalid JSON: " + err.Error()}, timeout)
			if timeout > 0 {
				_ = conn.SetReadDeadline(time.Now().Add(timeout))
			}
			continue
		}

		s.mu.RLock()
		handler, ok := s.handlers[req.Method]
		s.mu.RUnlock()
		if !ok {
			writeResponse(conn, Response{Error: "unknown method: " + req.Method}, timeout)
			if timeout > 0 {
				_ = conn.SetReadDeadline(time.Now().Add(timeout))
			}
			continue
		}

		result, err := handler(req.Params)
		if err != nil {
			writeResponse(conn, Response{Error: err.Error()}, timeout)
		} else {
			writeResponse(conn, Response{Result: result}, timeout)
		}
		if timeout > 0 {
			_ = conn.SetReadDeadline(time.Now().Add(timeout))
		}
	}
	if err := scanner.Err(); err != nil && s.logger != nil {
		s.logger.Warn("socket scanner error", "error", err)
	}
}

func writeResponse(conn net.Conn, resp Response, timeout time.Duration) {
	if timeout > 0 {
		_ = conn.SetWriteDeadline(time.Now().Add(timeout))
	}
	data, _ := json.Marshal(resp)
	conn.Write(data)
	conn.Write([]byte("\n"))
}
