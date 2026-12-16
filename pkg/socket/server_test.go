package socket

import (
	"bufio"
	"encoding/json"
	"fmt"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestSocketPath(t *testing.T) {
	p1 := SocketPath("/home/user/project")
	p2 := SocketPath("/home/user/other")
	if p1 == p2 {
		t.Error("different workspaces should have different socket paths")
	}
	if p1 == "" {
		t.Error("socket path should not be empty")
	}
	if strings.HasPrefix(p1, "/tmp/canopyls-") {
		t.Errorf("socket path should be in a per-user directory, got %q", p1)
	}
	if !strings.Contains(p1, "canopy") {
		t.Errorf("socket path should contain canopy directory, got %q", p1)
	}
}

func TestServerRoundTrip(t *testing.T) {
	srv := NewServer(t.TempDir(), slog.Default())
	srv.Handle("ping", func(params json.RawMessage) (any, error) {
		return map[string]string{"pong": "ok"}, nil
	})
	srv.Handle("echo", func(params json.RawMessage) (any, error) {
		var p map[string]string
		json.Unmarshal(params, &p)
		return p, nil
	})

	if err := srv.Start(); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer srv.Stop()

	// Give server time to start
	time.Sleep(10 * time.Millisecond)

	// Connect
	conn, err := net.Dial("unix", srv.Path())
	if err != nil {
		t.Fatalf("Dial: %v", err)
	}
	defer conn.Close()

	// Send ping
	conn.Write([]byte(`{"method":"ping"}` + "\n"))
	scanner := bufio.NewScanner(conn)
	if !scanner.Scan() {
		t.Fatal("no response")
	}
	var resp Response
	json.Unmarshal(scanner.Bytes(), &resp)
	if resp.Error != "" {
		t.Errorf("unexpected error: %s", resp.Error)
	}

	// Send echo
	conn.Write([]byte(`{"method":"echo","params":{"msg":"hello"}}` + "\n"))
	if !scanner.Scan() {
		t.Fatal("no response for echo")
	}
	json.Unmarshal(scanner.Bytes(), &resp)
	result, _ := json.Marshal(resp.Result)
	if string(result) != `{"msg":"hello"}` {
		t.Errorf("echo result = %s", result)
	}
}

func TestServerUnknownMethod(t *testing.T) {
	srv := NewServer(t.TempDir(), slog.Default())
	if err := srv.Start(); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer srv.Stop()

	time.Sleep(10 * time.Millisecond)

	conn, err := net.Dial("unix", srv.Path())
	if err != nil {
		t.Fatalf("Dial: %v", err)
	}
	defer conn.Close()

	conn.Write([]byte(`{"method":"nonexistent"}` + "\n"))
	scanner := bufio.NewScanner(conn)
	if !scanner.Scan() {
		t.Fatal("no response")
	}
	var resp Response
	json.Unmarshal(scanner.Bytes(), &resp)
	if resp.Error == "" {
		t.Error("expected error for unknown method")
	}
}

func TestServerDoubleStop(t *testing.T) {
	srv := NewServer(t.TempDir(), slog.Default())
	if err := srv.Start(); err != nil {
		t.Fatalf("Start: %v", err)
	}
	srv.Stop()
	srv.Stop() // duplicate Stop must not panic on close(s.done)
}

func TestServerStopAfterFailedStart(t *testing.T) {
	dir := t.TempDir()
	blocker := filepath.Join(dir, "blocker")
	if err := os.WriteFile(blocker, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	srv := NewServer(dir, slog.Default())
	// Parent of the socket path is a regular file, so MkdirAll in Start fails.
	srv.path = filepath.Join(blocker, "sock.sock")
	if err := srv.Start(); err == nil {
		t.Fatal("expected Start to fail when socket parent is a file")
	}
	srv.Stop() // must not panic after failed Start
	srv.Stop()
}

func TestServerNilLogger(t *testing.T) {
	root := t.TempDir()
	srv := NewServer(root, nil)
	if srv.logger == nil {
		t.Fatal("NewServer with nil logger should install a default logger")
	}
	srv.Handle("ping", func(params json.RawMessage) (any, error) {
		return map[string]string{"pong": "ok"}, nil
	})
	if err := srv.Start(); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer srv.Stop()

	client, err := Dial(root)
	if err != nil {
		t.Fatalf("Dial: %v", err)
	}
	defer client.Close()
	raw, err := client.Call("ping", nil)
	if err != nil {
		t.Fatalf("Call: %v", err)
	}
	if !strings.Contains(string(raw), "pong") {
		t.Errorf("ping result = %s, want pong", raw)
	}
}

func TestServerConcurrentHandle(t *testing.T) {
	root := t.TempDir()
	srv := NewServer(root, slog.Default())
	handler := func(params json.RawMessage) (any, error) {
		return map[string]string{"pong": "ok"}, nil
	}
	srv.Handle("ping", handler)
	if err := srv.Start(); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer srv.Stop()

	var wg sync.WaitGroup
	// Concurrent registrations (writes) racing with concurrent lookups (reads).
	for i := 0; i < 10; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			srv.Handle("ping", handler)
			srv.Handle(fmt.Sprintf("m%d", i), handler)
		}(i)
	}
	for i := 0; i < 10; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			client, err := Dial(root)
			if err != nil {
				t.Errorf("Dial: %v", err)
				return
			}
			defer client.Close()
			if _, err := client.Call("ping", nil); err != nil {
				t.Errorf("Call ping: %v", err)
			}
		}()
	}
	wg.Wait()
}

func TestClientOversizedResponse(t *testing.T) {
	root := t.TempDir()
	srv := NewServer(root, slog.Default())
	srv.Handle("big", func(params json.RawMessage) (any, error) {
		return strings.Repeat("x", 2*1024*1024), nil
	})
	if err := srv.Start(); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer srv.Stop()

	client, err := Dial(root)
	if err != nil {
		t.Fatalf("Dial: %v", err)
	}
	defer client.Close()

	_, err = client.Call("big", nil)
	if err == nil {
		t.Fatal("expected error for oversized (>1 MiB) response")
	}
	if strings.Contains(err.Error(), "no response from server") {
		t.Errorf("oversized response should surface scanner error, got %q", err.Error())
	}
	if !strings.Contains(err.Error(), "too long") {
		t.Errorf("expected scanner token-too-long error, got %v", err)
	}
}

func TestServerSocketPermissions(t *testing.T) {
	root := t.TempDir()
	srv := NewServer(root, slog.Default())
	if err := srv.Start(); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer srv.Stop()

	info, err := os.Stat(srv.Path())
	if err != nil {
		t.Fatalf("Stat socket: %v", err)
	}
	if mode := info.Mode().Perm(); mode != 0o600 {
		t.Fatalf("socket mode = %04o, want 0600", mode)
	}
}

func TestServerConcurrentStartStop(t *testing.T) {
	for i := 0; i < 10; i++ {
		srv := NewServer(t.TempDir(), slog.Default())
		var wg sync.WaitGroup
		wg.Add(2)
		go func() {
			defer wg.Done()
			_ = srv.Start()
		}()
		go func() {
			defer wg.Done()
			srv.Stop()
		}()
		wg.Wait()
		srv.Stop()
	}
}

func TestServerAndClientTimeout(t *testing.T) {
	defer setIOTimeout(50 * time.Millisecond)()

	root := t.TempDir()
	srv := NewServer(root, slog.Default())
	srv.Handle("slow", func(params json.RawMessage) (any, error) {
		time.Sleep(200 * time.Millisecond)
		return "late", nil
	})
	if err := srv.Start(); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer srv.Stop()

	client, err := Dial(root)
	if err != nil {
		t.Fatalf("Dial: %v", err)
	}
	defer client.Close()

	if _, err := client.Call("slow", nil); err == nil {
		t.Fatal("expected timeout error from slow handler")
	}
}
