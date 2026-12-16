package proxy

import (
	"log/slog"
	"os/exec"
	"testing"
	"time"
)

// managerWithSpec returns a manager whose "go" backend runs command with args.
func managerWithSpec(t *testing.T, command string, args []string) *Manager {
	t.Helper()
	if _, err := exec.LookPath(command); err != nil {
		t.Skipf("%s not available: %v", command, err)
	}
	m := NewManager(slog.Default())
	m.specs["go"] = BackendSpec{Command: command, Args: args, Extensions: []string{".go"}}
	return m
}

func waitOrFail(t *testing.T, d time.Duration, what string, fn func()) {
	t.Helper()
	done := make(chan struct{})
	go func() {
		fn()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(d):
		t.Fatalf("%s did not finish within %v (deadlock?)", what, d)
	}
}

func TestManagerFailedInitRemovesBackendAndShutdownDoesNotBlock(t *testing.T) {
	// "true" exits immediately, so the initialize response never arrives.
	m := managerWithSpec(t, "true", nil)
	b, err := m.SpawnBackend("go", t.TempDir())
	if err != nil {
		t.Fatalf("SpawnBackend: %v", err)
	}

	waitOrFail(t, 10*time.Second, "waiting for failed init", func() { <-b.ready })
	if b.initErr == nil {
		t.Fatal("expected initErr to be set after failed init")
	}
	if got := m.BackendForLang("go"); got != nil {
		t.Errorf("failed backend still registered: %v", got.Name)
	}
	if _, err := b.Request("textDocument/hover", nil); err == nil {
		t.Error("Request on failed backend: expected error")
	}
	waitOrFail(t, 10*time.Second, "Shutdown after failed init", m.Shutdown)
}

func TestManagerShutdownWithPendingInitDoesNotBlock(t *testing.T) {
	// "sleep" never answers the initialize request.
	m := managerWithSpec(t, "sleep", []string{"30"})
	b, err := m.SpawnBackend("go", t.TempDir())
	if err != nil {
		t.Fatalf("SpawnBackend: %v", err)
	}
	waitOrFail(t, 10*time.Second, "Shutdown with pending init", m.Shutdown)
	waitOrFail(t, 10*time.Second, "waiting for killed init", func() { <-b.ready })
	if b.initErr == nil {
		t.Error("expected initErr after backend was killed during init")
	}
}

func TestManagerBackendForLang(t *testing.T) {
	m := NewManager(slog.Default())

	if b := m.BackendForLang("go"); b != nil {
		t.Error("expected nil backend before registration")
	}

	b := &Backend{Name: "gopls", Lang: "go", ready: make(chan struct{})}
	close(b.ready)
	m.Register(b)

	if got := m.BackendForLang("go"); got == nil {
		t.Error("expected backend after registration")
	} else if got.Name != "gopls" {
		t.Errorf("backend.Name = %q, want gopls", got.Name)
	}

	if m.BackendForLang("python") != nil {
		t.Error("expected nil for unregistered language")
	}
}

func TestManagerBackendForFile(t *testing.T) {
	m := NewManager(slog.Default())
	b := &Backend{Name: "gopls", Lang: "go", ready: make(chan struct{})}
	close(b.ready)
	m.Register(b)

	if got := m.BackendForFile("main.go"); got == nil || got.Name != "gopls" {
		t.Error("expected gopls for .go file")
	}
	if m.BackendForFile("main.py") != nil {
		t.Error("expected nil for .py file")
	}
}

func TestDefaultBackendSpecs(t *testing.T) {
	specs := DefaultBackendSpecs()
	if len(specs) == 0 {
		t.Fatal("expected default backend specs")
	}
	goSpec, ok := specs["go"]
	if !ok {
		t.Fatal("missing go spec")
	}
	if goSpec.Command != "gopls" {
		t.Errorf("go command = %q, want gopls", goSpec.Command)
	}
}
