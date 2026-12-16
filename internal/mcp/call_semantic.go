package mcp

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sync"
	"syscall"

	"m31labs.dev/canopy/pkg/model"
	"m31labs.dev/canopy/pkg/vectorindex"
)

type semanticResult struct {
	Hits  []vectorindex.SearchHit `json:"hits"`
	Count int                     `json:"count"`
}

type semanticWorkspaceKey struct {
	target, cache, generator string
	includeGenerated         bool
}

type semanticWorkspace struct {
	mu       sync.Mutex
	snapshot *model.Index
	root     string
	index    *vectorindex.Index
}

func (m *workspaceManager) semanticIndex(ctx context.Context, key semanticWorkspaceKey, overrideRoot bool) (*vectorindex.Index, error) {
	m.semanticMu.Lock()
	entry := m.semantic[key]
	if entry == nil {
		entry = &semanticWorkspace{}
		m.semantic[key] = entry
	}
	m.semanticMu.Unlock()

	entry.mu.Lock()
	defer entry.mu.Unlock()
	idx, snap, err := m.FilteredSnapshot(ctx, key.target, key.cache, key.includeGenerated, key.generator)
	if err != nil {
		return nil, err
	}
	root := idx.Root
	if key.cache != "" && overrideRoot {
		root = snap.Root
	}
	if entry.snapshot == idx && entry.root == root {
		return entry.index, nil
	}

	// The default view can share a companion with the structural cache.
	// Other generated-source views have their own in-memory entries.
	var companion string
	if !key.includeGenerated && key.generator == "" {
		cache := key.cache
		if cache == "" {
			auto := filepath.Join(root, ".canopy", "index.json")
			if _, err := os.Stat(auto); err == nil {
				cache = auto
			}
		}
		companion = vectorindex.DefaultVectorCachePath(cache)
	}
	opts := vectorindex.BuildOptions{Context: ctx}
	vectors, err := vectorindex.LoadOrBuild(idx, root, companion, opts)
	if companion != "" && (errors.Is(err, fs.ErrPermission) || errors.Is(err, syscall.EROFS)) {
		vectors, err = vectorindex.BuildFromIndex(idx, root, opts)
	}
	if err != nil {
		return nil, err
	}
	entry.snapshot, entry.root, entry.index = idx, root, vectors
	return vectors, nil
}

func (s *Service) callSemantic(args map[string]any) (any, error) {
	query, err := requiredStringArg(args, "query")
	if err != nil {
		return nil, err
	}
	top := intArg(args, "top", vectorindex.DefaultTop)
	if top <= 0 {
		return nil, fmt.Errorf("top must be positive")
	}

	ctx := context.Background()
	var semantic *vectorindex.Index
	if saved := stringArg(args, "vector_index"); saved != "" {
		semantic, err = vectorindex.Open(saved)
		if err != nil {
			return nil, fmt.Errorf("open semantic index: %w", err)
		}
	} else {
		cache, target := s.resolveTarget(
			s.stringArgOrDefault(args, "cache", s.defaultCache),
			s.stringArgOrDefault(args, "path", s.defaultRoot),
		)
		semantic, err = s.workspaceManager().semanticIndex(ctx, semanticWorkspaceKey{
			target: workspacePath(target), cache: workspacePath(cache),
			includeGenerated: boolArg(args, "include_generated", false),
			generator:        stringArg(args, "generator"),
		}, stringArg(args, "path") != "" || target != ".")
		if err != nil {
			return nil, err
		}
	}
	opts := vectorindex.SearchOptions{
		Top:      top,
		Language: stringArg(args, "lang"),
		Path:     stringArg(args, "file"),
		Kind:     stringArg(args, "kind"),
		FastScan: boolArg(args, "fastscan", false),
	}
	var hits []vectorindex.SearchHit
	if boolArg(args, "hybrid", true) {
		hits, err = semantic.HybridSearch(ctx, query, vectorindex.HybridSearchOptions(opts))
	} else {
		hits, err = semantic.Search(ctx, query, opts)
	}
	if err != nil {
		return nil, err
	}
	return semanticResult{Hits: hits, Count: len(hits)}, nil
}
