package lsp

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"sync"
)

// maxLSPMessageBytes caps the body size of a single inbound frame.
const maxLSPMessageBytes = 64 << 20

// HandlerFunc processes a JSON-RPC request and returns a result or error.
type HandlerFunc func(params json.RawMessage) (any, error)

// rpcCodedError lets a handler control the JSON-RPC error code in its
// response instead of the default -32603 (internal error). Service uses
// it to return -32600 (invalid request) for requests that arrive after
// shutdown.
type rpcCodedError struct {
	Code    int
	Message string
}

func (e *rpcCodedError) Error() string { return e.Message }

// parseError marks a malformed frame (bad Content-Length or invalid
// JSON body). The server answers it with -32700 and keeps serving
// subsequent frames; EOF is the only stream condition that ends Serve.
type parseError struct {
	message string
}

func (e *parseError) Error() string { return e.message }

func newParseError(format string, args ...any) *parseError {
	return &parseError{message: fmt.Sprintf(format, args...)}
}

func isParseError(err error) bool {
	var pe *parseError
	return errors.As(err, &pe)
}

// NotifyFunc processes a JSON-RPC notification (no response expected).
type NotifyFunc func(params json.RawMessage)

// Server implements the JSON-RPC 2.0 transport for LSP.
type Server struct {
	reader   *bufio.Reader
	writer   io.Writer
	log      io.Writer
	handlers map[string]HandlerFunc
	notifs   map[string]NotifyFunc
	outMu    sync.Mutex

	// shutdownRequested is set once a shutdown request has been
	// handled successfully; later requests (other than a repeated
	// shutdown or the exit notification) are rejected with -32600.
	shutdownRequested bool
	// exited is set when an exit notification is received; ServeOnce
	// then reports io.EOF so Serve terminates cleanly instead of
	// processing further frames.
	exited bool
}

func NewServer(in io.Reader, out io.Writer, log io.Writer) *Server {
	return &Server{
		reader:   bufio.NewReader(in),
		writer:   out,
		log:      log,
		handlers: make(map[string]HandlerFunc),
		notifs:   make(map[string]NotifyFunc),
	}
}

func (s *Server) Handle(method string, fn HandlerFunc) {
	s.handlers[method] = fn
}

func (s *Server) OnNotify(method string, fn NotifyFunc) {
	s.notifs[method] = fn
}

// Serve reads messages in a loop until EOF, an exit notification,
// or an unrecoverable transport error. Malformed frames do not stop
// the loop: they are answered with a -32700 parse error (see
// ServeOnce).
func (s *Server) Serve() error {
	for {
		err := s.ServeOnce()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
	}
}

// ServeOnce reads and handles a single message. Malformed frames are
// answered with a -32700 parse error and nil is returned so the caller
// keeps serving; io.EOF signals a clean end of stream (including after
// an exit notification).
func (s *Server) ServeOnce() error {
	if s.exited {
		return io.EOF
	}
	msg, err := readMessage(s.reader)
	if err != nil {
		if errors.Is(err, io.EOF) {
			return err
		}
		if isParseError(err) {
			if sendErr := s.sendError(json.RawMessage("null"), -32700, "parse error: "+err.Error()); sendErr != nil {
				return sendErr
			}
			return nil
		}
		return err
	}

	isNotification := len(msg.ID) == 0 || string(msg.ID) == "null"
	if isNotification {
		if msg.Method == "exit" {
			if fn, ok := s.notifs[msg.Method]; ok {
				s.invokeNotify(fn, msg.Params)
			}
			s.exited = true
			return io.EOF
		}
		if s.shutdownRequested {
			// After shutdown only the exit notification is meaningful;
			// drop other notifications silently.
			return nil
		}
		if fn, ok := s.notifs[msg.Method]; ok {
			s.invokeNotify(fn, msg.Params)
		}
		return nil
	}

	if msg.Method == "exit" {
		if fn, ok := s.handlers[msg.Method]; ok {
			_, _ = s.invokeHandler(fn, msg.Params)
		}
		s.exited = true
		return io.EOF
	}

	if s.shutdownRequested && msg.Method != "shutdown" {
		return s.sendError(msg.ID, -32600, "invalid request: server has been shut down (send exit to terminate)")
	}

	fn, ok := s.handlers[msg.Method]
	if !ok {
		return s.sendError(msg.ID, -32601, "method not found: "+msg.Method)
	}

	result, handlerErr := s.invokeHandler(fn, msg.Params)
	if handlerErr != nil {
		var coded *rpcCodedError
		if errors.As(handlerErr, &coded) {
			return s.sendError(msg.ID, coded.Code, coded.Message)
		}
		return s.sendError(msg.ID, -32603, handlerErr.Error())
	}
	if msg.Method == "shutdown" {
		s.shutdownRequested = true
	}
	return s.sendResult(msg.ID, result)
}

// invokeHandler calls fn and converts a panic into a -32603 internal
// error so one faulty handler cannot take down the whole server.
func (s *Server) invokeHandler(fn HandlerFunc, params json.RawMessage) (result any, err error) {
	defer func() {
		if r := recover(); r != nil {
			if s.log != nil {
				fmt.Fprintf(s.log, "handler panic: %v\n", r)
			}
			result = nil
			err = &rpcCodedError{Code: -32603, Message: fmt.Sprintf("internal error: handler panic: %v", r)}
		}
	}()
	return fn(params)
}

// invokeNotify calls fn and recovers from any panic, logging it, so a
// faulty notification handler cannot crash the server. Notifications
// have no response, so nothing is sent back to the client.
func (s *Server) invokeNotify(fn NotifyFunc, params json.RawMessage) {
	defer func() {
		if r := recover(); r != nil {
			if s.log != nil {
				fmt.Fprintf(s.log, "notification handler panic: %v\n", r)
			}
		}
	}()
	fn(params)
}

func (s *Server) sendResult(id json.RawMessage, result any) error {
	resp := rpcResponse{JSONRPC: "2.0", ID: id, Result: result}
	s.outMu.Lock()
	defer s.outMu.Unlock()
	return writeMessage(s.writer, resp)
}

func (s *Server) sendError(id json.RawMessage, code int, message string) error {
	resp := rpcResponse{JSONRPC: "2.0", ID: id, Error: &rpcError{Code: code, Message: message}}
	s.outMu.Lock()
	defer s.outMu.Unlock()
	return writeMessage(s.writer, resp)
}

// Notify sends a server-initiated notification (e.g., diagnostics).
func (s *Server) Notify(method string, params any) error {
	msg := struct {
		JSONRPC string `json:"jsonrpc"`
		Method  string `json:"method"`
		Params  any    `json:"params,omitempty"`
	}{JSONRPC: "2.0", Method: method, Params: params}
	s.outMu.Lock()
	defer s.outMu.Unlock()
	return writeMessage(s.writer, msg)
}

// readMessage reads a Content-Length framed JSON-RPC message.
//
// Framing problems (a missing, non-numeric, or negative Content-Length
// and JSON bodies that fail to decode) are returned as *parseError so
// the caller can answer -32700 and resume with the next frame; a frame
// whose declared length cannot be trusted is abandoned at its header
// terminator. A clean or truncated end of stream is returned as-is
// (io.EOF / io.ErrUnexpectedEOF) so Serve can terminate.
func readMessage(r io.Reader) (rpcMessage, error) {
	br, ok := r.(*bufio.Reader)
	if !ok {
		br = bufio.NewReader(r)
	}
	var contentLen int
	var headerErr error
	for {
		line, err := br.ReadString('\n')
		if err != nil {
			return rpcMessage{}, err
		}
		line = strings.TrimSpace(line)
		if line == "" {
			break // end of headers
		}
		if name, value, found := strings.Cut(line, ":"); found && strings.EqualFold(strings.TrimSpace(name), "Content-Length") {
			val := strings.TrimSpace(value)
			n, convErr := strconv.Atoi(val)
			switch {
			case convErr != nil || n < 0:
				if headerErr == nil {
					headerErr = newParseError("invalid Content-Length %q", val)
				}
			case n > maxLSPMessageBytes:
				if headerErr == nil {
					headerErr = newParseError("Content-Length %d exceeds limit %d", n, maxLSPMessageBytes)
				}
			default:
				contentLen = n
			}
		}
	}
	if headerErr != nil {
		return rpcMessage{}, headerErr
	}
	if contentLen == 0 {
		return rpcMessage{}, newParseError("missing Content-Length header")
	}
	body := make([]byte, contentLen)
	if _, err := io.ReadFull(br, body); err != nil {
		return rpcMessage{}, err
	}
	var msg rpcMessage
	if err := json.Unmarshal(body, &msg); err != nil {
		return rpcMessage{}, newParseError("invalid JSON: %v", err)
	}
	return msg, nil
}

// writeMessage writes a Content-Length framed JSON-RPC message.
func writeMessage(w io.Writer, msg any) error {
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
