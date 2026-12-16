// Package xref builds cross-reference graphs from structural indexes, enabling call graph traversal and dead code detection.
package xref

import (
	"bufio"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"m31labs.dev/canopy/pkg/model"
)

type Definition struct {
	ID        string `json:"id"`
	File      string `json:"file"`
	Package   string `json:"package"`
	Kind      string `json:"kind"`
	Name      string `json:"name"`
	Signature string `json:"signature,omitempty"`
	Receiver  string `json:"receiver,omitempty"`
	StartLine int    `json:"start_line"`
	EndLine   int    `json:"end_line"`
	Callable  bool   `json:"callable"`
}

type CallSample struct {
	File        string `json:"file"`
	StartLine   int    `json:"start_line"`
	StartColumn int    `json:"start_column"`
	Kind        string `json:"kind"`
	Name        string `json:"name"`
}

type Edge struct {
	CallerIdx  int          `json:"-"`
	CalleeIdx  int          `json:"-"`
	Resolution string       `json:"resolution"`
	Count      int          `json:"count"`
	Samples    []CallSample `json:"samples,omitempty"`
}

// MaterializedEdge is the serialization-friendly form of Edge with full Definition copies.
type MaterializedEdge struct {
	Caller     Definition   `json:"caller"`
	Callee     Definition   `json:"callee"`
	Resolution string       `json:"resolution"`
	Count      int          `json:"count"`
	Samples    []CallSample `json:"samples,omitempty"`
}

type UnresolvedCall struct {
	File           string      `json:"file"`
	Package        string      `json:"package"`
	Kind           string      `json:"kind"`
	Name           string      `json:"name"`
	StartLine      int         `json:"start_line"`
	StartColumn    int         `json:"start_column"`
	EndLine        int         `json:"end_line"`
	EndColumn      int         `json:"end_column"`
	Caller         *Definition `json:"caller,omitempty"`
	Reason         string      `json:"reason"`
	CandidateCount int         `json:"candidate_count,omitempty"`
}

// internalEdge stores edges compactly during Build using indices into the definitions slice.
type internalEdge struct {
	callerIdx  int
	calleeIdx  int
	resolution string
	count      int
	samples    []CallSample
}

type Graph struct {
	Root        string           `json:"root"`
	Definitions []Definition     `json:"definitions,omitempty"`
	Edges       []Edge           `json:"-"` // compact; use MaterializeEdges for JSON
	Unresolved  []UnresolvedCall `json:"unresolved,omitempty"`

	// Index-based lookup maps — values are indices into Definitions or Edges.
	defByID            map[string]int   // defID -> index into Definitions
	callableByName     map[string][]int // name -> indices into Definitions
	callableByPkgName  map[string][]int // pkg\x00name -> indices into Definitions
	callableByFileName map[string][]int // file\x00name -> indices into Definitions
	callableByFile     map[string][]int // file -> indices into Definitions

	outgoingByDef map[string][]int // defID -> indices into Edges
	incomingByDef map[string][]int // defID -> indices into Edges
	outgoingCount map[string]int
	incomingCount map[string]int
}

type FindDefinitionOptions struct {
	Regex   bool
	File    string
	Package string
	Kind    string
}

// EdgeCaller returns a pointer to the caller Definition for the given edge.
func (g *Graph) EdgeCaller(e Edge) *Definition {
	if e.CallerIdx < 0 || e.CallerIdx >= len(g.Definitions) {
		return &Definition{Name: "<invalid>", ID: "<invalid>"}
	}
	return &g.Definitions[e.CallerIdx]
}

// EdgeCallee returns a pointer to the callee Definition for the given edge.
func (g *Graph) EdgeCallee(e Edge) *Definition {
	if e.CalleeIdx < 0 || e.CalleeIdx >= len(g.Definitions) {
		return &Definition{Name: "<invalid>", ID: "<invalid>"}
	}
	return &g.Definitions[e.CalleeIdx]
}

// MaterializeEdge produces a MaterializedEdge with full Definition copies.
func (g *Graph) MaterializeEdge(e Edge) MaterializedEdge {
	return MaterializedEdge{
		Caller:     g.Definitions[e.CallerIdx],
		Callee:     g.Definitions[e.CalleeIdx],
		Resolution: e.Resolution,
		Count:      e.Count,
		Samples:    e.Samples,
	}
}

// MaterializeEdges produces MaterializedEdge copies for a slice of compact edges.
func (g *Graph) MaterializeEdges(edges []Edge) []MaterializedEdge {
	result := make([]MaterializedEdge, len(edges))
	for i, e := range edges {
		result[i] = g.MaterializeEdge(e)
	}
	return result
}

type importScope struct {
	paths        map[string]struct{}
	packages     map[string]struct{}
	fileStems    map[string]struct{}
	aliases      map[string][]string
	tokens       map[string]struct{}
	hasPathHints bool
}

type Walk struct {
	Roots   []Definition `json:"roots,omitempty"`
	Nodes   []Definition `json:"nodes,omitempty"`
	Edges   []Edge       `json:"-"`
	Depth   int          `json:"depth"`
	Reverse bool         `json:"reverse"`
	graph   *Graph
	// depthByID records the BFS depth at which each visited node was
	// first reached (roots are depth 0). Unexported, so the JSON schema
	// above is unchanged; use DepthOf/NodeDepths to read it.
	depthByID map[string]int
}

// DepthOf returns the BFS depth at which the definition with the given ID
// was first reached by this walk, and whether it was visited at all.
func (w Walk) DepthOf(defID string) (int, bool) {
	depth, ok := w.depthByID[defID]
	return depth, ok
}

// NodeDepths returns a copy of the per-node BFS depths recorded by this
// walk, keyed by definition ID. Roots have depth 0.
func (w Walk) NodeDepths() map[string]int {
	if len(w.depthByID) == 0 {
		return nil
	}
	out := make(map[string]int, len(w.depthByID))
	for id, depth := range w.depthByID {
		out[id] = depth
	}
	return out
}

// MaterializedEdges returns edges with full Definition copies for serialization.
func (w Walk) MaterializedEdges() []MaterializedEdge {
	if w.graph == nil {
		return nil
	}
	return w.graph.MaterializeEdges(w.Edges)
}

func Build(idx *model.Index) (Graph, error) {
	if idx == nil {
		return Graph{}, fmt.Errorf("index is nil")
	}

	definitions := make([]Definition, 0, idx.SymbolCount())

	for _, file := range idx.Files {
		pkg := packageFromPath(file.Path)
		for _, symbol := range file.Symbols {
			definitions = append(definitions, definitionFromSymbol(file.Path, pkg, symbol))
		}
	}

	sortDefinitions(definitions)
	// Build defByID and the callable index maps once, after sorting, so
	// every stored index refers to the definitions' final positions. (A
	// pre-sort pass would be discarded by the sort.)
	defByID := make(map[string]int, len(definitions))
	callableByName := map[string][]int{}
	callableByPkgName := map[string][]int{}
	callableByFileName := map[string][]int{}
	callableByFile := map[string][]int{}
	for i := range definitions {
		def := &definitions[i]
		defByID[def.ID] = i
		if !def.Callable {
			continue
		}
		callableByName[def.Name] = append(callableByName[def.Name], i)
		callableByPkgName[keyPackageName(def.Package, def.Name)] = append(callableByPkgName[keyPackageName(def.Package, def.Name)], i)
		callableByFileName[keyFileName(def.File, def.Name)] = append(callableByFileName[keyFileName(def.File, def.Name)], i)
		callableByFile[def.File] = append(callableByFile[def.File], i)
	}

	edgeByPair := map[string]*internalEdge{}
	unresolved := make([]UnresolvedCall, 0, 32)
	hints := loadProjectModuleHints(idx.Root)

	for _, file := range idx.Files {
		pkg := packageFromPath(file.Path)
		scope := buildImportScope(file.Path, file.Imports, hints)
		callableIndices := callableByFile[file.Path]
		for _, ref := range file.References {
			if !isCallReference(ref.Kind) {
				continue
			}

			callerIdx := findEnclosingCallableIdx(definitions, callableIndices, ref.StartLine)
			if callerIdx == -1 {
				unresolved = append(unresolved, unresolvedFromRef(file.Path, pkg, ref, nil, "outside_callable", 0))
				continue
			}

			res := resolveCalleeIdx(
				file.Path, pkg, ref.Name, ref.Qualifier, definitions[callerIdx].Receiver,
				scope, definitions, callableByFileName, callableByPkgName, callableByName,
			)
			if !res.ok {
				callerCopy := definitions[callerIdx]
				unresolved = append(unresolved, unresolvedFromRef(file.Path, pkg, ref, &callerCopy, res.reason, res.candidateCount))
				continue
			}

			sample := CallSample{
				File:        file.Path,
				StartLine:   ref.StartLine,
				StartColumn: ref.StartColumn,
				Kind:        ref.Kind,
				Name:        ref.Name,
			}

			// Polymorphic dispatch: create edges to ALL candidate methods.
			calleeIndices := res.candidates
			resolution := res.resolution
			if len(calleeIndices) == 0 {
				calleeIndices = []int{res.idx}
			} else {
				resolution = "poly_" + res.polyScope
			}

			for _, calleeIdx := range calleeIndices {
				pairKey := keyPair(definitions[callerIdx].ID, definitions[calleeIdx].ID)
				edge, exists := edgeByPair[pairKey]
				if !exists {
					edge = &internalEdge{
						callerIdx:  callerIdx,
						calleeIdx:  calleeIdx,
						resolution: resolution,
						count:      0,
						samples:    make([]CallSample, 0, 3),
					}
					edgeByPair[pairKey] = edge
				}
				edge.count++
				if len(edge.samples) < 3 {
					edge.samples = append(edge.samples, sample)
				}
			}
		}
	}

	// Materialize edges from internal edges, referencing the backing definitions slice.
	edges := make([]Edge, 0, len(edgeByPair))
	outgoingByDef := map[string][]int{}
	incomingByDef := map[string][]int{}
	outgoingCount := map[string]int{}
	incomingCount := map[string]int{}
	for _, ie := range edgeByPair {
		edgeIdx := len(edges)
		edges = append(edges, Edge{
			CallerIdx:  ie.callerIdx,
			CalleeIdx:  ie.calleeIdx,
			Resolution: ie.resolution,
			Count:      ie.count,
			Samples:    ie.samples,
		})
		callerID := definitions[ie.callerIdx].ID
		calleeID := definitions[ie.calleeIdx].ID
		outgoingByDef[callerID] = append(outgoingByDef[callerID], edgeIdx)
		incomingByDef[calleeID] = append(incomingByDef[calleeID], edgeIdx)
		outgoingCount[callerID] += ie.count
		incomingCount[calleeID] += ie.count
	}

	sort.Slice(edges, func(i, j int) bool {
		return edgeLessWithDefs(definitions, edges[i], edges[j])
	})
	// Rebuild edge index maps after sorting since edge indices changed.
	outgoingByDef = map[string][]int{}
	incomingByDef = map[string][]int{}
	for i := range edges {
		callerID := definitions[edges[i].CallerIdx].ID
		calleeID := definitions[edges[i].CalleeIdx].ID
		outgoingByDef[callerID] = append(outgoingByDef[callerID], i)
		incomingByDef[calleeID] = append(incomingByDef[calleeID], i)
	}

	sort.Slice(unresolved, func(i, j int) bool {
		if unresolved[i].File == unresolved[j].File {
			if unresolved[i].StartLine == unresolved[j].StartLine {
				if unresolved[i].StartColumn == unresolved[j].StartColumn {
					return unresolved[i].Name < unresolved[j].Name
				}
				return unresolved[i].StartColumn < unresolved[j].StartColumn
			}
			return unresolved[i].StartLine < unresolved[j].StartLine
		}
		return unresolved[i].File < unresolved[j].File
	})

	return Graph{
		Root:               idx.Root,
		Definitions:        definitions,
		Edges:              edges,
		Unresolved:         unresolved,
		defByID:            defByID,
		callableByName:     callableByName,
		callableByPkgName:  callableByPkgName,
		callableByFileName: callableByFileName,
		callableByFile:     callableByFile,
		outgoingByDef:      outgoingByDef,
		incomingByDef:      incomingByDef,
		outgoingCount:      outgoingCount,
		incomingCount:      incomingCount,
	}, nil
}

func (g *Graph) FindDefinitions(pattern string, regexMode bool) ([]Definition, error) {
	return g.FindDefinitionsWithOptions(pattern, FindDefinitionOptions{Regex: regexMode})
}

func (g *Graph) FindDefinitionsWithOptions(pattern string, opts FindDefinitionOptions) ([]Definition, error) {
	pattern = strings.TrimSpace(pattern)
	if pattern == "" {
		return nil, fmt.Errorf("definition matcher cannot be empty")
	}
	if !opts.Regex && strings.TrimSpace(opts.File) == "" {
		if file, name, ok := splitFileQualifiedPattern(pattern); ok {
			opts.File = file
			pattern = name
		}
	}
	fileFilter := g.normalizeDefinitionFileQuery(opts.File)
	packageFilter := normalizePathKey(opts.Package)
	kindFilter := strings.ToLower(strings.TrimSpace(opts.Kind))

	match := func(name string) bool { return name == pattern }
	if opts.Regex {
		compiled, err := regexp.Compile(pattern)
		if err != nil {
			return nil, fmt.Errorf("compile regex: %w", err)
		}
		match = compiled.MatchString
	}

	matches := make([]Definition, 0, 16)
	consider := func(definition Definition) {
		if fileFilter != "" && !definitionFileMatches(definition.File, fileFilter) {
			return
		}
		if packageFilter != "" && normalizePathKey(definition.Package) != packageFilter {
			return
		}
		if kindFilter != "" && !definitionKindMatches(definition.Kind, kindFilter) {
			return
		}
		matches = append(matches, definition)
	}

	if g.callableByName != nil {
		// Indexed path: callableByName holds only callable definitions,
		// keyed by name. Exact lookups visit just the pattern's bucket;
		// regex lookups visit each distinct name once instead of scanning
		// every definition. Output order is restored by sortDefinitions
		// below (map iteration order is irrelevant).
		if opts.Regex {
			for name, indices := range g.callableByName {
				if !match(name) {
					continue
				}
				for _, idx := range indices {
					if idx >= 0 && idx < len(g.Definitions) {
						consider(g.Definitions[idx])
					}
				}
			}
		} else {
			for _, idx := range g.callableByName[pattern] {
				if idx >= 0 && idx < len(g.Definitions) {
					consider(g.Definitions[idx])
				}
			}
		}
	} else {
		// Fallback for graphs constructed without index maps (e.g.
		// hand-built Definitions slices).
		for _, definition := range g.Definitions {
			if !definition.Callable {
				continue
			}
			if !match(definition.Name) {
				continue
			}
			consider(definition)
		}
	}
	sortDefinitions(matches)
	return matches, nil
}

func splitFileQualifiedPattern(pattern string) (file string, name string, ok bool) {
	pattern = strings.TrimSpace(pattern)
	if pattern == "" {
		return "", "", false
	}
	if idx := strings.LastIndex(pattern, "#"); idx > 0 && idx < len(pattern)-1 {
		left := strings.TrimSpace(pattern[:idx])
		right := strings.TrimSpace(pattern[idx+1:])
		if looksLikeDefinitionFileQualifier(left) && right != "" {
			return left, right, true
		}
	}
	if idx := strings.LastIndex(pattern, ":"); idx > 0 && idx < len(pattern)-1 {
		left := strings.TrimSpace(pattern[:idx])
		right := strings.TrimSpace(pattern[idx+1:])
		if looksLikeDefinitionFileQualifier(left) && right != "" {
			return left, right, true
		}
	}
	return "", "", false
}

func looksLikeDefinitionFileQualifier(value string) bool {
	value = filepath.ToSlash(strings.TrimSpace(value))
	if value == "" {
		return false
	}
	return strings.Contains(value, "/") || strings.HasPrefix(value, ".") || strings.Contains(filepath.Base(value), ".")
}

func (g *Graph) normalizeDefinitionFileQuery(file string) string {
	file = strings.TrimSpace(file)
	if file == "" {
		return ""
	}
	if filepath.IsAbs(file) && strings.TrimSpace(g.Root) != "" {
		if rel, err := filepath.Rel(g.Root, file); err == nil {
			relSlash := filepath.ToSlash(rel)
			if relSlash != ".." && !strings.HasPrefix(relSlash, "../") {
				file = rel
			}
		}
	}
	file = filepath.ToSlash(filepath.Clean(file))
	file = strings.TrimPrefix(file, "./")
	if file == "." {
		return ""
	}
	return file
}

func definitionFileMatches(definitionFile, filter string) bool {
	definitionFile = filepath.ToSlash(filepath.Clean(definitionFile))
	definitionFile = strings.TrimPrefix(definitionFile, "./")
	filter = filepath.ToSlash(filepath.Clean(filter))
	filter = strings.TrimPrefix(filter, "./")
	if definitionFile == filter {
		return true
	}
	return !strings.Contains(filter, "/") && strings.HasSuffix(definitionFile, "/"+filter)
}

func definitionKindMatches(kind, filter string) bool {
	kind = strings.ToLower(strings.TrimSpace(kind))
	switch filter {
	case "function":
		return strings.Contains(kind, "function")
	case "method":
		return strings.Contains(kind, "method")
	case "constructor":
		return strings.Contains(kind, "constructor")
	default:
		return kind == filter
	}
}

func (g *Graph) IncomingCount(defID string) int {
	return g.incomingCount[defID]
}

func (g *Graph) OutgoingCount(defID string) int {
	return g.outgoingCount[defID]
}

func (g *Graph) OutgoingEdges(defID string) []Edge {
	indices := g.outgoingByDef[defID]
	if len(indices) == 0 {
		return nil
	}
	out := make([]Edge, len(indices))
	for i, idx := range indices {
		out[i] = g.Edges[idx]
	}
	return out
}

func (g *Graph) IncomingEdges(defID string) []Edge {
	indices := g.incomingByDef[defID]
	if len(indices) == 0 {
		return nil
	}
	out := make([]Edge, len(indices))
	for i, idx := range indices {
		out[i] = g.Edges[idx]
	}
	return out
}

func (g *Graph) Walk(rootIDs []string, depth int, reverse bool) Walk {
	return g.WalkWithDepth(rootIDs, depth, reverse)
}

// WalkWithDepth performs a breadth-first walk from rootIDs up to depth
// hops (forward along outgoing edges, or backward along incoming edges
// when reverse is true), identical to Walk, and additionally records the
// BFS depth of every visited node so callers can recover the frontier at
// any depth via Walk.DepthOf or Walk.NodeDepths. Roots are depth 0 and
// depth values <= 0 are clamped to 1, matching Walk.
func (g *Graph) WalkWithDepth(rootIDs []string, depth int, reverse bool) Walk {
	if depth <= 0 {
		depth = 1
	}

	roots := make([]Definition, 0, len(rootIDs))
	rootSet := map[string]bool{}
	for _, rootID := range rootIDs {
		rootID = strings.TrimSpace(rootID)
		if rootID == "" || rootSet[rootID] {
			continue
		}
		idx, ok := g.defByID[rootID]
		if !ok {
			continue
		}
		rootSet[rootID] = true
		roots = append(roots, g.Definitions[idx])
	}
	sortDefinitions(roots)

	type queueItem struct {
		id    string
		depth int
	}
	queue := make([]queueItem, 0, len(roots))
	visitedNodes := map[string]bool{}
	depthByID := make(map[string]int, len(roots))
	for _, root := range roots {
		visitedNodes[root.ID] = true
		depthByID[root.ID] = 0
		queue = append(queue, queueItem{id: root.ID, depth: 0})
	}

	edgeSet := map[string]int{} // pair key -> index into g.Edges
	// Index cursor instead of queue = queue[1:] (O(n) copy per dequeue):
	// queue only grows via append, and head advances monotonically.
	for head := 0; head < len(queue); head++ {
		current := queue[head]
		if current.depth >= depth {
			continue
		}

		var candidateEdgeIndices []int
		if reverse {
			candidateEdgeIndices = g.incomingByDef[current.id]
		} else {
			candidateEdgeIndices = g.outgoingByDef[current.id]
		}

		for _, ei := range candidateEdgeIndices {
			edge := &g.Edges[ei]
			callerID := g.Definitions[edge.CallerIdx].ID
			calleeID := g.Definitions[edge.CalleeIdx].ID
			edgeSet[keyPair(callerID, calleeID)] = ei

			nextID := calleeID
			if reverse {
				nextID = callerID
			}
			if visitedNodes[nextID] {
				continue
			}
			visitedNodes[nextID] = true
			depthByID[nextID] = current.depth + 1
			queue = append(queue, queueItem{id: nextID, depth: current.depth + 1})
		}
	}

	nodes := make([]Definition, 0, len(visitedNodes))
	for id := range visitedNodes {
		if idx, ok := g.defByID[id]; ok {
			nodes = append(nodes, g.Definitions[idx])
		}
	}
	sortDefinitions(nodes)

	edges := make([]Edge, 0, len(edgeSet))
	for _, ei := range edgeSet {
		edges = append(edges, g.Edges[ei])
	}
	sort.Slice(edges, func(i, j int) bool {
		return edgeLessWithDefs(g.Definitions, edges[i], edges[j])
	})

	return Walk{
		Roots:     roots,
		Nodes:     nodes,
		Edges:     edges,
		Depth:     depth,
		Reverse:   reverse,
		graph:     g,
		depthByID: depthByID,
	}
}

// calleeResolution holds the result of callee resolution.
type calleeResolution struct {
	// Single-target resolution (unique match).
	idx        int
	resolution string

	// Multi-target resolution (polymorphic dispatch).
	candidates []int
	polyScope  string // resolution scope for the polymorphic candidates

	reason         string
	candidateCount int
	ok             bool
}

// resolveCalleeIdx resolves a callee by name (and optional call qualifier)
// using index-based lookups, returning the index into the definitions slice.
//
// Precedence for unqualified calls is: file -> package -> import -> global.
// When qualifier is non-empty (e.g. pkg.Func, s.Method, this.helper,
// Registry.normalize, Foo::bar), a first pass narrows candidates to targets
// matching the receiver type, imported package/alias, or module file before
// falling back to standard precedence for untyped local variables.
func resolveCalleeIdx(
	filePath, pkg, name, qualifier, callerReceiver string,
	scope importScope,
	definitions []Definition,
	callableByFileName map[string][]int,
	callableByPkgName map[string][]int,
	callableByName map[string][]int,
) calleeResolution {
	fileCands := uniqueDefIndices(definitions, callableByFileName[keyFileName(filePath, name)])
	pkgCands := uniqueDefIndices(definitions, callableByPkgName[keyPackageName(pkg, name)])
	allCands := uniqueDefIndices(definitions, callableByName[name])
	importCands := candidatesByImportScopeIdx(definitions, allCands, scope)

	qualifier = strings.TrimSpace(qualifier)
	if qualifier != "" {
		if res, matched := resolveQualifiedCalleeIdx(
			qualifier, callerReceiver, scope, definitions,
			fileCands, pkgCands, importCands, allCands,
		); matched {
			return res
		}
	}

	if len(fileCands) > 0 {
		return resolveCandidateSet(definitions, fileCands, "file")
	}
	if len(pkgCands) > 0 {
		return resolveCandidateSet(definitions, pkgCands, "package")
	}
	if len(importCands) > 0 {
		return resolveCandidateSet(definitions, importCands, "import")
	}
	if len(allCands) > 0 {
		return resolveCandidateSet(definitions, allCands, "global")
	}

	return calleeResolution{reason: "not_found"}
}

func resolveCandidateSet(definitions []Definition, candidates []int, tier string) calleeResolution {
	if len(candidates) == 1 {
		return calleeResolution{idx: candidates[0], resolution: tier, ok: true}
	}
	if allMethods(definitions, candidates) {
		return calleeResolution{candidates: candidates, polyScope: tier, ok: true}
	}
	return calleeResolution{reason: "ambiguous_" + tier, candidateCount: len(candidates)}
}

func resolveQualifiedCalleeIdx(
	qualifier, callerReceiver string,
	scope importScope,
	definitions []Definition,
	fileCands, pkgCands, importCands, allCands []int,
) (calleeResolution, bool) {
	callerVar, callerType := parseReceiver(callerReceiver)
	targetType := ""
	switch qualifier {
	case "this", "self", "cls":
		targetType = callerType
	default:
		if callerVar != "" && qualifier == callerVar {
			targetType = callerType
		}
	}

	if targetType != "" {
		tiers := []struct {
			name  string
			cands []int
		}{
			{"file", fileCands},
			{"package", pkgCands},
			{"import", importCands},
			{"global", allCands},
		}
		for _, tier := range tiers {
			if matched := filterByReceiverType(definitions, tier.cands, targetType); len(matched) > 0 {
				return resolveCandidateSet(definitions, matched, tier.name), true
			}
		}
		return calleeResolution{}, false
	}

	// Explicit type/class/module/package qualifier (e.g. Registry.normalize,
	// Worker::boot, alpha.Foo, utils.helper).
	// 1) Matching receiver type in same file or same package.
	if matched := filterByReceiverType(definitions, fileCands, qualifier); len(matched) > 0 {
		return resolveCandidateSet(definitions, matched, "file"), true
	}
	if matched := filterByReceiverType(definitions, pkgCands, qualifier); len(matched) > 0 {
		return resolveCandidateSet(definitions, matched, "package"), true
	}
	// 2) Matching imported package/alias/file-stem/receiver in import scope.
	if matched := filterByQualifierScope(definitions, importCands, qualifier, scope); len(matched) > 0 {
		return resolveCandidateSet(definitions, matched, "import"), true
	}
	// 3) Matching receiver/package/file-stem globally (for languages with
	// implicit same-namespace/module visibility such as Kotlin, Ruby, PHP, C++).
	if matched := filterByQualifierScope(definitions, allCands, qualifier, scope); len(matched) > 0 {
		return resolveCandidateSet(definitions, matched, "global"), true
	}
	return calleeResolution{}, false
}

func parseReceiver(receiver string) (varName, typeName string) {
	receiver = strings.TrimSpace(receiver)
	if receiver == "" {
		return "", ""
	}
	fields := strings.Fields(receiver)
	if len(fields) >= 2 {
		return strings.TrimSpace(fields[0]), normalizeReceiverType(strings.Join(fields[1:], " "))
	}
	return "", normalizeReceiverType(fields[0])
}

func normalizeReceiverType(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	raw = strings.TrimLeft(raw, "*&()")
	if idx := strings.IndexAny(raw, "[<("); idx > 0 {
		raw = raw[:idx]
	}
	raw = strings.TrimRight(raw, ")*&")
	if idx := strings.LastIndexAny(raw, ".:\\"); idx >= 0 && idx+1 < len(raw) {
		raw = raw[idx+1:]
	}
	return strings.TrimSpace(raw)
}

func qualifierLastSegment(qualifier string) string {
	qualifier = strings.TrimSpace(qualifier)
	if qualifier == "" {
		return ""
	}
	replacer := strings.NewReplacer("::", ".", "\\", ".", "/", ".")
	parts := strings.Split(replacer.Replace(qualifier), ".")
	for i := len(parts) - 1; i >= 0; i-- {
		if seg := strings.TrimSpace(parts[i]); seg != "" {
			return seg
		}
	}
	return ""
}

func filterByReceiverType(definitions []Definition, candidates []int, targetType string) []int {
	if len(candidates) == 0 || targetType == "" {
		return nil
	}
	want := normalizeReceiverType(targetType)
	if want == "" {
		return nil
	}
	var exact, fold []int
	for _, ci := range candidates {
		_, recType := parseReceiver(definitions[ci].Receiver)
		if recType == "" {
			continue
		}
		if recType == want {
			exact = append(exact, ci)
		} else if strings.EqualFold(recType, want) {
			fold = append(fold, ci)
		}
	}
	if len(exact) > 0 {
		return exact
	}
	return fold
}

func filterByQualifierScope(definitions []Definition, candidates []int, qualifier string, scope importScope) []int {
	if len(candidates) == 0 || qualifier == "" {
		return nil
	}
	if byRec := filterByReceiverType(definitions, candidates, qualifier); len(byRec) > 0 {
		return byRec
	}

	qualLast := qualifierLastSegment(qualifier)
	aliasTargets := scope.aliases[qualifier]
	if len(aliasTargets) == 0 && qualLast != "" && qualLast != qualifier {
		aliasTargets = scope.aliases[qualLast]
	}

	var matched []int
	for _, ci := range candidates {
		def := &definitions[ci]
		pkg := normalizePathKey(def.Package)
		stem := fileStem(def.File)
		if len(aliasTargets) > 0 {
			for _, target := range aliasTargets {
				if pkg == target || stem == target || strings.HasSuffix(pkg, "/"+target) {
					matched = append(matched, ci)
					break
				}
			}
			continue
		}
		if qualLast != "" {
			if pkg == qualLast || strings.HasSuffix(pkg, "/"+qualLast) ||
				stem == qualLast || strings.HasSuffix(stem, "/"+qualLast) {
				matched = append(matched, ci)
			}
		}
	}
	return matched
}

// allMethods returns true if every candidate is a method_definition with a
// non-empty receiver, indicating the ambiguity comes from polymorphic dispatch
// (multiple types implementing the same method name).
func allMethods(definitions []Definition, candidates []int) bool {
	for _, ci := range candidates {
		def := &definitions[ci]
		if def.Kind != "method_definition" || def.Receiver == "" {
			return false
		}
	}
	return len(candidates) > 0
}

func unresolvedFromRef(filePath, pkg string, ref model.Reference, caller *Definition, reason string, candidateCount int) UnresolvedCall {
	return UnresolvedCall{
		File:           filePath,
		Package:        pkg,
		Kind:           ref.Kind,
		Name:           ref.Name,
		StartLine:      ref.StartLine,
		StartColumn:    ref.StartColumn,
		EndLine:        ref.EndLine,
		EndColumn:      ref.EndColumn,
		Caller:         caller,
		Reason:         reason,
		CandidateCount: candidateCount,
	}
}

func definitionFromSymbol(filePath, pkg string, symbol model.Symbol) Definition {
	return Definition{
		ID:        keyDefinition(filePath, symbol.Kind, symbol.Name, symbol.StartLine),
		File:      filePath,
		Package:   pkg,
		Kind:      symbol.Kind,
		Name:      symbol.Name,
		Signature: symbol.Signature,
		Receiver:  symbol.Receiver,
		StartLine: symbol.StartLine,
		EndLine:   symbol.EndLine,
		Callable:  isCallableKind(symbol.Kind),
	}
}

// findEnclosingCallableIdx finds the enclosing callable definition for a given line,
// returning its index in the definitions slice (or -1 if not found).
func findEnclosingCallableIdx(definitions []Definition, callableIndices []int, line int) int {
	if len(callableIndices) == 0 {
		return -1
	}

	bestIdx := -1
	bestSpan := 0
	for _, ci := range callableIndices {
		def := &definitions[ci]
		if line < def.StartLine || line > def.EndLine {
			continue
		}
		span := def.EndLine - def.StartLine
		if bestIdx == -1 || span < bestSpan || (span == bestSpan && def.StartLine > definitions[bestIdx].StartLine) {
			bestIdx = ci
			bestSpan = span
		}
	}

	return bestIdx
}

func isCallableKind(kind string) bool {
	switch kind {
	case "function_definition", "method_definition", "constructor_definition":
		return true
	default:
		return false
	}
}

func buildImportScope(filePath string, imports []string, hints projectModuleHints) importScope {
	scope := importScope{
		paths:     map[string]struct{}{},
		packages:  map[string]struct{}{},
		fileStems: map[string]struct{}{},
		aliases:   map[string][]string{},
		tokens:    map[string]struct{}{},
	}
	modulePath := normalizePathKey(hints.goModule)
	fileDir := packageFromPath(filePath)

	addTarget := func(target string, alias string) {
		target = normalizePathKey(target)
		if target == "" {
			return
		}
		stem := stripSourceExt(target)
		scope.packages[stem] = struct{}{}
		scope.fileStems[stem] = struct{}{}
		if target != stem {
			scope.packages[target] = struct{}{}
		}
		// Register default alias from final segment and optional explicit alias.
		if seg := qualifierLastSegment(stem); seg != "" && seg != "." {
			scope.aliases[seg] = appendUnique(scope.aliases[seg], stem)
		}
		if alias != "" {
			scope.aliases[alias] = appendUnique(scope.aliases[alias], stem)
		}
	}

	for _, rawImport := range imports {
		rawImport = strings.TrimSpace(rawImport)
		if rawImport == "" {
			continue
		}

		// Python import/from statements (handles relative `.`/`..` and dotted paths).
		if strings.HasPrefix(rawImport, "from ") || strings.HasPrefix(rawImport, "import ") {
			if pyTargets, pyAliases, ok := parsePythonImport(rawImport, fileDir, hints); ok {
				scope.hasPathHints = true
				for _, target := range pyTargets {
					addTarget(target, "")
				}
				for alias, target := range pyAliases {
					addTarget(target, alias)
				}
				continue
			}
		}

		// Rust use declarations (crate::..., super::..., self::..., <crate>::...).
		if strings.HasPrefix(rawImport, "use ") || strings.HasPrefix(rawImport, "pub use ") {
			if rustTargets, ok := parseRustUseImport(rawImport, fileDir, hints); ok {
				scope.hasPathHints = true
				for _, target := range rustTargets {
					addTarget(target, "")
				}
				continue
			}
		}

		importPaths := importPathsFromEntry(rawImport)
		if len(importPaths) > 0 {
			scope.hasPathHints = true
			jsAlias := extractECMAImportAlias(rawImport)
			for _, rawImp := range importPaths {
				trimmed := normalizeImportPath(rawImp)
				if trimmed == "" {
					continue
				}
				// Resolve relative imports (./ and ../) against the importing file's directory.
				if strings.HasPrefix(trimmed, "./") || strings.HasPrefix(trimmed, "../") || trimmed == "." || trimmed == ".." {
					resolved := resolveRelativeImportPath(fileDir, trimmed)
					if resolved != "" {
						scope.paths[resolved] = struct{}{}
						addTarget(resolved, jsAlias)
					}
					continue
				}
				// Resolve workspace path aliases (tsconfig.json paths/baseUrl, package.json name/imports).
				if aliasTargets := hints.resolveAliasPaths(trimmed); len(aliasTargets) > 0 {
					for _, target := range aliasTargets {
						scope.paths[target] = struct{}{}
						addTarget(target, jsAlias)
					}
					continue
				}

				imp := normalizePathKey(trimmed)
				if imp == "" {
					continue
				}
				scope.paths[imp] = struct{}{}
				if pkg, ok := packageFromImportPath(imp, modulePath); ok {
					addTarget(pkg, jsAlias)
				}
			}
			continue
		}

		for _, token := range splitImportTokens(rawImport) {
			scope.tokens[token] = struct{}{}
		}
	}
	return scope
}

func appendUnique(items []string, val string) []string {
	for _, existing := range items {
		if existing == val {
			return items
		}
	}
	return append(items, val)
}

func resolveRelativeImportPath(fileDir, rel string) string {
	base := fileDir
	if base == "" || base == "." {
		base = ""
	}
	joined := filepath.ToSlash(filepath.Clean(filepath.Join(base, rel)))
	if joined == ".." || strings.HasPrefix(joined, "../") {
		return ""
	}
	return joined
}

func stripSourceExt(p string) string {
	ext := strings.ToLower(filepath.Ext(p))
	switch ext {
	case ".js", ".jsx", ".mjs", ".cjs", ".ts", ".tsx", ".mts", ".cts",
		".py", ".go", ".rs", ".java", ".kt", ".kts", ".php", ".rb",
		".cs", ".c", ".cc", ".cpp", ".cxx", ".h", ".hh", ".hpp", ".hxx",
		".swift", ".scala", ".dart", ".zig", ".lua", ".luau", ".ex", ".exs", ".erl":
		return strings.TrimSuffix(p, filepath.Ext(p))
	}
	return p
}

func fileStem(filePath string) string {
	cleaned := normalizePathKey(filePath)
	if cleaned == "" {
		return ""
	}
	return stripSourceExt(cleaned)
}

func extractECMAImportAlias(raw string) string {
	// Handles:
	//   import * as util from "./util"
	//   import util from "./util"
	raw = strings.TrimSpace(raw)
	if !strings.HasPrefix(raw, "import ") {
		return ""
	}
	fromIdx := strings.Index(raw, " from ")
	if fromIdx <= len("import ") {
		return ""
	}
	clause := strings.TrimSpace(raw[len("import "):fromIdx])
	clause = strings.TrimPrefix(clause, "type ")
	clause = strings.TrimSpace(clause)
	if strings.HasPrefix(clause, "* as ") {
		return strings.TrimSpace(strings.TrimPrefix(clause, "* as "))
	}
	if !strings.ContainsAny(clause, "{},* ") && clause != "" {
		return clause
	}
	return ""
}

func parsePythonImport(raw, fileDir string, hints projectModuleHints) ([]string, map[string]string, bool) {
	// Skip JS/TS/Java/Kotlin statements that use quotes or semicolons.
	if strings.ContainsAny(raw, "\"'`;{}") {
		return nil, nil, false
	}
	aliases := map[string]string{}
	var targets []string

	addPythonModule := func(modPath, alias string) {
		modPath = strings.TrimSpace(modPath)
		if modPath == "" {
			return
		}
		if strings.HasPrefix(modPath, ".") {
			dots := 0
			for dots < len(modPath) && modPath[dots] == '.' {
				dots++
			}
			rest := strings.ReplaceAll(modPath[dots:], ".", "/")
			base := fileDir
			if base == "." {
				base = ""
			}
			for i := 1; i < dots; i++ {
				if base == "" || base == "." {
					base = ""
					break
				}
				base = filepath.ToSlash(filepath.Dir(base))
				if base == "." {
					base = ""
				}
			}
			resolved := rest
			if base != "" && rest != "" {
				resolved = base + "/" + rest
			} else if base != "" {
				resolved = base
			}
			if resolved == "" {
				resolved = "."
			}
			targets = append(targets, resolved)
			if alias != "" {
				aliases[alias] = resolved
			}
			return
		}

		slashPath := strings.ReplaceAll(modPath, ".", "/")
		targets = append(targets, slashPath)
		if hints.pythonSrcDir != "" {
			targets = append(targets, hints.pythonSrcDir+"/"+slashPath)
		}
		if alias != "" {
			aliases[alias] = slashPath
			if hints.pythonSrcDir != "" {
				aliases[alias] = hints.pythonSrcDir + "/" + slashPath
			}
		}
	}

	if strings.HasPrefix(raw, "from ") {
		rest := strings.TrimSpace(strings.TrimPrefix(raw, "from "))
		impIdx := strings.Index(rest, " import ")
		if impIdx <= 0 {
			return nil, nil, false
		}
		modSpec := strings.TrimSpace(rest[:impIdx])
		itemList := strings.TrimSpace(rest[impIdx+len(" import "):])
		addPythonModule(modSpec, "")

		// Also resolve each imported submodule/symbol name for `from . import utils`
		// or `from pkg import submod as s`.
		itemList = strings.Trim(itemList, "()")
		for _, part := range strings.Split(itemList, ",") {
			part = strings.TrimSpace(part)
			if part == "" || part == "*" {
				continue
			}
			name := part
			alias := ""
			if asIdx := strings.Index(part, " as "); asIdx > 0 {
				name = strings.TrimSpace(part[:asIdx])
				alias = strings.TrimSpace(part[asIdx+4:])
			}
			if name == "" {
				continue
			}
			subMod := modSpec + "." + name
			if strings.HasSuffix(modSpec, ".") {
				subMod = modSpec + name
			}
			addPythonModule(subMod, alias)
		}
		return targets, aliases, len(targets) > 0
	}

	if strings.HasPrefix(raw, "import ") {
		rest := strings.TrimSpace(strings.TrimPrefix(raw, "import "))
		// Java/Kotlin `import static ...` or `import foo.bar.*` have no Python comma-import semantics if `static` is first.
		if strings.HasPrefix(rest, "static ") {
			return nil, nil, false
		}
		for _, part := range strings.Split(rest, ",") {
			part = strings.TrimSpace(part)
			if part == "" {
				continue
			}
			mod := part
			alias := ""
			if asIdx := strings.Index(part, " as "); asIdx > 0 {
				mod = strings.TrimSpace(part[:asIdx])
				alias = strings.TrimSpace(part[asIdx+4:])
			}
			addPythonModule(mod, alias)
		}
		return targets, aliases, len(targets) > 0
	}

	return nil, nil, false
}

func parseRustUseImport(raw, fileDir string, hints projectModuleHints) ([]string, bool) {
	rest := strings.TrimSpace(raw)
	rest = strings.TrimPrefix(rest, "pub ")
	rest = strings.TrimPrefix(rest, "use ")
	rest = strings.TrimSuffix(strings.TrimSpace(rest), ";")
	if rest == "" {
		return nil, false
	}
	if !strings.Contains(rest, "::") {
		return nil, false
	}
	parts := strings.Split(rest, "::")
	if len(parts) < 2 {
		return nil, false
	}
	head := strings.TrimSpace(parts[0])
	// Determine local Rust module root.
	base := ""
	switch {
	case head == "crate":
		base = "src"
	case head == "self":
		base = fileDir
	case head == "super":
		base = filepath.ToSlash(filepath.Dir(fileDir))
	case hints.cargoCrate != "" && head == hints.cargoCrate:
		base = "src"
	default:
		return nil, false
	}
	if base == "." {
		base = ""
	}
	var segs []string
	for _, seg := range parts[1:] {
		seg = strings.TrimSpace(seg)
		if seg == "" || strings.HasPrefix(seg, "{") || seg == "*" {
			break
		}
		if asIdx := strings.Index(seg, " as "); asIdx > 0 {
			seg = strings.TrimSpace(seg[:asIdx])
		}
		segs = append(segs, seg)
	}
	if len(segs) == 0 {
		return nil, false
	}
	var targets []string
	// Include both full module path and parent (since final segment may be a symbol name).
	for n := len(segs); n >= 1; n-- {
		sub := strings.Join(segs[:n], "/")
		if base != "" {
			targets = append(targets, base+"/"+sub)
		}
		targets = append(targets, sub)
	}
	return targets, len(targets) > 0
}

func normalizeImportPath(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	raw = strings.Trim(raw, "\"'`")
	raw = strings.TrimSuffix(raw, ";")
	return strings.TrimSpace(raw)
}

func splitImportTokens(path string) []string {
	path = strings.TrimSpace(path)
	if path == "" {
		return nil
	}
	replacer := strings.NewReplacer("::", "/", ".", "/", "\\", "/", ":", "/")
	normalized := replacer.Replace(path)
	parts := strings.Split(normalized, "/")
	out := make([]string, 0, len(parts))
	for _, part := range parts {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		out = append(out, part)
	}
	return out
}

// candidatesByImportScopeIdx filters definition indices by import scope.
func candidatesByImportScopeIdx(definitions []Definition, candidateIndices []int, scope importScope) []int {
	if len(candidateIndices) == 0 || (len(scope.paths) == 0 && len(scope.packages) == 0 && len(scope.fileStems) == 0 && len(scope.tokens) == 0) {
		return nil
	}

	filtered := make([]int, 0, len(candidateIndices))
	for _, ci := range candidateIndices {
		if definitionMatchesImportScope(definitions[ci], scope) {
			filtered = append(filtered, ci)
		}
	}
	return uniqueDefIndices(definitions, filtered)
}

func definitionMatchesImportScope(def Definition, scope importScope) bool {
	if stem := fileStem(def.File); stem != "" {
		if _, ok := scope.fileStems[stem]; ok {
			return true
		}
	}

	pkg := normalizePathKey(def.Package)
	if pkg == "" {
		return false
	}

	if _, ok := scope.packages[pkg]; ok {
		return true
	}
	if _, ok := scope.paths[pkg]; ok {
		return true
	}

	if scope.hasPathHints {
		return false
	}
	for _, token := range splitImportTokens(pkg) {
		if _, ok := scope.tokens[token]; ok {
			return true
		}
	}
	return false
}

func importPathsFromEntry(raw string) []string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil
	}
	if looksLikeDirectImportPath(raw) {
		return []string{raw}
	}

	quoted := extractQuotedStrings(raw)
	if len(quoted) == 0 {
		return nil
	}
	paths := make([]string, 0, len(quoted))
	for _, value := range quoted {
		value = normalizeImportPath(value)
		if value == "" {
			continue
		}
		paths = append(paths, value)
	}
	return paths
}

func looksLikeDirectImportPath(raw string) bool {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return false
	}
	return !strings.ContainsAny(raw, " \t\r\n")
}

func extractQuotedStrings(raw string) []string {
	if raw == "" {
		return nil
	}
	var out []string
	for i := 0; i < len(raw); i++ {
		quote := raw[i]
		if quote != '\'' && quote != '"' && quote != '`' {
			continue
		}
		start := i + 1
		for j := start; j < len(raw); j++ {
			if raw[j] == '\\' {
				j++
				continue
			}
			if raw[j] == quote {
				out = append(out, raw[start:j])
				i = j
				break
			}
		}
	}
	return out
}

func packageFromImportPath(importPath, modulePath string) (string, bool) {
	importPath = normalizePathKey(importPath)
	if importPath == "" {
		return "", false
	}

	if modulePath != "" {
		if importPath == modulePath {
			return ".", true
		}
		if strings.HasPrefix(importPath, modulePath+"/") {
			trimmed := strings.TrimPrefix(importPath, modulePath+"/")
			trimmed = normalizePathKey(trimmed)
			if trimmed == "" {
				return ".", true
			}
			return trimmed, true
		}
		return "", false
	}

	if !looksLikeLocalImportPath(importPath) {
		return "", false
	}
	return importPath, true
}

func looksLikeLocalImportPath(path string) bool {
	path = strings.TrimSpace(path)
	if path == "" {
		return false
	}
	if strings.ContainsAny(path, " \t\r\n") {
		return false
	}
	if strings.HasPrefix(path, "./") || strings.HasPrefix(path, "../") {
		return true
	}
	if strings.HasPrefix(path, "/") {
		return false
	}
	if strings.Contains(path, "://") {
		return false
	}

	segments := strings.Split(path, "/")
	if len(segments) == 0 {
		return false
	}
	first := strings.TrimSpace(segments[0])
	if first == "" {
		return false
	}
	if strings.HasPrefix(first, "@") {
		return false
	}
	if strings.Contains(first, ".") && len(segments) > 1 {
		return false
	}
	return true
}

func normalizePathKey(raw string) string {
	raw = normalizeImportPath(raw)
	if raw == "" {
		return ""
	}
	return filepath.ToSlash(filepath.Clean(raw))
}

func isCallReference(kind string) bool {
	return strings.HasPrefix(strings.TrimSpace(kind), "reference.call")
}

func sortDefinitions(items []Definition) {
	sort.Slice(items, func(i, j int) bool {
		if items[i].File == items[j].File {
			if items[i].StartLine == items[j].StartLine {
				if items[i].Kind == items[j].Kind {
					return items[i].Name < items[j].Name
				}
				return items[i].Kind < items[j].Kind
			}
			return items[i].StartLine < items[j].StartLine
		}
		return items[i].File < items[j].File
	})
}

func edgeLessWithDefs(defs []Definition, left, right Edge) bool {
	lCaller := &defs[left.CallerIdx]
	rCaller := &defs[right.CallerIdx]
	if lCaller.File == rCaller.File {
		if lCaller.StartLine == rCaller.StartLine {
			if lCaller.Name == rCaller.Name {
				lCallee := &defs[left.CalleeIdx]
				rCallee := &defs[right.CalleeIdx]
				if lCallee.File == rCallee.File {
					if lCallee.StartLine == rCallee.StartLine {
						return lCallee.Name < rCallee.Name
					}
					return lCallee.StartLine < rCallee.StartLine
				}
				return lCallee.File < rCallee.File
			}
			return lCaller.Name < rCaller.Name
		}
		return lCaller.StartLine < rCaller.StartLine
	}
	return lCaller.File < rCaller.File
}

// uniqueDefIndices deduplicates definition indices by ID, preserving sort order.
func uniqueDefIndices(definitions []Definition, indices []int) []int {
	if len(indices) == 0 {
		return nil
	}

	seen := map[string]bool{}
	unique := make([]int, 0, len(indices))
	for _, idx := range indices {
		id := definitions[idx].ID
		if seen[id] {
			continue
		}
		seen[id] = true
		unique = append(unique, idx)
	}
	// Sort by definition order (file, startLine, kind, name).
	sort.Slice(unique, func(i, j int) bool {
		di, dj := &definitions[unique[i]], &definitions[unique[j]]
		if di.File == dj.File {
			if di.StartLine == dj.StartLine {
				if di.Kind == dj.Kind {
					return di.Name < dj.Name
				}
				return di.Kind < dj.Kind
			}
			return di.StartLine < dj.StartLine
		}
		return di.File < dj.File
	})
	return unique
}

func packageFromPath(path string) string {
	cleaned := filepath.ToSlash(filepath.Clean(path))
	dir := filepath.ToSlash(filepath.Dir(cleaned))
	if dir == "." || dir == "/" {
		return "."
	}
	return dir
}

func keyDefinition(filePath, kind, name string, startLine int) string {
	return filePath + "\x00" + kind + "\x00" + name + "\x00" + fmt.Sprintf("%d", startLine)
}

func keyFileName(filePath, name string) string {
	return filePath + "\x00" + name
}

func keyPackageName(pkg, name string) string {
	return pkg + "\x00" + name
}

func keyPair(leftID, rightID string) string {
	return leftID + "\x00" + rightID
}

func modulePathFromRoot(root string) string {
	if strings.TrimSpace(root) == "" {
		return ""
	}
	goModPath := filepath.Join(root, "go.mod")
	file, err := os.Open(goModPath)
	if err != nil {
		return ""
	}
	defer file.Close()

	scanner := bufio.NewScanner(file)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "//") {
			continue
		}
		if !strings.HasPrefix(line, "module ") {
			continue
		}
		module := strings.TrimSpace(strings.TrimPrefix(line, "module "))
		module = strings.Trim(module, `"`)
		return normalizePathKey(module)
	}
	return ""
}
