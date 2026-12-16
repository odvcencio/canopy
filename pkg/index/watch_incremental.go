package index

import (
	"container/list"
	"context"
	"maps"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/odvcencio/gotreesitter"

	"m31labs.dev/canopy/pkg/ignore"
	"m31labs.dev/canopy/pkg/lang"
	"m31labs.dev/canopy/pkg/lang/treesitter"
	"m31labs.dev/canopy/pkg/model"
)

// DefaultWatchStateMaxEntries caps the number of retained parse trees in a
// WatchState LRU cache so long-running watch sessions have bounded memory.
const DefaultWatchStateMaxEntries = 64

type WatchUpdateOptions struct {
	SubfileIncremental bool
}

// WatchState caches parse trees between watch updates. All exported and
// internal methods are safe for concurrent use; mu guards order and entries.
type WatchState struct {
	mu         sync.Mutex
	maxEntries int
	order      *list.List
	entries    map[string]*list.Element
}

type watchTreeEntry struct {
	path  string
	state watchTreeState
}

type watchTreeState struct {
	Source   []byte
	Tree     *gotreesitter.Tree
	Language string
}

func NewWatchState() *WatchState {
	return NewWatchStateWithLimit(DefaultWatchStateMaxEntries)
}

// NewWatchStateWithLimit creates a WatchState with an explicit LRU entry cap.
// A non-positive limit falls back to DefaultWatchStateMaxEntries.
func NewWatchStateWithLimit(maxEntries int) *WatchState {
	if maxEntries <= 0 {
		maxEntries = DefaultWatchStateMaxEntries
	}
	return &WatchState{
		maxEntries: maxEntries,
		order:      list.New(),
		entries:    make(map[string]*list.Element),
	}
}

func (s *WatchState) Len() int {
	if s == nil {
		return 0
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.entries)
}

func (s *WatchState) Release() {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for path := range s.entries {
		s.dropLocked(path)
	}
}

func (s *WatchState) Clear() {
	s.Release()
}

func (s *WatchState) drop(path string) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.dropLocked(path)
}

// dropLocked removes path from the cache. Caller must hold s.mu.
func (s *WatchState) dropLocked(path string) {
	elem, ok := s.entries[path]
	if !ok {
		return
	}
	entry := elem.Value.(*watchTreeEntry)
	if entry.state.Tree != nil {
		entry.state.Tree.Release()
	}
	s.order.Remove(elem)
	delete(s.entries, path)
}

func (s *WatchState) put(path string, next watchTreeState) {
	if s == nil {
		if next.Tree != nil {
			next.Tree.Release()
		}
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.order == nil {
		s.order = list.New()
	}
	if s.entries == nil {
		s.entries = make(map[string]*list.Element)
	}
	if s.maxEntries <= 0 {
		s.maxEntries = DefaultWatchStateMaxEntries
	}

	if elem, ok := s.entries[path]; ok {
		entry := elem.Value.(*watchTreeEntry)
		if entry.state.Tree != nil && entry.state.Tree != next.Tree {
			entry.state.Tree.Release()
		}
		entry.state = next
		s.order.MoveToFront(elem)
		return
	}

	elem := s.order.PushFront(&watchTreeEntry{path: path, state: next})
	s.entries[path] = elem
	for s.order.Len() > s.maxEntries {
		oldest := s.order.Back()
		if oldest == nil {
			break
		}
		evicted := oldest.Value.(*watchTreeEntry)
		if evicted.state.Tree != nil {
			evicted.state.Tree.Release()
		}
		s.order.Remove(oldest)
		delete(s.entries, evicted.path)
	}
}

func (s *WatchState) get(path string) (watchTreeState, bool) {
	if s == nil {
		return watchTreeState{}, false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	elem, ok := s.entries[path]
	if !ok {
		return watchTreeState{}, false
	}
	s.order.MoveToFront(elem)
	return elem.Value.(*watchTreeEntry).state, true
}

func shouldSkipWatchPath(root, absPath string, matcher *ignore.Matcher) bool {
	if shouldSkipIndexPath(root, absPath, false, matcher) {
		return true
	}
	relPath, err := filepath.Rel(root, absPath)
	if err != nil {
		return true
	}
	relPath = filepath.ToSlash(relPath)
	if relPath == "." {
		return false
	}
	skipDirs := DefaultSkipDirs()
	parts := strings.Split(relPath, "/")
	for i := 0; i < len(parts)-1; i++ {
		if skipDirs[parts[i]] {
			return true
		}
		dirRel := strings.Join(parts[:i+1], "/")
		if matcher != nil && matcher.Match(dirRel, true) {
			return true
		}
	}
	return false
}

func cloneConfigHashes(src map[string]string) map[string]string {
	if len(src) == 0 {
		return nil
	}
	dst := make(map[string]string, len(src))
	maps.Copy(dst, src)
	return dst
}

func (b *Builder) ApplyWatchChanges(current *model.Index, changedAbsPaths []string, state *WatchState, opts WatchUpdateOptions) (*model.Index, BuildStats, error) {
	stats := BuildStats{}
	if current == nil {
		return b.BuildPathIncremental(context.Background(), ".", nil)
	}
	if len(changedAbsPaths) == 0 {
		next, nextStats, err := b.BuildPathIncremental(context.Background(), current.Root, current)
		if err != nil {
			return nil, stats, err
		}
		if len(next.ConfigHashes) == 0 && len(current.ConfigHashes) > 0 {
			next.ConfigHashes = cloneConfigHashes(current.ConfigHashes)
		}
		if state != nil {
			state.Clear()
		}
		return next, nextStats, nil
	}

	root := filepath.Clean(current.Root)
	changedRel := normalizeChangedPaths(root, changedAbsPaths)
	if len(changedRel) == 0 {
		return current, stats, nil
	}

	stats.CandidateFiles = len(changedRel)

	filesByPath := make(map[string]model.FileSummary, len(current.Files))
	for _, file := range current.Files {
		filesByPath[file.Path] = file
	}
	errorsByPath := make(map[string]model.ParseError, len(current.Errors))
	for _, parseErr := range current.Errors {
		errorsByPath[parseErr.Path] = parseErr
	}

	changed := make([]string, 0, len(changedRel))
	for relPath := range changedRel {
		changed = append(changed, relPath)
	}
	sort.Strings(changed)

	for _, relPath := range changed {
		absPath := filepath.Join(root, filepath.FromSlash(relPath))
		if shouldSkipWatchPath(root, absPath, b.ignore) {
			delete(filesByPath, relPath)
			delete(errorsByPath, relPath)
			if state != nil {
				state.drop(relPath)
			}
			continue
		}

		info, err := os.Stat(absPath)
		if err != nil {
			if os.IsNotExist(err) {
				delete(filesByPath, relPath)
				delete(errorsByPath, relPath)
				if state != nil {
					state.drop(relPath)
				}
				continue
			}
			return nil, stats, err
		}
		if info.IsDir() {
			continue
		}

		source, readErr := os.ReadFile(absPath)
		if readErr != nil {
			delete(filesByPath, relPath)
			errorsByPath[relPath] = model.ParseError{
				Path:  relPath,
				Error: readErr.Error(),
			}
			if state != nil {
				state.drop(relPath)
			}
			continue
		}

		parser, ok := b.parserForPathWithContent(absPath, source)
		if !ok || !parserReadyForIndex(parser) {
			delete(filesByPath, relPath)
			delete(errorsByPath, relPath)
			if state != nil {
				state.drop(relPath)
			}
			continue
		}

		summary, parseErr := parseWatchFile(relPath, absPath, source, info, parser, state, opts.SubfileIncremental)
		if parseErr != nil {
			delete(filesByPath, relPath)
			errorsByPath[relPath] = model.ParseError{
				Path:  relPath,
				Error: parseErr.Error(),
			}
			if state != nil {
				state.drop(relPath)
			}
			continue
		}

		if b.detector != nil {
			summary.Generated = b.detector.Detect(relPath, source)
		}

		delete(errorsByPath, relPath)
		filesByPath[relPath] = summary
		stats.ParsedFiles++
	}

	next := &model.Index{
		Version:     schemaVersion,
		Root:        root,
		GeneratedAt: time.Now().UTC(),
	}
	if len(b.configHashes) > 0 {
		next.ConfigHashes = cloneConfigHashes(b.configHashes)
	} else if len(current.ConfigHashes) > 0 {
		next.ConfigHashes = cloneConfigHashes(current.ConfigHashes)
	}

	paths := make([]string, 0, len(filesByPath))
	for relPath := range filesByPath {
		paths = append(paths, relPath)
	}
	sort.Strings(paths)
	for _, relPath := range paths {
		next.Files = append(next.Files, filesByPath[relPath])
		if !changedRel[relPath] {
			stats.ReusedFiles++
		}
	}

	errorPaths := make([]string, 0, len(errorsByPath))
	for relPath := range errorsByPath {
		errorPaths = append(errorPaths, relPath)
	}
	sort.Strings(errorPaths)
	for _, relPath := range errorPaths {
		next.Errors = append(next.Errors, errorsByPath[relPath])
	}

	return next, stats, nil
}

type watchTreesitterParser interface {
	TreesitterParser() (*treesitter.Parser, error)
}

func parseWatchFile(relPath, absPath string, source []byte, info os.FileInfo, parser lang.Parser, state *WatchState, subfileIncremental bool) (model.FileSummary, error) {
	if tsParser, ok, err := resolveWatchTreesitterParser(parser); err != nil {
		return model.FileSummary{}, err
	} else if ok {
		var (
			fileSummary model.FileSummary
			tree        *gotreesitter.Tree
			err         error
		)

		if subfileIncremental {
			if previous, hasPrevious := state.get(relPath); hasPrevious && previous.Tree != nil && previous.Language == parser.Language() {
				// ParseIncrementalWithTree may call oldTree.Edit, mutating the cached
				// tree in place. Whatever happens next, the cached entry must not
				// keep pairing that mutated tree with the pre-edit previous.Source.
				fileSummary, tree, err = tsParser.ParseIncrementalWithTree(absPath, source, previous.Source, previous.Tree)
				if err != nil {
					state.drop(relPath)
					return model.FileSummary{}, err
				}
				if tree == nil {
					// Incremental path produced no tree (fallback): evict the stale,
					// possibly edited cache entry before the full reparse below.
					state.drop(relPath)
				}
			}
		}

		if tree == nil {
			fileSummary, tree, err = tsParser.ParseWithTree(absPath, source)
			if err != nil {
				return model.FileSummary{}, err
			}
		}

		fileSummary.Path = relPath
		fileSummary.Language = parser.Language()
		fileSummary.SizeBytes = info.Size()
		fileSummary.ModTimeUnixNano = info.ModTime().UnixNano()
		for i := range fileSummary.Symbols {
			fileSummary.Symbols[i].File = relPath
		}
		for i := range fileSummary.References {
			fileSummary.References[i].File = relPath
		}

		state.put(relPath, watchTreeState{
			Source:   append([]byte(nil), source...),
			Tree:     tree,
			Language: parser.Language(),
		})

		return fileSummary, nil
	}

	fileSummary, err := parser.Parse(absPath, source)
	if err != nil {
		return model.FileSummary{}, err
	}
	fileSummary.Path = relPath
	fileSummary.Language = parser.Language()
	fileSummary.SizeBytes = info.Size()
	fileSummary.ModTimeUnixNano = info.ModTime().UnixNano()
	for i := range fileSummary.Symbols {
		fileSummary.Symbols[i].File = relPath
	}
	for i := range fileSummary.References {
		fileSummary.References[i].File = relPath
	}
	if state != nil {
		state.drop(relPath)
	}
	return fileSummary, nil
}

func resolveWatchTreesitterParser(parser lang.Parser) (*treesitter.Parser, bool, error) {
	if tsParser, ok := parser.(*treesitter.Parser); ok {
		return tsParser, true, nil
	}
	if lazy, ok := parser.(watchTreesitterParser); ok {
		tsParser, err := lazy.TreesitterParser()
		if err != nil {
			return nil, true, err
		}
		return tsParser, true, nil
	}
	return nil, false, nil
}

func normalizeChangedPaths(root string, changedAbsPaths []string) map[string]bool {
	normalized := map[string]bool{}
	root = filepath.Clean(root)
	for _, rawPath := range changedAbsPaths {
		text := strings.TrimSpace(rawPath)
		if text == "" {
			continue
		}
		absPath := filepath.Clean(text)
		if !filepath.IsAbs(absPath) {
			if resolved, err := filepath.Abs(absPath); err == nil {
				absPath = filepath.Clean(resolved)
			}
		}

		relPath, err := filepath.Rel(root, absPath)
		if err != nil || strings.HasPrefix(relPath, "..") {
			continue
		}
		relPath = filepath.ToSlash(filepath.Clean(relPath))
		if relPath == "." || relPath == "" {
			continue
		}
		normalized[relPath] = true
	}
	return normalized
}
