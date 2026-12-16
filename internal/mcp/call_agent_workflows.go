package mcp

import (
	"context"
	"fmt"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"m31labs.dev/canopy/internal/contextpack"
	"m31labs.dev/canopy/pkg/contextbundle"
	"m31labs.dev/canopy/pkg/contextbundle/lxrender"
	"m31labs.dev/canopy/pkg/index"
	"m31labs.dev/canopy/pkg/model"
	"m31labs.dev/canopy/pkg/xref"
)

type preloadedIndexOnly struct {
	idx  *model.Index
	snap contextbundle.Snapshot
}

func (p preloadedIndexOnly) Snapshot(ctx context.Context, root string) (*model.Index, contextbundle.Snapshot, error) {
	return p.idx, p.snap, nil
}

func (p preloadedIndexOnly) Refresh(ctx context.Context, root string, paths []string) (*model.Index, contextbundle.Snapshot, index.BuildStats, error) {
	return p.idx, p.snap, index.BuildStats{}, nil
}

type preloadedGraphOnly struct {
	graph *xref.Graph
}

func (p preloadedGraphOnly) Graph(ctx context.Context, idx *model.Index) (*xref.Graph, error) {
	return p.graph, nil
}

func (s *Service) buildDiffContextBundle(
	ctx context.Context,
	cachePath, rootPath string,
	opts contextpack.BundleOptions,
	changedPaths []string,
) (bundleResponse, error) {
	idx, graph, snap, err := s.loadFilteredIndexAndGraph(cachePath, rootPath, opts.IncludeGenerated, "")
	if err != nil {
		return bundleResponse{}, err
	}
	wm := s.workspaceManager()
	normalized := make([]string, 0, len(changedPaths))
	for _, p := range changedPaths {
		p = filepath.ToSlash(strings.TrimSpace(p))
		if p != "" {
			normalized = append(normalized, p)
		}
	}
	if opts.Tokens <= 0 {
		opts.Tokens = 4000
	}
	req := contextbundle.Request{
		Root: rootPath,
		Intent: contextbundle.TaskIntent{
			Kind:            opts.Mode,
			OriginalRequest: opts.Task,
			Focus:           opts.Focus,
			ChangedPaths:    normalized,
		},
		Budget:           contextbundle.Budget{TotalTokens: opts.Tokens},
		IncludeGenerated: opts.IncludeGenerated,
		LineNumbers:      opts.LineNumbers,
		OutputFormat:     opts.OutputFormat,
		PreviousReceipts: opts.PreviousReceipts,
	}
	svc := contextbundle.NewService(
		preloadedIndexOnly{idx: idx, snap: snap},
		lxrender.Renderer{},
		contextbundle.WithTokenizer(lxrender.Tokenizer{}),
		contextbundle.WithGraphProvider(preloadedGraphOnly{graph: graph}),
		contextbundle.WithRiskProvider(wm),
		contextbundle.WithReceiptStore(wm.Receipts()),
	)
	result, err := svc.Build(ctx, req)
	if err != nil {
		return bundleResponse{}, err
	}
	return bundleResponse{
		Content:  string(result.Content),
		Receipt:  result.Receipt,
		Manifest: result.Manifest,
	}, nil
}

func (s *Service) callContextForChange(args map[string]any) (any, error) {
	rootPath := s.stringArgOrDefault(args, "root", s.stringArgOrDefault(args, "path", s.defaultRoot))
	cachePath := s.stringArgOrDefault(args, "cache", s.defaultCache)
	tokens := intArg(args, "tokens", 4000)
	task := stringArg(args, "task")
	if strings.TrimSpace(task) == "" {
		task = "review and test impact of changed files"
	}
	includeGenerated := boolArg(args, "include_generated", false)

	changedPaths, err := optionalStringSliceArgStrict(args, "changed_paths")
	if err != nil {
		return nil, err
	}
	if len(changedPaths) == 0 {
		changedPaths, err = detectGitChangedPaths(rootPath)
		if err != nil {
			return nil, err
		}
	}
	opts := contextpack.BundleOptions{
		Mode:             contextbundle.TaskReview,
		Task:             task,
		Tokens:           tokens,
		IncludeGenerated: includeGenerated,
	}
	return s.buildDiffContextBundle(context.Background(), cachePath, rootPath, opts, changedPaths)
}

func detectGitChangedPaths(rootPath string) ([]string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", "-C", rootPath, "diff", "--name-only", "HEAD")
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("changed_paths omitted and git diff failed: %w", err)
	}
	var paths []string
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		line = strings.TrimSpace(line)
		if line != "" {
			paths = append(paths, filepath.ToSlash(line))
		}
	}
	sort.Strings(paths)
	return paths, nil
}

type pathHop struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	File      string `json:"file"`
	StartLine int    `json:"start_line"`
	EndLine   int    `json:"end_line"`
	Signature string `json:"signature,omitempty"`
}

func (s *Service) callExplainPath(args map[string]any) (any, error) {
	fromName, err := requireStringArg(args, "from")
	if err != nil {
		return nil, err
	}
	toName, err := requireStringArg(args, "to")
	if err != nil {
		return nil, err
	}
	maxDepth := intArg(args, "max_depth", 6)
	if maxDepth < 1 {
		maxDepth = 1
	} else if maxDepth > 12 {
		maxDepth = 12
	}
	target := s.stringArgOrDefault(args, "path", s.defaultRoot)
	cachePath := s.stringArgOrDefault(args, "cache", s.defaultCache)
	includeGenerated := boolArg(args, "include_generated", false)
	generator := stringArg(args, "generator")

	_, graph, _, err := s.loadFilteredIndexAndGraph(cachePath, target, includeGenerated, generator)
	if err != nil {
		return nil, err
	}

	starts, err := graph.FindDefinitions(fromName, false)
	if err != nil {
		return nil, err
	}
	targets, err := graph.FindDefinitions(toName, false)
	if err != nil {
		return nil, err
	}
	targetSet := make(map[string]bool, len(targets))
	for _, t := range targets {
		targetSet[t.ID] = true
	}
	if len(starts) == 0 || len(targetSet) == 0 {
		return map[string]any{
			"from":  fromName,
			"to":    toName,
			"found": false,
			"hops":  0,
			"path":  []pathHop{},
		}, nil
	}

	// Shortest path BFS across resolved outgoing edges.
	type nodeState struct {
		def   xref.Definition
		depth int
		prev  string
	}
	parent := make(map[string]nodeState)
	queue := make([]string, 0, len(starts))
	for _, st := range starts {
		if _, seen := parent[st.ID]; !seen {
			parent[st.ID] = nodeState{def: st, depth: 0, prev: ""}
			queue = append(queue, st.ID)
		}
	}

	matchedID := ""
	for i := 0; i < len(queue); i++ {
		curID := queue[i]
		cur := parent[curID]
		if targetSet[curID] {
			matchedID = curID
			break
		}
		if cur.depth >= maxDepth {
			continue
		}
		for _, edge := range graph.OutgoingEdges(curID) {
			callee := graph.EdgeCallee(edge)
			if callee == nil {
				continue
			}
			if _, seen := parent[callee.ID]; !seen {
				parent[callee.ID] = nodeState{def: *callee, depth: cur.depth + 1, prev: curID}
				queue = append(queue, callee.ID)
			}
		}
	}

	if matchedID == "" {
		return map[string]any{
			"from":  fromName,
			"to":    toName,
			"found": false,
			"hops":  0,
			"path":  []pathHop{},
		}, nil
	}

	var hops []pathHop
	for cur := matchedID; cur != ""; {
		st := parent[cur]
		hops = append(hops, pathHop{
			ID:        st.def.ID,
			Name:      st.def.Name,
			File:      st.def.File,
			StartLine: st.def.StartLine,
			EndLine:   st.def.EndLine,
			Signature: st.def.Signature,
		})
		cur = st.prev
	}
	for l, r := 0, len(hops)-1; l < r; l, r = l+1, r-1 {
		hops[l], hops[r] = hops[r], hops[l]
	}
	return map[string]any{
		"from":  fromName,
		"to":    toName,
		"found": true,
		"hops":  len(hops) - 1,
		"path":  hops,
	}, nil
}

type batchSymbolMatch struct {
	File      string `json:"file"`
	Kind      string `json:"kind"`
	Name      string `json:"name"`
	Signature string `json:"signature,omitempty"`
	StartLine int    `json:"start_line"`
	EndLine   int    `json:"end_line"`
}

func (s *Service) callBatchSymbols(args map[string]any) (any, error) {
	names, err := optionalStringSliceArgStrict(args, "names")
	if err != nil {
		return nil, err
	}
	if len(names) == 0 {
		return nil, fmt.Errorf("missing required parameter: names")
	}
	if len(names) > 50 {
		names = names[:50]
	}

	target := s.stringArgOrDefault(args, "path", s.defaultRoot)
	cachePath := s.stringArgOrDefault(args, "cache", s.defaultCache)
	idx, err := s.loadFilteredIndex(cachePath, target, boolArg(args, "include_generated", false), stringArg(args, "generator"))
	if err != nil {
		return nil, err
	}

	byName := make(map[string][]batchSymbolMatch)
	for _, f := range idx.Files {
		for _, sym := range f.Symbols {
			byName[sym.Name] = append(byName[sym.Name], batchSymbolMatch{
				File:      f.Path,
				Kind:      sym.Kind,
				Name:      sym.Name,
				Signature: sym.Signature,
				StartLine: sym.StartLine,
				EndLine:   sym.EndLine,
			})
		}
	}

	matches := make(map[string][]batchSymbolMatch)
	var missing []string
	seen := make(map[string]bool, len(names))
	for _, raw := range names {
		name := strings.TrimSpace(raw)
		if name == "" || seen[name] {
			continue
		}
		seen[name] = true
		if list := byName[name]; len(list) > 0 {
			matches[name] = list
		} else {
			missing = append(missing, name)
		}
	}
	if missing == nil {
		missing = []string{}
	}
	return map[string]any{
		"count":   len(matches),
		"matches": matches,
		"missing": missing,
	}, nil
}
