package lsp

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/odvcencio/gotreesitter/grammars"
	"m31labs.dev/canopy/internal/indexcoverage"
	"m31labs.dev/canopy/pkg/feeds"
	feedcompiler "m31labs.dev/canopy/pkg/feeds/compiler"
	feedparser "m31labs.dev/canopy/pkg/feeds/parser"
	feedvcs "m31labs.dev/canopy/pkg/feeds/vcs"
	"m31labs.dev/canopy/pkg/index"
	"m31labs.dev/canopy/pkg/lang/treesitter"
	"m31labs.dev/canopy/pkg/model"
	"m31labs.dev/canopy/pkg/proxy"
	"m31labs.dev/canopy/pkg/scope"
	"m31labs.dev/canopy/pkg/socket"
)

// Service holds workspace state and handles LSP requests.
type Service struct {
	mu               sync.RWMutex
	rootURI          string
	rootPath         string
	idx              *model.Index
	openDocs         map[string]string
	builder          *index.Builder
	scopeGraph       *scope.Graph
	feedEngine       *feeds.Engine
	proxyMgr         *proxy.Manager
	socketSrv        *socket.Server
	feedsInitialized bool

	// shutdown is set by the shutdown request; afterwards every
	// further request is rejected with -32600 (invalid request) until
	// the exit notification terminates the server. exited records
	// that notification. Both are atomic: handlers run on the serve
	// goroutine but tests (and socket callbacks) may read them from
	// elsewhere.
	shutdown atomic.Bool
	exited   atomic.Bool
}

func NewService(proxyMgr *proxy.Manager) *Service {
	engine := feeds.NewEngine(slog.Default())
	engine.Register(feedparser.New())
	return &Service{
		builder:    index.NewBuilder(),
		feedEngine: engine,
		proxyMgr:   proxyMgr,
	}
}

// Register wires all LSP handlers onto a Server.
func (s *Service) Register(srv *Server) {
	srv.Handle("initialize", s.handleInitialize)
	srv.Handle("shutdown", s.handleShutdown)
	srv.Handle("textDocument/documentSymbol", s.handleDocumentSymbol)
	srv.Handle("workspace/symbol", s.handleWorkspaceSymbol)
	srv.Handle("textDocument/definition", s.handleDefinition)
	srv.Handle("textDocument/references", s.handleReferences)
	srv.Handle("textDocument/hover", s.handleHover)
	srv.Handle("textDocument/rename", s.handleRename)
	for _, method := range []string{"textDocument/completion", "textDocument/signatureHelp", "textDocument/formatting", "textDocument/codeAction"} {
		method := method
		srv.Handle(method, func(params json.RawMessage) (any, error) {
			var p struct {
				TextDocument TextDocumentIdentifier `json:"textDocument"`
			}
			if err := json.Unmarshal(params, &p); err != nil {
				return nil, err
			}
			if result, ok := s.proxyRequest(method, params, p.TextDocument.URI); ok {
				return result, nil
			}
			return nil, nil
		})
	}

	srv.OnNotify("initialized", func(params json.RawMessage) {
		s.buildIndex()
	})
	srv.OnNotify("textDocument/didOpen", s.handleDidOpen)
	srv.OnNotify("textDocument/didSave", s.handleDidSave)
	srv.OnNotify("textDocument/didChange", s.handleDidChange)
	srv.OnNotify("textDocument/didClose", s.handleDidClose)
	srv.OnNotify("exit", s.handleExit)
}

func (s *Service) handleInitialize(params json.RawMessage) (any, error) {
	if err := s.checkRunning(); err != nil {
		return nil, err
	}
	var p InitializeParams
	if err := json.Unmarshal(params, &p); err != nil {
		return nil, err
	}
	rootPath := uriToPath(p.RootURI)
	if rootPath == "" {
		rootPath = p.RootPath
	}
	s.mu.Lock()
	s.rootURI = p.RootURI
	s.rootPath = rootPath
	s.mu.Unlock()

	return InitializeResult{
		Capabilities: ServerCapabilities{
			TextDocumentSync:           SyncFull,
			DocumentSymbolProvider:     true,
			WorkspaceSymbolProvider:    true,
			DefinitionProvider:         true,
			ReferencesProvider:         true,
			HoverProvider:              true,
			RenameProvider:             true,
			CompletionProvider:         proxyCaps(s.proxyMgr),
			SignatureHelpProvider:      proxyCaps(s.proxyMgr),
			DocumentFormattingProvider: s.proxyMgr != nil,
			CodeActionProvider:         s.proxyMgr != nil,
		},
		ServerInfo: &ServerInfo{Name: "canopyls", Version: "0.1.0"},
	}, nil
}

func proxyCaps(mgr *proxy.Manager) any {
	if mgr != nil {
		return map[string]any{}
	}
	return nil
}
func (s *Service) handleShutdown(params json.RawMessage) (any, error) {
	s.shutdown.Store(true)
	s.stopSocket()
	if s.proxyMgr != nil {
		s.proxyMgr.Shutdown()
	}
	return nil, nil
}

// handleExit records the exit notification. The transport (Server)
// turns the notification into a clean end of Serve; this handler owns
// the service-side state, backend teardown and socket teardown.
func (s *Service) handleExit(params json.RawMessage) {
	s.exited.Store(true)
	s.stopSocket()
	if s.proxyMgr != nil {
		s.proxyMgr.Shutdown()
	}
}

// stopSocket stops the socket server, if any. The pointer is read under
// s.mu but Stop runs without holding it, since socket handlers acquire
// s.mu themselves.
func (s *Service) stopSocket() {
	s.mu.RLock()
	srv := s.socketSrv
	s.mu.RUnlock()
	if srv != nil {
		srv.Stop()
	}
}

// IsShutdown reports whether a shutdown request has been received.
func (s *Service) IsShutdown() bool { return s.shutdown.Load() }

// HasExited reports whether the exit notification has been received.
func (s *Service) HasExited() bool { return s.exited.Load() }

// errInvalidRequestAfterShutdown is returned by handlers invoked after
// shutdown so the transport answers -32600 rather than -32603.
func errInvalidRequestAfterShutdown() error {
	return &rpcCodedError{Code: -32600, Message: "invalid request: server has been shut down (send exit to terminate)"}
}

func (s *Service) checkRunning() error {
	if s.shutdown.Load() || s.exited.Load() {
		return errInvalidRequestAfterShutdown()
	}
	return nil
}

// proxyRequest tries to forward a request to the backend LSP.
// Returns (result, true) if backend handled it, (nil, false) to fall back to native.
func (s *Service) proxyRequest(method string, params json.RawMessage, fileURI string) (any, bool) {
	if s.proxyMgr == nil {
		return nil, false
	}
	cat := proxy.Categorize(method)
	if cat != proxy.RouteBackendWins {
		return nil, false
	}
	file := uriToPath(fileURI)
	b := s.proxyMgr.BackendForFile(file)
	if b == nil {
		return nil, false
	}
	result, err := b.Request(method, params)
	if err != nil {
		return nil, false
	}
	return json.RawMessage(result), true
}

// initFeeds registers VCS and compiler feeds once we know the workspace root.
func (s *Service) initFeeds() {
	s.mu.Lock()
	if s.feedsInitialized {
		s.mu.Unlock()
		return
	}
	s.feedsInitialized = true
	rootPath := s.rootPath
	s.mu.Unlock()

	if vcsFeed := feedvcs.Detect(rootPath); vcsFeed != nil {
		s.feedEngine.Register(vcsFeed)
	}
	if compilerFeed := feedcompiler.Detect(slog.Default()); compilerFeed != nil {
		s.feedEngine.Register(compilerFeed)
	}
}

func (s *Service) buildIndex() {
	s.mu.RLock()
	rootPath := s.rootPath
	needSocket := s.socketSrv == nil
	s.mu.RUnlock()
	if rootPath == "" {
		return
	}

	s.initFeeds()

	if needSocket {
		srv := s.StartSocket()
		s.mu.Lock()
		if s.socketSrv == nil {
			s.socketSrv = srv
		}
		s.mu.Unlock()
	}

	idx, err := s.builder.BuildPath(rootPath)
	if err != nil {
		return
	}

	graph := scope.NewGraph()
	ctx := &feeds.FeedContext{
		WorkspaceRoot: rootPath,
		Logger:        slog.Default(),
	}
	for _, f := range idx.Files {
		src, readErr := os.ReadFile(filepath.Join(rootPath, f.Path))
		if readErr != nil {
			continue
		}
		s.feedEngine.RunFile(graph, f.Path, src, f.Language, ctx)
	}

	for _, fs := range graph.FileScopes {
		scope.ResolveAllGraph(fs, graph)
	}

	s.mu.Lock()
	s.idx = idx
	s.scopeGraph = graph
	s.mu.Unlock()
}

// StartSocket starts the Unix socket server for CLI client queries.
// Call after handleInitialize sets rootPath.
func (s *Service) StartSocket() *socket.Server {
	s.mu.RLock()
	rootPath := s.rootPath
	s.mu.RUnlock()
	if rootPath == "" {
		return nil
	}
	srv := socket.NewServer(rootPath, slog.Default())
	srv.Handle("coverage", func(params json.RawMessage) (any, error) {
		s.mu.RLock()
		defer s.mu.RUnlock()
		if s.idx == nil {
			return map[string]any{"total_files": 0, "summary": map[string]any{}}, nil
		}
		return indexcoverage.Build(s.idx, indexcoverage.Options{IncludeGenerated: true, MaxFiles: 50})
	})

	srv.Handle("find_symbol", func(params json.RawMessage) (any, error) {
		var p struct {
			Query string `json:"query"`
			Limit int    `json:"limit"`
		}
		if err := json.Unmarshal(params, &p); err != nil {
			return nil, err
		}
		p.Query = strings.TrimSpace(p.Query)
		if p.Query == "" {
			return nil, fmt.Errorf("query required")
		}
		if p.Limit <= 0 {
			p.Limit = 50
		}
		s.mu.RLock()
		defer s.mu.RUnlock()
		if s.idx == nil {
			return []any{}, nil
		}
		query := strings.ToLower(p.Query)
		var results []map[string]any
		for _, f := range s.idx.Files {
			for _, sym := range f.Symbols {
				if strings.Contains(strings.ToLower(sym.Name), query) {
					results = append(results, map[string]any{"name": sym.Name, "kind": sym.Kind, "file": f.Path, "start_line": sym.StartLine, "end_line": sym.EndLine, "signature": sym.Signature})
				}
			}
		}
		sort.Slice(results, func(i, j int) bool {
			if results[i]["file"] != results[j]["file"] {
				return results[i]["file"].(string) < results[j]["file"].(string)
			}
			if results[i]["start_line"] != results[j]["start_line"] {
				return results[i]["start_line"].(int) < results[j]["start_line"].(int)
			}
			return results[i]["name"].(string) < results[j]["name"].(string)
		})
		if len(results) > p.Limit {
			results = results[:p.Limit]
		}
		if results == nil {
			return []any{}, nil
		}
		return results, nil
	})

	srv.Handle("ping", func(params json.RawMessage) (any, error) {
		return map[string]any{"ok": true}, nil
	})
	srv.Handle("status", func(params json.RawMessage) (any, error) {
		s.mu.RLock()
		root := s.rootPath
		openDocs := len(s.openDocs)
		files, symbols := 0, 0
		if s.idx != nil {
			files = len(s.idx.Files)
			for _, f := range s.idx.Files {
				symbols += len(f.Symbols)
			}
		}
		s.mu.RUnlock()
		feedCount := len(s.feedEngine.Feeds())
		return map[string]any{"root": root, "indexed_files": files, "symbols": symbols, "open_docs": openDocs, "feeds": feedCount}, nil
	})

	srv.Handle("feeds", func(params json.RawMessage) (any, error) {
		var result []map[string]any
		for _, f := range s.feedEngine.Feeds() {
			h := s.feedEngine.Health(f.Name())
			entry := map[string]any{
				"name":     f.Name(),
				"priority": f.Priority(),
				"active":   !h.Disabled,
				"health":   "healthy",
			}
			if h.Disabled {
				entry["health"] = "disabled"
			}
			if h.LastError != nil {
				entry["error"] = h.LastError.Error()
				entry["health"] = "degraded"
			}
			if !h.LastRun.IsZero() {
				entry["lastRun"] = h.LastRun.Format(time.RFC3339)
			}
			result = append(result, entry)
		}
		return result, nil
	})

	srv.Handle("refs", func(params json.RawMessage) (any, error) {
		var p struct {
			Symbol string `json:"symbol"`
		}
		if err := json.Unmarshal(params, &p); err != nil || p.Symbol == "" {
			return nil, fmt.Errorf("symbol required")
		}
		s.mu.RLock()
		defer s.mu.RUnlock()
		if s.idx == nil {
			return []any{}, nil
		}
		var refs []map[string]any
		for _, f := range s.idx.Files {
			for _, ref := range f.References {
				if ref.Name == p.Symbol {
					refs = append(refs, map[string]any{
						"file":   f.Path,
						"line":   ref.StartLine,
						"column": ref.StartColumn,
					})
				}
			}
		}
		return refs, nil
	})

	srv.Handle("blame", func(params json.RawMessage) (any, error) {
		var p struct {
			File string `json:"file"`
		}
		if err := json.Unmarshal(params, &p); err != nil || p.File == "" {
			return nil, fmt.Errorf("file required")
		}
		s.mu.RLock()
		defer s.mu.RUnlock()
		if s.scopeGraph == nil {
			return []any{}, nil
		}
		fs := s.scopeGraph.FileScope(p.File)
		if fs == nil {
			return []any{}, nil
		}
		var entities []map[string]any
		for _, d := range fs.Defs {
			entry := map[string]any{
				"name":      d.Name,
				"kind":      d.Kind,
				"startLine": d.Loc.StartLine,
				"endLine":   d.Loc.EndLine,
			}
			if author, ok := scope.GetMeta[string](&d, "vcs.last_author"); ok {
				entry["author"] = author
			}
			if commit, ok := scope.GetMeta[string](&d, "vcs.last_commit"); ok {
				entry["commit"] = commit
			}
			entities = append(entities, entry)
		}
		return entities, nil
	})

	srv.Handle("impact", func(params json.RawMessage) (any, error) {
		var p struct {
			Symbol string `json:"symbol"`
		}
		if err := json.Unmarshal(params, &p); err != nil || p.Symbol == "" {
			return nil, fmt.Errorf("symbol required")
		}
		s.mu.RLock()
		defer s.mu.RUnlock()
		if s.idx == nil {
			return map[string]any{"symbol": p.Symbol, "affected": []any{}}, nil
		}
		var affected []map[string]any
		for _, f := range s.idx.Files {
			for _, ref := range f.References {
				if ref.Name == p.Symbol {
					affected = append(affected, map[string]any{
						"name": ref.Name,
						"file": f.Path,
						"line": ref.StartLine,
					})
				}
			}
		}
		return map[string]any{"symbol": p.Symbol, "affected": affected}, nil
	})

	if err := srv.Start(); err != nil {
		slog.Error("failed to start socket server", "error", err)
		return nil
	}
	return srv
}

func (s *Service) handleDocumentSymbol(params json.RawMessage) (any, error) {
	if err := s.checkRunning(); err != nil {
		return nil, err
	}
	var p struct {
		TextDocument TextDocumentIdentifier `json:"textDocument"`
	}
	if err := json.Unmarshal(params, &p); err != nil {
		return nil, err
	}

	path := uriToPath(p.TextDocument.URI)
	relPath := relativeTo(path, s.rootPath)

	s.mu.RLock()
	text, isOpen := s.openDocs[path]
	if !isOpen {
		defer s.mu.RUnlock()
		if s.idx == nil {
			return []DocumentSymbol{}, nil
		}
		for _, f := range s.idx.Files {
			if f.Path == relPath {
				return symbolsToDocumentSymbols(f.Symbols), nil
			}
		}
		return []DocumentSymbol{}, nil
	}
	s.mu.RUnlock()
	if entry := grammars.DetectLanguage(path); entry != nil {
		entry.TagsQuery = treesitter.ResolveTagsQuery(*entry)
		if parser, err := treesitter.NewParser(*entry); err == nil {
			if summary, err := parser.Parse(path, []byte(text)); err == nil {
				return symbolsToDocumentSymbols(summary.Symbols), nil
			}
		}
	}

	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.idx == nil {
		return []DocumentSymbol{}, nil
	}
	for _, f := range s.idx.Files {
		if f.Path == relPath {
			return symbolsToDocumentSymbols(f.Symbols), nil
		}
	}
	return []DocumentSymbol{}, nil
}

func (s *Service) handleWorkspaceSymbol(params json.RawMessage) (any, error) {
	if err := s.checkRunning(); err != nil {
		return nil, err
	}
	var p struct {
		Query string `json:"query"`
	}
	if err := json.Unmarshal(params, &p); err != nil {
		return nil, err
	}

	s.mu.RLock()
	defer s.mu.RUnlock()

	if s.idx == nil {
		return []SymbolInformation{}, nil
	}

	query := strings.ToLower(p.Query)
	var results []SymbolInformation
	for _, f := range s.idx.Files {
		for _, sym := range f.Symbols {
			if query == "" || strings.Contains(strings.ToLower(sym.Name), query) {
				results = append(results, SymbolInformation{
					Name: sym.Name,
					Kind: symbolKindFromModel(sym.Kind),
					Location: LSPLocation{
						URI:   pathToURI(f.Path, s.rootPath),
						Range: symbolRange(sym),
					},
				})
			}
		}
	}
	return results, nil
}

func (s *Service) handleDidOpen(params json.RawMessage) {
	var p struct {
		TextDocument TextDocumentItem `json:"textDocument"`
	}
	if json.Unmarshal(params, &p) != nil {
		return
	}
	file := uriToPath(p.TextDocument.URI)
	s.mu.Lock()
	if s.openDocs == nil {
		s.openDocs = make(map[string]string)
	}
	s.openDocs[file] = p.TextDocument.Text
	s.mu.Unlock()
	if s.proxyMgr != nil {
		if b := s.proxyMgr.BackendForFile(file); b != nil {
			b.Notify("textDocument/didOpen", params)
		}
	}
}

func (s *Service) handleDidSave(params json.RawMessage) {
	// Forward to backend
	if s.proxyMgr != nil {
		var p struct {
			TextDocument struct {
				URI string `json:"uri"`
			} `json:"textDocument"`
		}
		if json.Unmarshal(params, &p) == nil {
			file := uriToPath(p.TextDocument.URI)
			if b := s.proxyMgr.BackendForFile(file); b != nil {
				b.Notify("textDocument/didSave", params)
			}
		}
	}

	// Existing index rebuild code follows...
	s.mu.RLock()
	rootPath := s.rootPath
	prev := s.idx
	s.mu.RUnlock()
	if rootPath == "" {
		return
	}

	newIdx, _, err := s.builder.BuildPathIncremental(context.Background(), rootPath, prev)
	if err != nil {
		return
	}

	graph := scope.NewGraph()
	ctx := &feeds.FeedContext{
		WorkspaceRoot: rootPath,
		Logger:        slog.Default(),
	}
	changed := make(map[string]bool)
	if prev == nil {
		for _, f := range newIdx.Files {
			changed[f.Path] = true
		}
	} else {
		old := make(map[string]model.FileSummary, len(prev.Files))
		for _, f := range prev.Files {
			old[f.Path] = f
		}
		for _, f := range newIdx.Files {
			p, ok := old[f.Path]
			if !ok || p.ModTimeUnixNano != f.ModTimeUnixNano || p.SizeBytes != f.SizeBytes {
				changed[f.Path] = true
			}
		}
	}
	if uri := func() string {
		var p struct {
			TextDocument TextDocumentIdentifier `json:"textDocument"`
		}
		_ = json.Unmarshal(params, &p)
		return p.TextDocument.URI
	}(); uri != "" {
		changed[relativeTo(uriToPath(uri), rootPath)] = true
	}
	for _, f := range newIdx.Files {
		if !changed[f.Path] {
			continue
		}
		src, readErr := os.ReadFile(filepath.Join(rootPath, f.Path))
		if readErr != nil {
			continue
		}
		s.feedEngine.RunFile(graph, f.Path, src, f.Language, ctx)
	}

	for _, fs := range graph.FileScopes {
		scope.ResolveAllGraph(fs, graph)
	}

	s.mu.Lock()
	s.idx = newIdx
	s.scopeGraph = graph
	s.mu.Unlock()
}

func (s *Service) handleDidChange(params json.RawMessage) {
	var p struct {
		TextDocument   TextDocumentIdentifier `json:"textDocument"`
		ContentChanges []struct {
			Text string `json:"text"`
		} `json:"contentChanges"`
	}
	if json.Unmarshal(params, &p) != nil {
		return
	}
	file := uriToPath(p.TextDocument.URI)
	if len(p.ContentChanges) > 0 {
		s.mu.Lock()
		if s.openDocs == nil {
			s.openDocs = make(map[string]string)
		}
		s.openDocs[file] = p.ContentChanges[len(p.ContentChanges)-1].Text
		s.mu.Unlock()
	}
	if s.proxyMgr != nil {
		if b := s.proxyMgr.BackendForFile(file); b != nil {
			b.Notify("textDocument/didChange", params)
		}
	}
}

func (s *Service) handleDidClose(params json.RawMessage) {
	var p struct {
		TextDocument TextDocumentIdentifier `json:"textDocument"`
	}
	if json.Unmarshal(params, &p) != nil {
		return
	}
	file := uriToPath(p.TextDocument.URI)
	s.mu.Lock()
	delete(s.openDocs, file)
	s.mu.Unlock()
	if s.proxyMgr != nil {
		if b := s.proxyMgr.BackendForFile(file); b != nil {
			b.Notify("textDocument/didClose", params)
		}
	}
}

func (s *Service) OpenDocumentText(uriOrPath string) (string, bool) {
	file := uriToPath(uriOrPath)
	s.mu.RLock()
	defer s.mu.RUnlock()
	text, ok := s.openDocs[file]
	return text, ok
}

func (s *Service) handleDefinition(params json.RawMessage) (any, error) {
	if err := s.checkRunning(); err != nil {
		return nil, err
	}
	var p struct {
		TextDocument TextDocumentIdentifier `json:"textDocument"`
		Position     Position               `json:"position"`
	}
	if err := json.Unmarshal(params, &p); err != nil {
		return nil, err
	}

	// Try proxy backend first
	if result, ok := s.proxyRequest("textDocument/definition", params, p.TextDocument.URI); ok {
		return result, nil
	}

	path := uriToPath(p.TextDocument.URI)
	relPath := relativeTo(path, s.rootPath)
	line := p.Position.Line + 1 // LSP is 0-based, model is 1-based

	s.mu.RLock()
	defer s.mu.RUnlock()

	if s.idx == nil {
		return nil, nil
	}

	// Try scope graph resolution first
	if s.scopeGraph != nil {
		fs := s.scopeGraph.FileScope(relPath)
		if fs != nil {
			for i := range fs.Refs {
				ref := &fs.Refs[i]
				// Scope locations carry 0-based byte columns, like the
				// LSP character offset, so require the cursor to fall
				// inside the reference span when one is recorded.
				if ref.Loc.StartLine == line && ref.Resolved != nil &&
					p.Position.Character >= ref.Loc.StartCol &&
					(ref.Loc.EndCol <= ref.Loc.StartCol || p.Position.Character < ref.Loc.EndCol) {
					return LSPLocation{
						URI: pathToURI(ref.Resolved.Loc.File, s.rootPath),
						Range: Range{
							Start: Position{Line: ref.Resolved.Loc.StartLine - 1, Character: ref.Resolved.Loc.StartCol},
							End:   Position{Line: ref.Resolved.Loc.EndLine - 1, Character: ref.Resolved.Loc.EndCol},
						},
					}, nil
				}
			}
		}
	}

	// Fall back to name-based resolution
	symbolName := s.symbolNameAtPosition(relPath, line, p.Position.Character)
	if symbolName == "" {
		return nil, nil
	}

	// Search for matching definition across the index
	for _, f := range s.idx.Files {
		for _, sym := range f.Symbols {
			if sym.Name == symbolName {
				return LSPLocation{
					URI:   pathToURI(f.Path, s.rootPath),
					Range: symbolRange(sym),
				}, nil
			}
		}
	}
	return nil, nil
}

func (s *Service) handleReferences(params json.RawMessage) (any, error) {
	if err := s.checkRunning(); err != nil {
		return nil, err
	}
	var p struct {
		TextDocument TextDocumentIdentifier `json:"textDocument"`
		Position     Position               `json:"position"`
	}
	if err := json.Unmarshal(params, &p); err != nil {
		return nil, err
	}

	// Try proxy backend first
	if result, ok := s.proxyRequest("textDocument/references", params, p.TextDocument.URI); ok {
		return result, nil
	}

	path := uriToPath(p.TextDocument.URI)
	relPath := relativeTo(path, s.rootPath)
	line := p.Position.Line + 1

	s.mu.RLock()
	defer s.mu.RUnlock()

	if s.idx == nil {
		return []LSPLocation{}, nil
	}

	symbolName := s.symbolNameAtPosition(relPath, line, p.Position.Character)
	if symbolName == "" {
		return []LSPLocation{}, nil
	}

	var locs []LSPLocation
	for _, f := range s.idx.Files {
		for _, ref := range f.References {
			if ref.Name == symbolName {
				locs = append(locs, LSPLocation{
					URI: pathToURI(f.Path, s.rootPath),
					Range: Range{
						Start: Position{Line: ref.StartLine - 1, Character: ref.StartColumn},
						End:   Position{Line: ref.EndLine - 1, Character: ref.EndColumn},
					},
				})
			}
		}
	}
	return locs, nil
}

func (s *Service) handleHover(params json.RawMessage) (any, error) {
	if err := s.checkRunning(); err != nil {
		return nil, err
	}
	var p struct {
		TextDocument TextDocumentIdentifier `json:"textDocument"`
		Position     Position               `json:"position"`
	}
	if err := json.Unmarshal(params, &p); err != nil {
		return nil, err
	}

	// Get native hover
	nativeResult := s.nativeHover(p.TextDocument.URI, p.Position)

	// Try to merge with backend hover
	if s.proxyMgr != nil {
		file := uriToPath(p.TextDocument.URI)
		if b := s.proxyMgr.BackendForFile(file); b != nil {
			backendResult, err := b.Request("textDocument/hover", params)
			if err == nil && backendResult != nil {
				var backendHover Hover
				if json.Unmarshal(backendResult, &backendHover) == nil && backendHover.Contents.Value != "" {
					if nativeResult != nil {
						backendHover.Contents.Value += "\n\n---\n\n" + nativeResult.Contents.Value
					}
					return backendHover, nil
				}
			}
		}
	}

	if nativeResult != nil {
		return *nativeResult, nil
	}
	return nil, nil
}

func (s *Service) nativeHover(uri string, pos Position) *Hover {
	path := uriToPath(uri)
	relPath := relativeTo(path, s.rootPath)
	line := pos.Line + 1

	s.mu.RLock()
	defer s.mu.RUnlock()

	if s.idx == nil {
		return nil
	}

	for _, f := range s.idx.Files {
		if f.Path != relPath {
			continue
		}
		for _, sym := range f.Symbols {
			if sym.StartLine <= line && line <= sym.EndLine {
				content := sym.Kind + " " + sym.Name
				if sym.Signature != "" {
					content = sym.Name + sym.Signature
				}
				return &Hover{
					Contents: MarkupContent{Kind: "markdown", Value: "```" + f.Language + "\n" + content + "\n```"},
				}
			}
		}
	}
	return nil
}

func (s *Service) handleRename(params json.RawMessage) (any, error) {
	if err := s.checkRunning(); err != nil {
		return nil, err
	}
	var p RenameParams
	if err := json.Unmarshal(params, &p); err != nil {
		return nil, err
	}

	// Try proxy backend first
	if result, ok := s.proxyRequest("textDocument/rename", params, p.TextDocument.URI); ok {
		return result, nil
	}

	path := uriToPath(p.TextDocument.URI)
	relPath := relativeTo(path, s.rootPath)
	line := p.Position.Line + 1

	s.mu.RLock()
	defer s.mu.RUnlock()

	if s.idx == nil {
		return nil, fmt.Errorf("index not ready")
	}

	symbolName := s.symbolNameAtPosition(relPath, line, p.Position.Character)
	if symbolName == "" {
		return nil, fmt.Errorf("no symbol at position")
	}

	// Collect all edits: definitions + references
	changes := make(map[string][]TextEdit)
	for _, f := range s.idx.Files {
		uri := pathToURI(f.Path, s.rootPath)
		for _, sym := range f.Symbols {
			if sym.Name == symbolName {
				changes[uri] = append(changes[uri], TextEdit{
					Range:   symbolNameRange(sym),
					NewText: p.NewName,
				})
			}
		}
		for _, ref := range f.References {
			if ref.Name == symbolName {
				changes[uri] = append(changes[uri], TextEdit{
					Range: Range{
						Start: Position{Line: ref.StartLine - 1, Character: ref.StartColumn},
						End:   Position{Line: ref.EndLine - 1, Character: ref.EndColumn},
					},
					NewText: p.NewName,
				})
			}
		}
	}

	return WorkspaceEdit{Changes: changes}, nil
}

func symbolNameRange(sym model.Symbol) Range {
	// Approximate: use the start line, first column
	return Range{
		Start: Position{Line: sym.StartLine - 1, Character: 0},
		End:   Position{Line: sym.StartLine - 1, Character: len(sym.Name)},
	}
}

// symbolNameAtPosition finds the symbol/reference name at a given cursor position.
//
// line is 1-based (the model convention); col is the 0-based LSP
// character offset in the line, as passed by the handlers reading
// Position.Character. Model references store 1-based, end-exclusive
// columns, so the cursor is converted (col+1) before range checks.
//
// Resolution is column-aware. When the source file can be read under
// the workspace root, the identifier token under the cursor decides:
// a symbol is only reported when its name is that token (so a cursor
// on a keyword or an unrelated identifier yields ""). Without the
// source text, references match only when the cursor lies inside
// their column span on the line, and symbols match only on their
// definition line instead of anywhere in their span — a cursor in a
// function body over unrelated text no longer resolves to the
// enclosing symbol.
func (s *Service) symbolNameAtPosition(relPath string, line, col int) string {
	if s == nil || s.idx == nil {
		return ""
	}
	var file *model.FileSummary
	for i := range s.idx.Files {
		if s.idx.Files[i].Path == relPath {
			file = &s.idx.Files[i]
			break
		}
	}
	if file == nil {
		return ""
	}

	if word, readable := s.sourceWordAtPosition(relPath, line, col); readable {
		if word == "" {
			return ""
		}
		for _, ref := range file.References {
			if ref.Name == word && refOnLine(ref, line, col) {
				return word
			}
		}
		for _, sym := range file.Symbols {
			if sym.Name == word && sym.StartLine <= line && line <= sym.EndLine {
				return word
			}
		}
		// The cursor is on a real identifier that is neither a known
		// symbol nor a reference on this line.
		return ""
	}

	// No readable source line: fall back to recorded spans.
	for _, ref := range file.References {
		if refOnLine(ref, line, col) && referenceColumnContains(ref, col) {
			return ref.Name
		}
	}
	for _, sym := range file.Symbols {
		if sym.StartLine == line {
			return sym.Name
		}
	}
	return ""
}

// refOnLine reports whether ref starts or ends on line (1-based).
func refOnLine(ref model.Reference, line, _ int) bool {
	return ref.StartLine <= line && line <= ref.EndLine
}

// referenceColumnContains reports whether the 0-based LSP column col
// falls inside ref's recorded 1-based, end-exclusive column span.
// References with no recorded columns (both zero) are treated as
// line-only matches, as are spans whose end column was never set
// (the identifier length is used instead).
func referenceColumnContains(ref model.Reference, col int) bool {
	if ref.StartColumn == 0 && ref.EndColumn == 0 {
		return true
	}
	modelCol := col + 1
	end := ref.EndColumn
	if end <= ref.StartColumn {
		end = ref.StartColumn + len(ref.Name)
	}
	return ref.StartColumn <= modelCol && modelCol < end
}

// sourceWordAtPosition extracts the identifier token under the cursor from
// the source file at relPath (resolved under the workspace root). The
// second result reports whether the line could be read at all: when
// it could, a cursor that is not on an identifier definitively
// resolves to nothing, whereas an unreadable file falls back to the
// recorded spans. col is treated as a rune offset, which matches LSP
// character semantics for the ASCII identifiers this index records.
func (s *Service) sourceWordAtPosition(relPath string, line, col int) (string, bool) {
	if s.rootPath == "" || line < 1 || col < 0 {
		return "", false
	}
	data, err := os.ReadFile(filepath.Join(s.rootPath, relPath))
	if err != nil {
		return "", false
	}
	lines := strings.Split(string(data), "\n")
	if line > len(lines) {
		return "", false
	}
	runes := []rune(lines[line-1])
	if col >= len(runes) || !isIdentifierRune(runes[col]) {
		return "", true
	}
	start := col
	for start > 0 && isIdentifierRune(runes[start-1]) {
		start--
	}
	end := col
	for end+1 < len(runes) && isIdentifierRune(runes[end+1]) {
		end++
	}
	return string(runes[start : end+1]), true
}

func isIdentifierRune(r rune) bool {
	return r == '_' || r == '$' ||
		('a' <= r && r <= 'z') || ('A' <= r && r <= 'Z') || ('0' <= r && r <= '9')
}

// --- Helpers ---

// uriToPath converts a file:// URI (or a plain path) to a filesystem
// path, decoding %XX escapes (e.g. %20 for a space). Malformed escapes
// are left untouched rather than failing the conversion, and a
// "localhost" authority is dropped.
func uriToPath(uri string) string {
	if !strings.HasPrefix(uri, "file://") {
		return uri
	}
	if parsed, err := url.Parse(uri); err == nil && parsed.Scheme == "file" {
		// url.Parse decodes percent-escapes into Path and keeps the
		// authority separate, so file:///repo/x and
		// file://localhost/repo/x both yield the local path.
		return parsed.Path
	}
	// Fallback for URIs url.Parse rejects (e.g. stray % sequences):
	// strip the scheme/authority by hand and unescape what we can.
	rest := strings.TrimPrefix(uri, "file://")
	if !strings.HasPrefix(rest, "/") {
		// Drop a non-empty authority segment (file://host/path).
		if idx := strings.Index(rest, "/"); idx >= 0 {
			rest = rest[idx:]
		}
	}
	if unescaped, err := url.PathUnescape(rest); err == nil {
		return unescaped
	}
	return rest
}

// pathToURI builds a file:// URI for relPath under root, percent-
// escaping characters such as spaces (%20) via net/url. An absolute
// relPath is used as-is; a relative one is joined onto root (or made
// root-relative when root is empty).
func pathToURI(relPath, root string) string {
	joined := relPath
	switch {
	case filepath.IsAbs(relPath):
		joined = filepath.Clean(relPath)
	case root != "":
		joined = filepath.Join(root, relPath)
	default:
		joined = filepath.Clean(relPath)
	}
	if !strings.HasPrefix(joined, "/") {
		joined = "/" + joined
	}
	return (&url.URL{Scheme: "file", Path: joined}).String()
}

// relativeTo returns abs relative to root when abs is root or lives
// underneath it, otherwise it returns the cleaned abs unchanged.
// Using filepath.Rel enforces a separator boundary: "/repo2/a.go" is
// not inside "/repo" even though it shares the "/repo" string prefix.
// An empty root (or a path that cannot be relativized, e.g. a
// relative path against an absolute root) yields abs unchanged.
func relativeTo(abs, root string) string {
	if root == "" {
		return abs
	}
	cleanAbs := filepath.Clean(abs)
	cleanRoot := filepath.Clean(root)
	rel, err := filepath.Rel(cleanRoot, cleanAbs)
	if err != nil {
		return cleanAbs
	}
	if rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return cleanAbs
	}
	return rel
}

func symbolRange(sym model.Symbol) Range {
	return Range{
		Start: Position{Line: sym.StartLine - 1, Character: 0},
		End:   Position{Line: sym.EndLine - 1, Character: 0},
	}
}

func symbolsToDocumentSymbols(syms []model.Symbol) []DocumentSymbol {
	result := make([]DocumentSymbol, 0, len(syms))
	for _, sym := range syms {
		r := symbolRange(sym)
		result = append(result, DocumentSymbol{
			Name:           sym.Name,
			Kind:           symbolKindFromModel(sym.Kind),
			Range:          r,
			SelectionRange: r,
		})
	}
	return result
}

func symbolKindFromModel(kind string) int {
	switch kind {
	case "function_definition":
		return SKFunction
	case "method_definition":
		return SKMethod
	case "class_definition":
		return SKClass
	case "interface_definition":
		return SKInterface
	case "struct_definition":
		return SKStruct
	case "enum_definition":
		return SKEnum
	case "type_definition":
		return SKClass
	case "constant_definition":
		return SKConstant
	case "variable_definition":
		return SKVariable
	case "module_definition":
		return SKModule
	case "constructor_definition":
		return SKConstructor
	default:
		return SKVariable
	}
}
