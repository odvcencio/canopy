// Package feeds defines the FeedProvider interface and the FeedEngine
// that orchestrates multiple feeds enriching a shared scope graph.
package feeds

import (
	"crypto/sha256"
	"fmt"
	"log/slog"
	"sort"
	"sync"
	"time"

	"m31labs.dev/canopy/pkg/scope"
)

// FeedProvider enriches a scope graph with additional intelligence.
type FeedProvider interface {
	Name() string
	Supports(lang string) bool
	Priority() int
	Feed(graph *scope.Graph, file string, src []byte, ctx *FeedContext) error
}

// FeedContext provides workspace context to feeds.
type FeedContext struct {
	WorkspaceRoot string
	VCSRoot       string
	ImportPaths   map[string]string
	Config        map[string]string
	Logger        *slog.Logger
}

// FeedHealth tracks a feed's error state for circuit breaking.
type FeedHealth struct {
	ConsecutiveErrors int
	LastError         error
	LastRun           time.Time
	Disabled          bool
}

// Engine orchestrates multiple feeds, running them sequentially
// in priority order per-file.
// Engine orchestrates multiple feeds, running them sequentially in priority order per-file.
type Engine struct {
	mu      sync.RWMutex
	feeds   []FeedProvider
	sorted  bool
	health  map[string]*FeedHealth
	timeout time.Duration
	cache   map[cacheKey][32]byte
	logger  *slog.Logger
}

type cacheKey struct {
	graph *scope.Graph
	name  string
	file  string
}

// NewEngine creates a feed engine with default settings.
func NewEngine(logger *slog.Logger) *Engine {
	return &Engine{health: make(map[string]*FeedHealth), timeout: 10 * time.Second, cache: make(map[cacheKey][32]byte), logger: logger}
}

// Register adds a feed provider to the engine.
func (e *Engine) Register(f FeedProvider) {
	name := f.Name()
	e.mu.Lock()
	defer e.mu.Unlock()
	e.feeds = append(e.feeds, f)
	e.health[name] = &FeedHealth{}
	e.sorted = false
}

func (e *Engine) ensureSorted() {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.sorted {
		return
	}
	sort.Slice(e.feeds, func(i, j int) bool { return e.feeds[i].Priority() < e.feeds[j].Priority() })
	e.sorted = true
}

// RunFile runs all applicable feeds for a single file, sequentially in priority order.
func (e *Engine) RunFile(graph *scope.Graph, file string, src []byte, lang string, ctx *FeedContext) {
	e.ensureSorted()
	hash := sha256.Sum256(src)
	e.mu.RLock()
	feeds := append([]FeedProvider(nil), e.feeds...)
	timeout := e.timeout
	e.mu.RUnlock()
	for _, f := range feeds {
		name := f.Name()
		if !f.Supports(lang) {
			continue
		}
		key := cacheKey{graph: graph, name: name, file: file}
		e.mu.RLock()
		h := e.health[name]
		disabled := h == nil || h.Disabled
		cached, exists := e.cache[key]
		e.mu.RUnlock()
		if disabled || (graph != nil && exists && cached == hash) {
			continue
		}

		var err error
		if timeout > 0 {
			result := make(chan error, 1)
			go func() { result <- f.Feed(graph, file, src, ctx) }()
			timer := time.NewTimer(timeout)
			select {
			case err = <-result:
				if !timer.Stop() {
					select {
					case <-timer.C:
					default:
					}
				}
			case <-timer.C:
				err = fmt.Errorf("feed %s timed out after %s", name, timeout)
			}
		} else {
			err = f.Feed(graph, file, src, ctx)
		}

		e.mu.Lock()
		h = e.health[name]
		h.LastRun = time.Now()
		if err != nil {
			h.ConsecutiveErrors++
			h.LastError = err
			if h.ConsecutiveErrors >= 3 {
				h.Disabled = true
			}
		} else {
			h.ConsecutiveErrors = 0
			h.LastError = nil
			if graph != nil {
				e.cache[key] = hash
			}
		}
		disabledNow := h.Disabled
		errorsNow := h.ConsecutiveErrors
		e.mu.Unlock()
		if err != nil && e.logger != nil {
			e.logger.Warn("feed error", "feed", name, "file", file, "error", err, "consecutive_errors", errorsNow)
			if disabledNow {
				e.logger.Error("feed disabled after repeated errors", "feed", name)
			}
		}
	}
}

// Feeds returns all registered feed providers.
func (e *Engine) Feeds() []FeedProvider {
	e.ensureSorted()
	e.mu.RLock()
	defer e.mu.RUnlock()
	return append([]FeedProvider(nil), e.feeds...)
}

// Health returns the health state for a named feed.
func (e *Engine) Health(name string) *FeedHealth {
	e.mu.RLock()
	defer e.mu.RUnlock()
	h := e.health[name]
	if h == nil {
		return nil
	}
	copy := *h
	return &copy
}

// EnableFeed re-enables a disabled feed.
func (e *Engine) EnableFeed(name string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if h, ok := e.health[name]; ok {
		h.Disabled = false
		h.ConsecutiveErrors = 0
	}
}

// SetTimeout sets the maximum duration of an individual feed invocation.
func (e *Engine) SetTimeout(d time.Duration) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.timeout = d
}

// InvalidateFile clears cached feed results for a file across all graphs.
func (e *Engine) InvalidateFile(file string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	for key := range e.cache {
		if key.file == file {
			delete(e.cache, key)
		}
	}
}
