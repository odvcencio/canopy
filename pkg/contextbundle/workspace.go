package contextbundle

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/sync/singleflight"

	"m31labs.dev/canopy/pkg/index"
	"m31labs.dev/canopy/pkg/model"
	"m31labs.dev/canopy/pkg/testmap"
	"m31labs.dev/canopy/pkg/xref"
)

// WorkspaceTTL is how long a warm workspace remains cached after its last
// reference before it becomes eligible for reload on next access (spec 10.4).
const WorkspaceTTL = 15 * time.Minute

type workspaceKey struct {
	root      string
	cachePath string
}

type workspaceVariant struct {
	mu          sync.RWMutex
	idx         *model.Index
	graph       *xref.Graph
	graphFlight singleflight.Group
}

// Workspace holds one refreshable index and call graph for a canonical
// (root, cachePath) pair (spec 10.4).
type Workspace struct {
	Root      string
	CachePath string
	Index     *model.Index
	Graph     *xref.Graph
	Snapshot  Snapshot
	Refreshed time.Time

	mu          sync.RWMutex
	refresh     singleflight.Group
	graphFlight singleflight.Group
	riskFlight  singleflight.Group
	variants    map[string]*workspaceVariant
	riskPcts    map[string]float64
	riskReady   bool
}

func (w *Workspace) snapshotState() (*model.Index, *xref.Graph, Snapshot, time.Time) {
	w.mu.RLock()
	defer w.mu.RUnlock()
	return w.Index, w.Graph, w.Snapshot, w.Refreshed
}

func (w *Workspace) setState(idx *model.Index, graph *xref.Graph, snap Snapshot) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.Index = idx
	w.Graph = graph
	w.Snapshot = snap
	w.Refreshed = time.Now()
	w.variants = nil
	w.riskPcts = nil
	w.riskReady = false
}

func (w *Workspace) clearState() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.Index = nil
	w.Graph = nil
	w.Snapshot = Snapshot{}
	w.Refreshed = time.Time{}
	w.variants = nil
	w.riskPcts = nil
	w.riskReady = false
}

func (w *Workspace) ensureBaseGraph(idx *model.Index, counter *atomic.Int64) (*xref.Graph, error) {
	w.mu.RLock()
	if w.Index == idx && w.Graph != nil {
		g := w.Graph
		w.mu.RUnlock()
		return g, nil
	}
	w.mu.RUnlock()

	res, err, _ := w.graphFlight.Do("graph", func() (any, error) {
		w.mu.RLock()
		if w.Index == idx && w.Graph != nil {
			g := w.Graph
			w.mu.RUnlock()
			return g, nil
		}
		w.mu.RUnlock()

		graph, err := xref.Build(idx)
		if err != nil {
			return nil, err
		}
		if counter != nil {
			counter.Add(1)
		}
		g := &graph
		w.mu.Lock()
		if w.Index == idx {
			w.Graph = g
		}
		w.mu.Unlock()
		return g, nil
	})
	if err != nil {
		return nil, err
	}
	return res.(*xref.Graph), nil
}

func (w *Workspace) getOrCreateVariant(baseIdx *model.Index, includeGenerated bool, generator string) (*workspaceVariant, *model.Index) {
	generator = strings.TrimSpace(generator)
	if generator == "" && (includeGenerated || !hasGeneratedFiles(baseIdx)) {
		return nil, baseIdx
	}
	key := "no-gen"
	if generator != "" {
		key = "gen:" + generator
	}

	w.mu.RLock()
	if w.Index == baseIdx && w.variants != nil {
		if v, ok := w.variants[key]; ok {
			w.mu.RUnlock()
			return v, v.idx
		}
	}
	w.mu.RUnlock()

	var filtered *model.Index
	if generator != "" {
		filtered = baseIdx.FilterByGenerator(generator)
	} else {
		filtered = baseIdx.WithoutGenerated()
	}

	w.mu.Lock()
	defer w.mu.Unlock()
	if w.Index != baseIdx {
		return &workspaceVariant{idx: filtered}, filtered
	}
	if w.variants == nil {
		w.variants = make(map[string]*workspaceVariant, 2)
	}
	if existing, ok := w.variants[key]; ok {
		return existing, existing.idx
	}
	v := &workspaceVariant{idx: filtered}
	w.variants[key] = v
	return v, filtered
}

func (v *workspaceVariant) ensureGraph(counter *atomic.Int64) (*xref.Graph, error) {
	v.mu.RLock()
	if v.graph != nil {
		g := v.graph
		v.mu.RUnlock()
		return g, nil
	}
	v.mu.RUnlock()

	res, err, _ := v.graphFlight.Do("graph", func() (any, error) {
		v.mu.RLock()
		if v.graph != nil {
			g := v.graph
			v.mu.RUnlock()
			return g, nil
		}
		v.mu.RUnlock()

		graph, err := xref.Build(v.idx)
		if err != nil {
			return nil, err
		}
		if counter != nil {
			counter.Add(1)
		}
		g := &graph
		v.mu.Lock()
		v.graph = g
		v.mu.Unlock()
		return g, nil
	})
	if err != nil {
		return nil, err
	}
	return res.(*xref.Graph), nil
}

func hasGeneratedFiles(idx *model.Index) bool {
	if idx == nil {
		return false
	}
	for i := range idx.Files {
		if idx.Files[i].Generated != nil {
			return true
		}
	}
	return false
}

// WorkspaceManager is the production IndexProvider and GraphProvider. It
// maintains one refreshable Workspace per canonical (root, cachePath) pair and
// uses singleflight so concurrent callers never build duplicate indexes or
// xref graphs for the same workspace (spec 10.3, 10.4).
type WorkspaceManager struct {
	mu          sync.Mutex
	workspaces  map[workspaceKey]*Workspace
	excludes    []string
	receipts    *MemoryReceiptStore
	indexBuilds atomic.Int64
	graphBuilds atomic.Int64
}

// NewWorkspaceManager constructs an empty manager. excludePatterns are
// gitignore-style patterns applied on top of workspace ignore rules, matching
// the CLI's --exclude flag.
func NewWorkspaceManager(excludePatterns ...string) *WorkspaceManager {
	return &WorkspaceManager{
		workspaces: make(map[workspaceKey]*Workspace),
		excludes:   excludePatterns,
		receipts:   NewMemoryReceiptStore(256),
	}
}

// Receipts returns the manager's shared in-memory receipt store.
func (m *WorkspaceManager) Receipts() ReceiptStore {
	return m.receipts
}

// RiskPercentiles implements RiskProvider with per-workspace snapshot caching
// so repeated context bundle calls do not re-run complexity and risk analysis
// while the workspace snapshot is unchanged.
func (m *WorkspaceManager) RiskPercentiles(ctx context.Context, idx *model.Index, graph *xref.Graph, root string, paths []string) (map[string]float64, error) {
	if idx == nil {
		return nil, nil
	}
	if ws, _ := m.findWorkspaceForIndex(idx); ws != nil {
		ws.mu.RLock()
		if ws.Index == idx && ws.riskReady {
			cached := ws.riskPcts
			ws.mu.RUnlock()
			return cached, nil
		}
		ws.mu.RUnlock()

		res, err, _ := ws.riskFlight.Do("risk", func() (any, error) {
			ws.mu.RLock()
			if ws.Index == idx && ws.riskReady {
				cached := ws.riskPcts
				ws.mu.RUnlock()
				return cached, nil
			}
			ws.mu.RUnlock()

			allPaths := make([]string, 0, len(idx.Files))
			for _, f := range idx.Files {
				allPaths = append(allPaths, f.Path)
			}
			pcts, err := (pkgRiskProvider{}).RiskPercentiles(ctx, idx, graph, root, allPaths)
			if err != nil {
				return nil, err
			}
			ws.mu.Lock()
			if ws.Index == idx {
				ws.riskPcts = pcts
				ws.riskReady = true
			}
			ws.mu.Unlock()
			return pcts, nil
		})
		if err != nil {
			return nil, err
		}
		if res == nil {
			return nil, nil
		}
		return res.(map[string]float64), nil
	}
	return (pkgRiskProvider{}).RiskPercentiles(ctx, idx, graph, root, paths)
}

// IndexBuildCount returns the number of index loads/builds performed by this manager.
func (m *WorkspaceManager) IndexBuildCount() int64 {
	return m.indexBuilds.Load()
}

// GraphBuildCount returns the number of xref.Build calls performed by this manager.
func (m *WorkspaceManager) GraphBuildCount() int64 {
	return m.graphBuilds.Load()
}

// canonicalRoot returns the absolute, cleaned path for root with symlinks
// resolved when the path exists, so symlinked roots share cache and
// singleflight entries. Missing paths fall back to the cleaned absolute path.
func canonicalRoot(root string) (string, error) {
	abs, err := filepath.Abs(root)
	if err != nil {
		return "", err
	}
	clean := filepath.Clean(abs)
	if resolved, err := filepath.EvalSymlinks(clean); err == nil {
		return resolved, nil
	}
	return clean, nil
}

func (m *WorkspaceManager) getOrCreate(key workspaceKey) *Workspace {
	m.mu.Lock()
	defer m.mu.Unlock()
	ws, ok := m.workspaces[key]
	if !ok {
		ws = &Workspace{Root: key.root, CachePath: key.cachePath}
		m.workspaces[key] = ws
	}
	return ws
}

// Invalidate drops cached index and graph state for (root, cachePath).
// Callers should invoke this after mutating files on disk (for example via
// refactoring writes) to force immediate refresh on the next read.
func (m *WorkspaceManager) Invalidate(root, cachePath string) {
	canonicalCache := ""
	if strings.TrimSpace(cachePath) != "" {
		if c, err := canonicalRoot(cachePath); err == nil {
			canonicalCache = c
		} else {
			canonicalCache = filepath.Clean(cachePath)
		}
	}
	canonicalR := ""
	if strings.TrimSpace(root) != "" {
		if c, err := canonicalRoot(root); err == nil {
			canonicalR = c
		} else {
			canonicalR = filepath.Clean(root)
		}
	}
	m.mu.Lock()
	ws, ok := m.workspaces[workspaceKey{root: canonicalR, cachePath: canonicalCache}]
	m.mu.Unlock()
	if ok {
		ws.clearState()
	}
}

// Snapshot returns the current index and snapshot identity for root,
// rebuilding only when the workspace is missing, past its TTL, or the
// worktree/config snapshot digest has changed (spec 10.4, 10.5).
func (m *WorkspaceManager) Snapshot(ctx context.Context, root string) (*model.Index, Snapshot, error) {
	idx, snap, _, err := m.snapshotInternal(ctx, root, "")
	return idx, snap, err
}

// SnapshotWithCache returns the cached index and snapshot for (root, cachePath).
// When cachePath is non-empty, it treats cachePath as an explicit index
// snapshot and invalidates only when the cache file's size or modtime changes.
// When cachePath is empty, it mirrors Snapshot(ctx, root).
func (m *WorkspaceManager) SnapshotWithCache(ctx context.Context, root, cachePath string) (*model.Index, Snapshot, error) {
	idx, snap, _, err := m.snapshotInternal(ctx, root, cachePath)
	return idx, snap, err
}

// FilteredSnapshot returns a cached (and optionally generated-filtered) index
// and snapshot for (root, cachePath) without building the xref graph.
func (m *WorkspaceManager) FilteredSnapshot(ctx context.Context, root, cachePath string, includeGenerated bool, generator string) (*model.Index, Snapshot, error) {
	baseIdx, snap, ws, err := m.snapshotInternal(ctx, root, cachePath)
	if err != nil {
		return nil, Snapshot{}, err
	}
	_, filteredIdx := ws.getOrCreateVariant(baseIdx, includeGenerated, generator)
	return filteredIdx, snap, nil
}

// FilteredSnapshotAndGraph returns both the cached (optionally filtered) index
// and its cached xref graph for (root, cachePath), building each at most once
// per unchanged workspace snapshot.
func (m *WorkspaceManager) FilteredSnapshotAndGraph(ctx context.Context, root, cachePath string, includeGenerated bool, generator string) (*model.Index, *xref.Graph, Snapshot, error) {
	baseIdx, snap, ws, err := m.snapshotInternal(ctx, root, cachePath)
	if err != nil {
		return nil, nil, Snapshot{}, err
	}
	variant, filteredIdx := ws.getOrCreateVariant(baseIdx, includeGenerated, generator)
	if variant == nil {
		graph, err := ws.ensureBaseGraph(baseIdx, &m.graphBuilds)
		if err != nil {
			return nil, nil, Snapshot{}, err
		}
		return baseIdx, graph, snap, nil
	}
	graph, err := variant.ensureGraph(&m.graphBuilds)
	if err != nil {
		return nil, nil, Snapshot{}, err
	}
	return filteredIdx, graph, snap, nil
}

func (m *WorkspaceManager) snapshotInternal(ctx context.Context, root, cachePath string) (*model.Index, Snapshot, *Workspace, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	cachePath = strings.TrimSpace(cachePath)
	if cachePath != "" {
		return m.snapshotExplicitCache(root, cachePath)
	}

	canonical, err := canonicalRoot(root)
	if err != nil {
		return nil, Snapshot{}, nil, err
	}
	ws := m.getOrCreate(workspaceKey{root: canonical})

	current, err := ComputeSnapshot(canonical)
	if err != nil {
		return nil, Snapshot{}, nil, err
	}

	cachedIdx, _, cachedSnap, refreshed := ws.snapshotState()
	if cachedIdx != nil && cachedSnap.ID == current.ID && time.Since(refreshed) < WorkspaceTTL {
		return cachedIdx, cachedSnap, ws, nil
	}

	result, err, _ := ws.refresh.Do("snapshot", func() (any, error) {
		// Re-check inside the singleflight critical section: another caller
		// may have already refreshed while we waited to acquire it.
		idx2, _, snap2, refreshed2 := ws.snapshotState()
		if idx2 != nil && snap2.ID == current.ID && time.Since(refreshed2) < WorkspaceTTL {
			return idx2, nil
		}

		idx, err := m.loadOrBuildIndex(ctx, canonical, idx2)
		if err != nil {
			return nil, err
		}
		m.indexBuilds.Add(1)
		snap, err := ComputeSnapshot(canonical)
		if err != nil {
			return nil, err
		}
		ws.setState(idx, nil, snap)
		return idx, nil
	})
	if err != nil {
		return nil, Snapshot{}, nil, err
	}
	idx := result.(*model.Index)
	_, _, snap, _ := ws.snapshotState()
	return idx, snap, ws, nil
}

func (m *WorkspaceManager) snapshotExplicitCache(root, cachePath string) (*model.Index, Snapshot, *Workspace, error) {
	canonicalCache, err := canonicalRoot(cachePath)
	if err != nil {
		return nil, Snapshot{}, nil, err
	}
	canonicalR := ""
	if strings.TrimSpace(root) != "" {
		if r, rErr := canonicalRoot(root); rErr == nil {
			canonicalR = r
		}
	}
	info, err := os.Stat(canonicalCache)
	if err != nil {
		return nil, Snapshot{}, nil, err
	}
	current := Snapshot{
		Kind: "cache",
		ID:   fmt.Sprintf("cache:%s:%d:%d", canonicalCache, info.Size(), info.ModTime().UnixNano()),
		Root: canonicalR,
	}

	ws := m.getOrCreate(workspaceKey{root: canonicalR, cachePath: canonicalCache})
	cachedIdx, _, cachedSnap, refreshed := ws.snapshotState()
	if cachedIdx != nil && cachedSnap.ID == current.ID && time.Since(refreshed) < WorkspaceTTL {
		return cachedIdx, cachedSnap, ws, nil
	}

	result, err, _ := ws.refresh.Do("snapshot", func() (any, error) {
		idx2, _, snap2, refreshed2 := ws.snapshotState()
		if idx2 != nil && snap2.ID == current.ID && time.Since(refreshed2) < WorkspaceTTL {
			return idx2, nil
		}
		idx, err := index.Load(canonicalCache)
		if err != nil {
			return nil, err
		}
		idx = applyExcludes(idx, m.excludes)
		m.indexBuilds.Add(1)
		ws.setState(idx, nil, current)
		return idx, nil
	})
	if err != nil {
		return nil, Snapshot{}, nil, err
	}
	idx := result.(*model.Index)
	_, _, snap, _ := ws.snapshotState()
	return idx, snap, ws, nil
}

// Refresh rebuilds the index for root, reusing unchanged files, and returns
// build statistics. Callers SHOULD invoke this immediately after a tool
// reports a file edit (spec 10.4).
func (m *WorkspaceManager) Refresh(ctx context.Context, root string, paths []string) (*model.Index, Snapshot, index.BuildStats, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	canonical, err := canonicalRoot(root)
	if err != nil {
		return nil, Snapshot{}, index.BuildStats{}, err
	}
	ws := m.getOrCreate(workspaceKey{root: canonical})

	result, err, _ := ws.refresh.Do("refresh", func() (any, error) {
		cachedIdx, _, _, _ := ws.snapshotState()
		builder, err := m.newBuilder(canonical)
		if err != nil {
			return nil, err
		}
		idx, stats, err := builder.BuildPathIncrementalWithOptions(ctx, canonical, cachedIdx, index.BuildOptions{})
		if err != nil {
			return nil, err
		}
		m.indexBuilds.Add(1)
		snap, err := ComputeSnapshot(canonical)
		if err != nil {
			return nil, err
		}
		ws.setState(idx, nil, snap)
		return refreshResult{idx: idx, stats: stats}, nil
	})
	if err != nil {
		return nil, Snapshot{}, index.BuildStats{}, err
	}
	rr := result.(refreshResult)
	_, _, snap, _ := ws.snapshotState()
	return rr.idx, snap, rr.stats, nil
}

type refreshResult struct {
	idx   *model.Index
	stats index.BuildStats
}

// Graph implements GraphProvider by returning the cached graph for idx's
// workspace, building and caching it once per index snapshot (spec 10.4:
// "the xref graph MUST be rebuilt only when the index changes").
func (m *WorkspaceManager) Graph(ctx context.Context, idx *model.Index) (*xref.Graph, error) {
	if idx == nil {
		return nil, ErrIndexNotFound
	}
	if ws, variant := m.findWorkspaceForIndex(idx); ws != nil {
		if variant != nil {
			return variant.ensureGraph(&m.graphBuilds)
		}
		return ws.ensureBaseGraph(idx, &m.graphBuilds)
	}
	graph, err := xref.Build(idx)
	if err != nil {
		return nil, err
	}
	m.graphBuilds.Add(1)
	return &graph, nil
}

func (m *WorkspaceManager) findWorkspaceForIndex(idx *model.Index) (*Workspace, *workspaceVariant) {
	m.mu.Lock()
	candidates := make([]*Workspace, 0, len(m.workspaces))
	if idx.Root != "" {
		if canonical, err := canonicalRoot(idx.Root); err == nil {
			if ws, ok := m.workspaces[workspaceKey{root: canonical}]; ok {
				candidates = append(candidates, ws)
			}
		}
	}
	for _, ws := range m.workspaces {
		candidates = append(candidates, ws)
	}
	m.mu.Unlock()

	for _, ws := range candidates {
		ws.mu.RLock()
		if ws.Index == idx {
			ws.mu.RUnlock()
			return ws, nil
		}
		for _, v := range ws.variants {
			if v.idx == idx {
				ws.mu.RUnlock()
				return ws, v
			}
		}
		ws.mu.RUnlock()
	}
	return nil, nil
}

func (m *WorkspaceManager) newBuilder(root string) (*index.Builder, error) {
	if len(m.excludes) > 0 {
		return index.NewBuilderWithWorkspaceIgnoresAndExtras(root, m.excludes)
	}
	return index.NewBuilderWithWorkspaceIgnores(root)
}

// loadOrBuildIndex mirrors the CLI auto-discovery in cmd/canopy/helpers.go:
// prefer a fresh on-disk cache (validating freshness via EnsureFreshCache so
// stale .canopy/index.json caches refresh incrementally), and incrementally
// reuse previous in-memory indexes when the worktree snapshot changes.
func (m *WorkspaceManager) loadOrBuildIndex(ctx context.Context, root string, previous *model.Index) (*model.Index, error) {
	builder, err := m.newBuilder(root)
	if err != nil {
		return nil, err
	}

	autoPath := filepath.Join(root, ".canopy", "index.json")
	if previous == nil {
		if _, statErr := os.Stat(autoPath); statErr == nil {
			if cached, loadErr := index.Load(autoPath); loadErr == nil {
				fresh, _, refreshErr := builder.EnsureFreshCache(ctx, root, autoPath, cached)
				if refreshErr == nil {
					return applyExcludes(fresh, m.excludes), nil
				}
			}
		}
		idx, _, err := builder.BuildPathIncrementalWithOptions(ctx, root, nil, index.BuildOptions{})
		if err != nil {
			return nil, err
		}
		return idx, nil
	}

	base := previous
	if currentHashes, hashErr := index.ComputeConfigHashes(root); hashErr == nil {
		if !configHashesEqual(previous.ConfigHashes, currentHashes) {
			base = nil
		}
	}
	idx, _, err := builder.BuildPathIncrementalWithOptions(ctx, root, base, index.BuildOptions{})
	if err != nil {
		return nil, err
	}
	if len(m.excludes) == 0 {
		if _, statErr := os.Stat(autoPath); statErr == nil {
			_ = index.Save(autoPath, idx)
		}
	}
	return idx, nil
}

func configHashesEqual(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if b[k] != v {
			return false
		}
	}
	return true
}

func applyExcludes(idx *model.Index, excludes []string) *model.Index {
	if len(excludes) == 0 {
		return idx
	}
	return idx.ExcludePaths(excludes)
}

// graphTestMapper is an optional fast-path interface implemented by test
// mappers that can reuse an already-built xref.Graph instead of rebuilding it.
type graphTestMapper interface {
	RelatedTestsWithGraph(ctx context.Context, idx *model.Index, graph *xref.Graph, entities []string) ([]model.Symbol, error)
}

// testmapMapper is the default TestMapper. It reuses the already-built
// xref.Graph via reverse call-graph traversal up to depth 3 (matching
// pkg/testmap's default MaxDepth=3) so contextbundle never rebuilds xref.Build
// inside candidate generation.
type testmapMapper struct{}

const defaultRelatedTestDepth = 3

func (m testmapMapper) RelatedTests(ctx context.Context, idx *model.Index, entities []string) ([]model.Symbol, error) {
	if idx == nil || len(entities) == 0 {
		return nil, nil
	}
	graph, err := xref.Build(idx)
	if err != nil {
		return nil, err
	}
	return m.RelatedTestsWithGraph(ctx, idx, &graph, entities)
}

func (testmapMapper) RelatedTestsWithGraph(ctx context.Context, idx *model.Index, graph *xref.Graph, entities []string) ([]model.Symbol, error) {
	if idx == nil || graph == nil || len(entities) == 0 {
		return nil, nil
	}

	fileLang := make(map[string]string, len(idx.Files))
	for _, f := range idx.Files {
		fileLang[f.Path] = f.Language
	}

	wanted := make(map[string]bool, len(entities))
	for _, e := range entities {
		wanted[e] = true
	}

	defByID := make(map[string]xref.Definition, len(graph.Definitions))
	var seedIDs []string
	for _, def := range graph.Definitions {
		defByID[def.ID] = def
		if wanted[def.ID] && def.Callable && !testmap.IsTestFile(def.File, fileLang[def.File]) {
			seedIDs = append(seedIDs, def.ID)
		}
	}
	if len(seedIDs) == 0 {
		return nil, nil
	}

	// Reverse BFS from the target implementation definitions up to depth 3 to
	// find all test callables that directly or transitively call them.
	dist := make(map[string]int, len(seedIDs)*4)
	queue := make([]string, 0, len(seedIDs)*4)
	for _, id := range seedIDs {
		if _, seen := dist[id]; !seen {
			dist[id] = 0
			queue = append(queue, id)
		}
	}

	type testCandidate struct {
		def  xref.Definition
		dist int
	}
	bestByKey := make(map[string]testCandidate)

	for len(queue) > 0 {
		curID := queue[0]
		queue = queue[1:]
		curDist := dist[curID]
		if curDist >= defaultRelatedTestDepth {
			continue
		}
		for _, edge := range graph.IncomingEdges(curID) {
			caller := graph.EdgeCaller(edge)
			if caller == nil {
				continue
			}
			nextDist := curDist + 1
			if prev, seen := dist[caller.ID]; !seen || nextDist < prev {
				dist[caller.ID] = nextDist
				queue = append(queue, caller.ID)
			}
			if caller.Callable && testmap.IsTestFile(caller.File, fileLang[caller.File]) {
				key := caller.File + "\x00" + caller.Name
				if existing, ok := bestByKey[key]; !ok || nextDist < existing.dist {
					bestByKey[key] = testCandidate{def: *caller, dist: nextDist}
				}
			}
		}
	}

	if len(bestByKey) == 0 {
		return nil, nil
	}
	hits := make([]testCandidate, 0, len(bestByKey))
	for _, tc := range bestByKey {
		hits = append(hits, tc)
	}
	sort.Slice(hits, func(i, j int) bool {
		if hits[i].dist != hits[j].dist {
			return hits[i].dist < hits[j].dist
		}
		if hits[i].def.File != hits[j].def.File {
			return hits[i].def.File < hits[j].def.File
		}
		return hits[i].def.Name < hits[j].def.Name
	})

	out := make([]model.Symbol, 0, len(hits))
	for _, h := range hits {
		out = append(out, model.Symbol{
			File:      h.def.File,
			Kind:      h.def.Kind,
			Name:      h.def.Name,
			Signature: h.def.Signature,
			StartLine: h.def.StartLine,
			EndLine:   h.def.EndLine,
		})
	}
	return out, nil
}
