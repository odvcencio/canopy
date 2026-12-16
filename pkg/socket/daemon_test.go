package socket

import (
	"encoding/json"
	"os"
	"testing"
	"time"
)

func shortSocketRuntime(t *testing.T) {
	t.Helper()
	dir, err := os.MkdirTemp("", "gs")
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("XDG_RUNTIME_DIR", dir)
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
}

func pingServer(t *testing.T, root string) *Server {
	t.Helper()
	srv := NewServer(root, nil)
	srv.Handle("ping", func(json.RawMessage) (any, error) { return "pong", nil })
	return srv
}

func TestDialWithRetry(t *testing.T) {
	shortSocketRuntime(t)
	root := t.TempDir()
	srv := pingServer(t, root)
	go func() {
		time.Sleep(40 * time.Millisecond)
		if err := srv.Start(); err != nil {
			t.Errorf("Start: %v", err)
		}
	}()
	defer srv.Stop()
	client, err := DialWithRetry(root, time.Second)
	if err != nil {
		t.Fatalf("DialWithRetry: %v", err)
	}
	defer client.Close()
	if err := client.Ping(); err != nil {
		t.Fatalf("Ping: %v", err)
	}
}

func TestDialOrStart(t *testing.T) {
	t.Run("warm", func(t *testing.T) {
		shortSocketRuntime(t)
		root := t.TempDir()
		srv := pingServer(t, root)
		if err := srv.Start(); err != nil {
			t.Fatal(err)
		}
		defer srv.Stop()
		client, err := DialOrStart(root, func() error { t.Error("startFn called for running server"); return nil }, time.Second)
		if err != nil {
			t.Fatalf("DialOrStart: %v", err)
		}
		defer client.Close()
		if err := client.Ping(); err != nil {
			t.Fatalf("Ping: %v", err)
		}
	})

	t.Run("cold", func(t *testing.T) {
		shortSocketRuntime(t)
		root := t.TempDir()
		var srv *Server
		client, err := DialOrStart(root, func() error {
			srv = pingServer(t, root)
			return srv.Start()
		}, time.Second)
		if err != nil {
			t.Fatalf("DialOrStart: %v", err)
		}
		defer client.Close()
		defer srv.Stop()
		if err := client.Ping(); err != nil {
			t.Fatalf("Ping: %v", err)
		}
	})
}

func TestDialWithRetryTimeout(t *testing.T) {
	shortSocketRuntime(t)
	if client, err := DialWithRetry(t.TempDir(), 30*time.Millisecond); err == nil {
		client.Close()
		t.Fatal("expected timeout error")
	}
}
