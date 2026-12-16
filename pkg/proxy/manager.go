package proxy

import (
	"bufio"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
)

// BackendSpec describes how to launch a backend LSP.
type BackendSpec struct {
	Command    string
	Args       []string
	Extensions []string
}

// Manager manages backend LSP processes and routes requests.
type Manager struct {
	mu       sync.RWMutex // protects backends and specs
	backends map[string]*Backend
	specs    map[string]BackendSpec
	logger   *slog.Logger
}

// NewManager creates a proxy manager.
func NewManager(logger *slog.Logger) *Manager {
	return &Manager{
		backends: make(map[string]*Backend),
		specs:    DefaultBackendSpecs(),
		logger:   logger,
	}
}

// Register adds a backend for a language.
func (m *Manager) Register(b *Backend) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.backends[b.Lang] = b
}

// BackendForLang returns the backend for a language, or nil.
func (m *Manager) BackendForLang(lang string) *Backend {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.backends[lang]
}

// BackendForFile returns the backend for a file based on extension.
func (m *Manager) BackendForFile(file string) *Backend {
	lang := langFromExt(file)
	if lang == "" {
		return nil
	}
	return m.BackendForLang(lang)
}

// SpawnBackend starts a backend LSP process for the given language.
func (m *Manager) SpawnBackend(lang string, workspaceRoot string) (*Backend, error) {
	m.mu.RLock()
	spec, ok := m.specs[lang]
	m.mu.RUnlock()
	if !ok {
		return nil, fmt.Errorf("no backend spec for language %s", lang)
	}

	binPath, err := exec.LookPath(spec.Command)
	if err != nil {
		return nil, fmt.Errorf("backend %s not found on PATH: %w", spec.Command, err)
	}

	cmd := exec.Command(binPath, spec.Args...)
	cmd.Dir = workspaceRoot

	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, fmt.Errorf("stdin pipe for %s: %w", lang, err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, fmt.Errorf("stdout pipe for %s: %w", lang, err)
	}

	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("start %s: %w", spec.Command, err)
	}

	b := &Backend{
		Name:         spec.Command,
		Lang:         lang,
		Command:      spec.Command,
		Args:         spec.Args,
		stdin:        stdin,
		stdout:       stdout,
		stdoutReader: bufio.NewReader(stdout),
		ready:        make(chan struct{}),
		process:      cmd,
	}

	// Register before starting init so a failing init can remove it.
	m.mu.Lock()
	m.backends[lang] = b
	m.mu.Unlock()

	// Send initialize request
	initParams := map[string]any{
		"processId":    os.Getpid(),
		"rootUri":      "file://" + workspaceRoot,
		"capabilities": map[string]any{},
	}
	paramsJSON, _ := json.Marshal(initParams)

	go func() {
		defer close(b.ready)
		fail := func(err error) {
			b.initErr = err
			m.logger.Error("backend initialization failed", "lang", lang, "error", err)
			b.terminate()
			m.mu.Lock()
			if m.backends[lang] == b {
				delete(m.backends, lang)
			}
			m.mu.Unlock()
		}

		// Send initialize request directly (bypass b.Request which waits on b.ready)
		id := b.nextID.Add(1)
		initReq := map[string]any{
			"jsonrpc": "2.0",
			"id":      id,
			"method":  "initialize",
			"params":  json.RawMessage(paramsJSON),
		}
		if err := writeLSPMessage(b.stdin, initReq); err != nil {
			fail(fmt.Errorf("initialize write: %w", err))
			return
		}
		var msg lspMessage
		for {
			var err error
			msg, err = readLSPMessage(b.stdoutReader)
			if err != nil {
				fail(fmt.Errorf("initialize read: %w", err))
				return
			}
			if len(msg.ID) > 0 {
				break // skip server notifications sent before the response
			}
		}
		if msg.Error != nil {
			fail(fmt.Errorf("initialize error: %s", msg.Error.Message))
			return
		}
		b.Capabilities = msg.Result

		// Send initialized notification directly (bypass b.Notify which waits on b.ready)
		initedMsg := map[string]any{
			"jsonrpc": "2.0",
			"method":  "initialized",
			"params":  json.RawMessage(`{}`),
		}
		_ = writeLSPMessage(b.stdin, initedMsg)

		m.logger.Info("backend ready", "lang", lang, "command", spec.Command)
	}()

	return b, nil
}

// DetectAndSpawn checks which backends are available on PATH and spawns them.
// Returns the number of backends spawned.
func (m *Manager) DetectAndSpawn(workspaceRoot string) int {
	m.mu.RLock()
	specs := make(map[string]BackendSpec, len(m.specs))
	for lang, spec := range m.specs {
		specs[lang] = spec
	}
	m.mu.RUnlock()

	spawned := 0
	for lang, spec := range specs {
		m.mu.RLock()
		_, exists := m.backends[lang]
		m.mu.RUnlock()
		if exists {
			continue
		}
		_, err := exec.LookPath(spec.Command)
		if err != nil {
			continue
		}
		m.logger.Info("spawning backend LSP", "lang", lang, "command", spec.Command)
		if _, err := m.SpawnBackend(lang, workspaceRoot); err != nil {
			m.logger.Warn("failed to spawn backend", "lang", lang, "error", err)
			continue
		}
		spawned++
	}
	return spawned
}

// Shutdown sends shutdown/exit to all backends.
func (m *Manager) Shutdown() {
	m.mu.RLock()
	backends := make(map[string]*Backend, len(m.backends))
	for lang, b := range m.backends {
		backends[lang] = b
	}
	m.mu.RUnlock()

	for lang, b := range backends {
		m.logger.Info("shutting down backend", "lang", lang)
		// Only speak the protocol to backends that finished initializing
		// successfully; never block waiting on an initializing backend.
		select {
		case <-b.ready:
			if b.initErr == nil {
				_ = b.Notify("shutdown", nil)
				_ = b.Notify("exit", nil)
			}
		default:
		}
		b.terminate()
	}
}

// DefaultBackendSpecs returns the built-in backend specifications.
func DefaultBackendSpecs() map[string]BackendSpec {
	return map[string]BackendSpec{
		"go": {
			Command:    "gopls",
			Args:       []string{"serve"},
			Extensions: []string{".go"},
		},
		"python": {
			Command:    "pyright-langserver",
			Args:       []string{"--stdio"},
			Extensions: []string{".py", ".pyi"},
		},
		"typescript": {
			Command:    "typescript-language-server",
			Args:       []string{"--stdio"},
			Extensions: []string{".ts", ".tsx", ".js", ".jsx"},
		},
		"rust": {
			Command:    "rust-analyzer",
			Extensions: []string{".rs"},
		},
		"c": {
			Command:    "clangd",
			Extensions: []string{".c", ".h", ".cpp", ".hpp", ".cc"},
		},
		"java": {
			Command:    "jdtls",
			Extensions: []string{".java"},
		},
	}
}

func langFromExt(file string) string {
	ext := strings.ToLower(filepath.Ext(file))
	switch ext {
	case ".go":
		return "go"
	case ".py", ".pyi":
		return "python"
	case ".ts", ".tsx", ".js", ".jsx":
		return "typescript"
	case ".rs":
		return "rust"
	case ".c", ".h", ".cpp", ".hpp", ".cc":
		return "c"
	case ".java":
		return "java"
	default:
		return ""
	}
}
