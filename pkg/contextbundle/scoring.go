package contextbundle

import (
	"context"
	"fmt"
	"math"
	"sort"
	"strings"
	"unicode"

	"m31labs.dev/canopy/pkg/complexity"
	"m31labs.dev/canopy/pkg/model"
	"m31labs.dev/canopy/pkg/risk"
	"m31labs.dev/canopy/pkg/testmap"
	"m31labs.dev/canopy/pkg/xref"
)

// Scoring signal points, matching spec 10.8.
const (
	scoreExplicitRequired    = 10000
	scoreExplicitSelector    = 2500
	scoreChangedEntity       = 1500
	scoreFocusEntity         = 1400
	scoreFailureNamed        = 1200
	scoreDirectCallerCallee  = 800
	scoreMappedTest          = 750
	scoreSemanticMax         = 700
	scorePublicAPI           = 650
	scoreTaskTermMax         = 600
	scoreHighRiskPercentile  = 500
	scoreFanInHighPercentile = 400
	scoreRecentlyEdited      = 300
	scoreRecentlyRead        = 250 // requires an external run event log
	scoreTransitiveDepth2    = 200
	scoreMemoryAnchor        = 200 // project-memory anchors are supplied by external orchestrators
	scoreGeneratedPenalty    = -1000
	scoreDuplicatePenalty    = -2000 // applied during packing, not here
	scoreUnchangedPenalty    = -1500
)

// Percentile thresholds matching spec 10.8 ("≥ 0.90").
const (
	fanInPercentileThreshold = 0.90
	riskPercentileThreshold  = 0.90
)

// RiskProvider supplies per-function risk percentiles in [0, 1], keyed by
// riskCandidateKey(path, name, startLine).
type RiskProvider interface {
	RiskPercentiles(ctx context.Context, idx *model.Index, graph *xref.Graph, root string, paths []string) (map[string]float64, error)
}

// RecentlyEditedProvider supplies normalized workspace-relative paths that were
// recently edited (e.g. git worktree dirty files and recent commits).
type RecentlyEditedProvider interface {
	RecentlyEditedPaths(ctx context.Context, root string) (map[string]bool, error)
}

// scoringContext bundles optional external scoring inputs resolved by Service.Build.
type scoringContext struct {
	RiskPercentiles     map[string]float64
	RecentlyEditedPaths map[string]bool
	UnchangedCandidates map[string]bool // keyed by candidateItem.ID
	// SourceCache, when set, is the per-build cache shared with doc-comment
	// population and variant construction so semantic scoring does not
	// re-read files those stages already loaded.
	SourceCache *sourceCache
}

// scoreCandidates assigns an integer score and an ordered SelectionReason
// trail to every candidate, per the deterministic policy in spec 10.8
// (policy version contextbundle.PolicyVersion).
func scoreCandidates(candidates []*candidateItem, graph *xref.Graph, req Request) {
	scoreCandidatesWithContext(candidates, graph, req, scoringContext{})
}

func scoreCandidatesWithContext(candidates []*candidateItem, graph *xref.Graph, req Request, sctx scoringContext) {
	fanInPercentile := fanInPercentileRanks(graph)
	query := augmentedTaskQuery(req, candidates)
	queryTerms := normalizedTerms(query)
	bm25Scores := bm25TaskTermScores(queryTerms, candidates)
	var semanticPoints []int
	if sctx.SourceCache != nil {
		semanticPoints = semanticTaskPointsWithCache(query, sctx.SourceCache, candidates)
	} else {
		semanticPoints = semanticTaskPoints(query, req.Root, candidates)
	}

	// G-A: personalized PageRank proximity to the focus/changed seeds.
	// Seed entities already score through their own focus/changed
	// signals, so only non-seed candidates receive proximity points,
	// normalized against the best non-seed candidate.
	pprSeeds := map[string]bool{}
	for _, c := range candidates {
		if (c.Flags.Focus || c.Flags.Changed) && c.EntityID != "" {
			pprSeeds[c.EntityID] = true
		}
	}
	ppr := pprScores(graph, pprSeeds)
	maxPPR := 0.0
	for _, c := range candidates {
		if c.EntityID == "" || pprSeeds[c.EntityID] {
			continue
		}
		if score := ppr[c.EntityID]; score > maxPPR {
			maxPPR = score
		}
	}

	for i, c := range candidates {
		var reasons []SelectionReason
		total := 0

		add := func(signal string, points int) {
			if points == 0 {
				return
			}
			reasons = append(reasons, SelectionReason{Signal: signal, Points: points})
			total += points
		}

		if c.Flags.ExplicitRequired {
			add("explicit_required_selector", scoreExplicitRequired)
		} else if c.Flags.ExplicitSelector {
			add("explicit_non_required_selector", scoreExplicitSelector)
		}
		if c.Flags.Changed {
			add("changed_entity", scoreChangedEntity)
		}
		if c.Flags.Focus {
			add("focus_entity", scoreFocusEntity)
		}
		if c.Flags.FailureNamed {
			add("failure_evidence_names_entity", scoreFailureNamed)
		}
		if c.Flags.DirectCallerCallee {
			add("direct_caller_or_callee", scoreDirectCallerCallee)
		}
		if c.Flags.MappedTest {
			add("mapped_test", scoreMappedTest)
		}
		if c.Flags.PublicAPI {
			add("public_api_or_interface", scorePublicAPI)
		}
		if len(queryTerms) > 0 && c.Flags.TaskTermMatch == 0 {
			c.Flags.TaskTermMatch = bm25Scores[c.ID]
		}
		if pts := int(math.Round(float64(scoreTaskTermMax) * c.Flags.TaskTermMatch)); pts > 0 {
			add("task_term_match", pts)
		}
		if semanticPoints != nil {
			add("semantic_similarity", semanticPoints[i])
		}
		if len(sctx.RiskPercentiles) > 0 && c.Kind != "file" {
			rk := riskCandidateKey(c.Path, c.Name, c.StartLine)
			if pct, ok := sctx.RiskPercentiles[rk]; ok && pct >= riskPercentileThreshold {
				c.Flags.HighRiskPercentile = true
				add("high_risk_percentile_ge_0_90", scoreHighRiskPercentile)
			}
		}
		if c.EntityID != "" {
			if pct, ok := fanInPercentile[c.EntityID]; ok && pct >= fanInPercentileThreshold {
				c.Flags.FanInHighPercentile = true
				add("fan_in_percentile_ge_0_90", scoreFanInHighPercentile)
			}
		}
		if len(sctx.RecentlyEditedPaths) > 0 && sctx.RecentlyEditedPaths[normalizeRelPath(c.Path)] {
			c.Flags.RecentlyEdited = true
			add("recently_edited", scoreRecentlyEdited)
		}
		if c.Flags.TransitiveDepth2 {
			add("transitive_graph_depth_2", scoreTransitiveDepth2)
		}
		if c.EntityID != "" && !pprSeeds[c.EntityID] {
			if pts := pprProximityPoints(ppr[c.EntityID], maxPPR); pts > 0 {
				add("ppr_graph_proximity", pts)
			}
		}
		if c.Flags.Generated && !c.Flags.ExplicitRequired && !c.Flags.ExplicitSelector {
			add("generated_not_explicitly_requested", scoreGeneratedPenalty)
		}
		if sctx.UnchangedCandidates[c.ID] && !c.Flags.ExplicitRequired {
			c.Flags.UnchangedFromReceipt = true
			add("unchanged_since_previous_receipt", scoreUnchangedPenalty)
		}

		c.Score = total
		c.Reasons = reasons
	}
}

func riskCandidateKey(path, name string, startLine int) string {
	return normalizeRelPath(path) + "\x00" + name + "\x00" + itoa(startLine)
}

// pkgRiskProvider computes per-function risk percentiles using pkg/complexity
// and pkg/risk over the candidate file subset.
type pkgRiskProvider struct{}

func (pkgRiskProvider) RiskPercentiles(ctx context.Context, idx *model.Index, graph *xref.Graph, root string, paths []string) (map[string]float64, error) {
	if idx == nil || len(paths) == 0 {
		return nil, nil
	}
	wanted := make(map[string]bool, len(paths))
	for _, p := range paths {
		wanted[normalizeRelPath(p)] = true
	}

	subIdx := *idx
	subIdx.Files = make([]model.FileSummary, 0, len(wanted))
	for _, f := range idx.Files {
		if wanted[normalizeRelPath(f.Path)] {
			subIdx.Files = append(subIdx.Files, f)
		}
	}
	if len(subIdx.Files) == 0 {
		return nil, nil
	}

	compReport, err := complexity.Analyze(&subIdx, root, complexity.Options{})
	if err != nil || compReport == nil || len(compReport.Functions) == 0 {
		return nil, err
	}
	var xg xref.Graph
	if graph != nil {
		xg = *graph
		complexity.EnrichWithXref(compReport, xg)
	}

	testLookup := buildRiskTestLookup(idx, graph)
	riskReport, err := risk.Analyze(risk.Input{
		Index:      &subIdx,
		Root:       root,
		Complexity: compReport,
		XrefGraph:  xg,
		TestMap:    testLookup,
		Since:      "90d",
	})
	if err != nil || riskReport == nil || len(riskReport.Functions) == 0 {
		return nil, err
	}

	return riskReportPercentiles(riskReport), nil
}

func riskReportPercentiles(report *risk.Report) map[string]float64 {
	if report == nil || len(report.Functions) == 0 {
		return nil
	}
	n := len(report.Functions)
	scores := make([]float64, n)
	for i, fn := range report.Functions {
		scores[i] = fn.Risk
	}
	sort.Float64s(scores)

	out := make(map[string]float64, n)
	for _, fn := range report.Functions {
		if fn.Risk <= 0 {
			continue
		}
		var pct float64
		if n == 1 {
			// A single function cannot meaningfully rank in the top 10% against peers;
			// require >= 2 functions or an elevated absolute risk score (> 0.7).
			if fn.Risk > 0.7 {
				pct = 1.0
			} else {
				pct = 0.5
			}
		} else {
			// Highest index of fn.Risk so top ties receive 1.0.
			hi := sort.SearchFloat64s(scores, math.Nextafter(fn.Risk, math.Inf(1))) - 1
			if hi < 0 {
				hi = 0
			}
			pct = float64(hi) / float64(n-1)
		}
		out[riskCandidateKey(fn.File, fn.Name, fn.StartLine)] = pct
	}
	return out
}

func buildRiskTestLookup(idx *model.Index, graph *xref.Graph) map[string]bool {
	if idx == nil || graph == nil {
		return nil
	}
	fileLang := make(map[string]string, len(idx.Files))
	for _, f := range idx.Files {
		fileLang[f.Path] = f.Language
	}
	var testIDs []string
	for _, def := range graph.Definitions {
		if def.Callable && testmap.IsTestFile(def.File, fileLang[def.File]) {
			testIDs = append(testIDs, def.ID)
		}
	}
	if len(testIDs) == 0 {
		return map[string]bool{}
	}
	walk := graph.Walk(testIDs, defaultRelatedTestDepth, false)
	lookup := make(map[string]bool, len(walk.Nodes))
	for _, node := range walk.Nodes {
		if !node.Callable || testmap.IsTestFile(node.File, fileLang[node.File]) {
			continue
		}
		lookup[fmt.Sprintf("%s\x00%s\x00%d", node.File, node.Name, node.StartLine)] = true
	}
	return lookup
}

// gitRecentlyEditedProvider gathers recently edited paths from uncommitted git
// status entries and the most recent commits. It returns nil immediately when
// root is not inside a git repository.
type gitRecentlyEditedProvider struct{}

func (gitRecentlyEditedProvider) RecentlyEditedPaths(ctx context.Context, root string) (map[string]bool, error) {
	if strings.TrimSpace(root) == "" || !hasGitAncestor(root) {
		return nil, nil
	}
	paths := map[string]bool{}

	if out, err := runGit(root, "status", "--porcelain=v1", "--untracked-files=all"); err == nil {
		for _, line := range strings.Split(out, "\n") {
			if len(line) < 4 {
				continue
			}
			p := strings.TrimSpace(line[3:])
			if idx := strings.Index(p, " -> "); idx >= 0 {
				p = p[idx+4:]
			}
			if p != "" {
				paths[normalizeRelPath(p)] = true
			}
		}
	}
	if out, err := runGit(root, "log", "-n", "5", "--name-only", "--pretty=format:"); err == nil {
		for _, line := range strings.Split(out, "\n") {
			p := strings.TrimSpace(line)
			if p != "" {
				paths[normalizeRelPath(p)] = true
			}
		}
	}
	if len(paths) == 0 {
		return nil, nil
	}
	return paths, nil
}

// resolveUnchangedCandidates inspects req.PreviousReceipts against store and
// marks any candidate whose previously delivered content is proven unchanged
// (either by identical workspace snapshot ID or matching content SHA-256).
func resolveUnchangedCandidates(idx *model.Index, req Request, store ReceiptStore, candidates []*candidateItem) map[string]bool {
	return resolveUnchangedCandidatesWithCache(idx, req, store, candidates, newSourceCache(req.Root))
}

// resolveUnchangedCandidatesWithCache is resolveUnchangedCandidates sharing
// the per-build sourceCache, so receipt content hashing does not re-read
// files already loaded for doc comments or variant construction.
func resolveUnchangedCandidatesWithCache(idx *model.Index, req Request, store ReceiptStore, candidates []*candidateItem, cache *sourceCache) map[string]bool {
	if cache == nil {
		cache = newSourceCache(req.Root)
	}
	if store == nil || len(req.PreviousReceipts) == 0 || len(candidates) == 0 {
		return nil
	}

	unchangedByEntity := map[string]bool{}
	unchangedByLoc := map[string]bool{}
	itemHashByEntity := map[string][]ReceiptItem{}
	itemHashByLoc := map[string][]ReceiptItem{}

	for _, ref := range req.PreviousReceipts {
		if strings.TrimSpace(ref.ID) == "" {
			continue
		}
		prev, ok := store.Get(ref.ID)
		if !ok {
			continue
		}
		sameSnap := ReceiptReusable(prev, req.Snapshot)
		for _, item := range prev.Items {
			if item.Path == "" && item.EntityID == "" {
				continue
			}
			locKey := receiptItemLocKey(item.Path, item.StartLine, item.EndLine)
			if sameSnap {
				if item.EntityID != "" {
					unchangedByEntity[item.EntityID] = true
				}
				unchangedByLoc[locKey] = true
			} else if item.ContentSHA256 != "" {
				if item.EntityID != "" {
					itemHashByEntity[item.EntityID] = append(itemHashByEntity[item.EntityID], item)
				}
				itemHashByLoc[locKey] = append(itemHashByLoc[locKey], item)
			}
		}
	}

	if len(unchangedByEntity) == 0 && len(unchangedByLoc) == 0 && len(itemHashByEntity) == 0 && len(itemHashByLoc) == 0 {
		return nil
	}

	out := map[string]bool{}
	for _, c := range candidates {
		if c.EntityID != "" && unchangedByEntity[c.EntityID] {
			out[c.ID] = true
			continue
		}
		locKey := receiptItemLocKey(c.Path, c.StartLine, c.EndLine)
		fileLocKey := receiptItemLocKey(c.Path, 0, 0)
		if unchangedByLoc[locKey] || unchangedByLoc[fileLocKey] {
			out[c.ID] = true
			continue
		}

		var priorItems []ReceiptItem
		if c.EntityID != "" {
			priorItems = append(priorItems, itemHashByEntity[c.EntityID]...)
		}
		priorItems = append(priorItems, itemHashByLoc[locKey]...)
		if fileLocKey != locKey {
			priorItems = append(priorItems, itemHashByLoc[fileLocKey]...)
		}
		for _, prevItem := range priorItems {
			currentHash := candidateContentHashWithCache(idx, cache, c, prevItem.Mode, req.LineNumbers)
			if ReceiptItemReusable(prevItem, currentHash) {
				out[c.ID] = true
				break
			}
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func receiptItemLocKey(path string, startLine, endLine int) string {
	return normalizeRelPath(path) + "\x00" + itoa(startLine) + "\x00" + itoa(endLine)
}

func candidateContentHash(idx *model.Index, root string, c *candidateItem, mode ProjectionMode, lineNumbers bool) string {
	return candidateContentHashWithCache(idx, newSourceCache(root), c, mode, lineNumbers)
}

func candidateContentHashWithCache(idx *model.Index, cache *sourceCache, c *candidateItem, mode ProjectionMode, lineNumbers bool) string {
	if c == nil {
		return ""
	}
	var content []byte
	if c.Kind == "file" {
		if idx == nil {
			return ""
		}
		content, _ = projectFile(idx, c.Path, mode)
	} else {
		var err error
		content, _, err = projectSymbolWithCache(cache, c, mode, lineNumbers)
		if err != nil {
			content = []byte(metadataLine(c))
		}
	}
	return sha256Hex(content)
}

// BM25 field weights and tuning parameters for task_term_match.
const (
	bm25WeightName      = 3.0
	bm25WeightReceiver  = 2.0
	bm25WeightSignature = 1.5
	bm25WeightDoc       = 1.2
	bm25WeightPath      = 1.0
	bm25K1              = 1.2
	bm25B               = 0.75
)

// bm25TaskTermScores computes field-weighted IDF/BM25 relevance scores in [0, 1]
// over each candidate's Name, Receiver, Signature, DocComment, and Path.
func bm25TaskTermScores(queryTerms map[string]bool, candidates []*candidateItem) map[string]float64 {
	if len(queryTerms) == 0 || len(candidates) == 0 {
		return nil
	}

	type docStats struct {
		weightedTF map[string]float64
		length     float64
	}
	docs := make([]docStats, len(candidates))
	df := make(map[string]int, len(queryTerms))
	totalLen := 0.0

	for i, c := range candidates {
		wtf := map[string]float64{}
		docLen := 0.0
		addField := func(text string, weight float64) {
			if strings.TrimSpace(text) == "" {
				return
			}
			freqs := termFrequencies(text)
			for term, count := range freqs {
				wtf[term] += weight * float64(count)
				docLen += float64(count)
			}
		}
		addField(c.Name, bm25WeightName)
		addField(c.Receiver, bm25WeightReceiver)
		addField(c.Signature, bm25WeightSignature)
		addField(c.DocComment, bm25WeightDoc)
		addField(c.Path, bm25WeightPath)

		docs[i] = docStats{weightedTF: wtf, length: docLen}
		totalLen += docLen
		for term := range queryTerms {
			if wtf[term] > 0 {
				df[term]++
			}
		}
	}

	n := float64(len(candidates))
	avgLen := totalLen / n
	if avgLen <= 0 {
		avgLen = 1.0
	}

	idf := make(map[string]float64, len(queryTerms))
	maxPossible := 0.0
	for term := range queryTerms {
		docFreq := float64(df[term])
		termIDF := math.Log((n-docFreq+0.5)/(docFreq+0.5) + 1.0)
		idf[term] = termIDF
		maxPossible += termIDF * (bm25K1 + 1.0)
	}
	if maxPossible <= 0 {
		return nil
	}

	out := make(map[string]float64, len(candidates))
	for i, c := range candidates {
		doc := docs[i]
		if len(doc.weightedTF) == 0 {
			continue
		}
		lengthNorm := 1.0 - bm25B + bm25B*(doc.length/avgLen)
		raw := 0.0
		for term := range queryTerms {
			tf := doc.weightedTF[term]
			if tf <= 0 {
				continue
			}
			raw += idf[term] * (tf * (bm25K1 + 1.0)) / (tf + bm25K1*lengthNorm)
		}
		norm := raw / maxPossible
		if norm > 1.0 {
			norm = 1.0
		}
		if norm > 0 {
			out[c.ID] = norm
		}
	}
	return out
}

// fanInPercentileRanks computes each definition's incoming-call percentile
// rank within the graph (0..1, 1 = highest fan-in), matching the "fan-in
// percentile ≥ 0.90" scoring signal.
// definitionFanInCounts returns the incoming-call count for every definition
// in graph order. Edge counts are summed directly so hand-assembled graphs
// (which have no built incoming-count index) behave the same as graphs from
// xref.Build; the built index wins when it reports a larger count.
func definitionFanInCounts(graph *xref.Graph) []int {
	if graph == nil || len(graph.Definitions) == 0 {
		return nil
	}
	counts := make([]int, len(graph.Definitions))
	for _, edge := range graph.Edges {
		if edge.CalleeIdx < 0 || edge.CalleeIdx >= len(counts) {
			continue
		}
		count := edge.Count
		if count < 1 {
			count = 1
		}
		counts[edge.CalleeIdx] += count
	}
	for i, def := range graph.Definitions {
		if built := graph.IncomingCount(def.ID); built > counts[i] {
			counts[i] = built
		}
	}
	return counts
}

// fileFanInCounts sums incoming-call counts per normalized file path, for
// repository-map ranking. A nil graph yields no counts.
func fileFanInCounts(graph *xref.Graph) map[string]int {
	out := map[string]int{}
	if graph == nil {
		return out
	}
	counts := definitionFanInCounts(graph)
	for i, def := range graph.Definitions {
		if !def.Callable || counts[i] <= 0 {
			continue
		}
		out[normalizeRelPath(def.File)] += counts[i]
	}
	return out
}

// fanInPercentileRanks computes each callable definition's incoming-call
// percentile rank within the graph (0..1, 1 = highest fan-in), matching the
// "fan-in percentile ≥ 0.90" scoring signal. Ranks are tie-aware: definitions
// with equal counts share the percentile of the last position in their tie
// group (the same convention riskReportPercentiles uses), so ordering inside
// a group can never manufacture a top-decile result. Guards: a graph with a
// single callable definition has no peers to rank against, and definitions
// with zero incoming calls are never high fan-in — both score 0, as does every
// definition when the whole graph has no calls.
func fanInPercentileRanks(graph *xref.Graph) map[string]float64 {
	out := map[string]float64{}
	if graph == nil || len(graph.Definitions) == 0 {
		return out
	}
	counts := definitionFanInCounts(graph)
	type scored struct {
		id    string
		count int
	}
	items := make([]scored, 0, len(graph.Definitions))
	maxCount := 0
	for i, def := range graph.Definitions {
		if !def.Callable {
			continue
		}
		items = append(items, scored{id: def.ID, count: counts[i]})
		if counts[i] > maxCount {
			maxCount = counts[i]
		}
	}
	for _, it := range items {
		out[it.id] = 0
	}
	n := len(items)
	if n <= 1 || maxCount == 0 {
		return out
	}
	sort.Slice(items, func(i, j int) bool { return items[i].count < items[j].count })
	for lo := 0; lo < n; {
		hi := lo
		for hi+1 < n && items[hi+1].count == items[lo].count {
			hi++
		}
		pct := 0.0
		if items[lo].count > 0 {
			pct = float64(hi) / float64(n-1)
		}
		for k := lo; k <= hi; k++ {
			out[items[k].id] = pct
		}
		lo = hi + 1
	}
	return out
}

// taskQuery returns the caller's own query text: the derived query when
// present, otherwise the original request.
func taskQuery(intent TaskIntent) string {
	if strings.TrimSpace(intent.DerivedQuery) != "" {
		return intent.DerivedQuery
	}
	return intent.OriginalRequest
}

// augmentedTaskQuery extends taskQuery with the structured parts of the
// request that name the work, so term and semantic scoring can match
// candidates by the entities the caller already pointed at: normalized
// focus selectors (file, symbol, kind, entity ID), changed paths, and the
// entity names failure evidence named (carried on candidates). Candidates
// are the partially generated set available at scoring / repository-map
// ranking time; names are appended in candidate order with duplicates left
// to term-frequency normalization.
func augmentedTaskQuery(req Request, candidates []*candidateItem) string {
	var b strings.Builder
	b.WriteString(taskQuery(req.Intent))
	appendPart := func(s string) {
		if strings.TrimSpace(s) == "" {
			return
		}
		b.WriteByte(' ')
		b.WriteString(s)
	}
	for _, sel := range req.Intent.Focus {
		appendPart(sel.File)
		appendPart(sel.Symbol)
		appendPart(sel.Kind)
		appendPart(sel.EntityID)
	}
	for _, p := range req.Intent.ChangedPaths {
		appendPart(p)
	}
	for _, ref := range req.Intent.FailureEvidence {
		appendPart(ref.Path)
	}
	for _, c := range candidates {
		if c == nil || !c.Flags.FailureNamed {
			continue
		}
		appendPart(c.Name)
		appendPart(c.Receiver)
	}
	return strings.TrimSpace(b.String())
}

// taskQueryTerms is the normalized term set of augmentedTaskQuery, for
// callers that rank before full scoring (repository-map candidate ranking).
func taskQueryTerms(req Request, candidates []*candidateItem) map[string]bool {
	return normalizedTerms(augmentedTaskQuery(req, candidates))
}

// normalizedTerms lowercases and splits identifiers/prose into a term set,
// breaking camelCase and snake_case/kebab-case boundaries so "HandleAuth"
// and "handle auth" overlap.
func normalizedTerms(s string) map[string]bool {
	freqs := termFrequencies(s)
	terms := make(map[string]bool, len(freqs))
	for k := range freqs {
		terms[k] = true
	}
	return terms
}

func termFrequencies(s string) map[string]int {
	freqs := map[string]int{}
	forEachTerm(s, func(term string) { freqs[term]++ })
	return freqs
}

// forEachTerm yields the lowercased terms of s, splitting on any rune that
// is not a Unicode letter or digit and on camelCase boundaries. The boundary
// rules mirror pkg/vectorindex's identifierWords so term matching and
// structural embedding see the same words: an uppercase rune starts a new
// term after a lowercase letter or digit ("handleAuth", "oauth2Token"), and
// the last uppercase of an acronym run starts a new term when a lowercase
// follows ("HTTPServer" -> "http", "server"; "JSONAPIResponse" ->
// "jsonapi", "response").
func forEachTerm(s string, yield func(string)) {
	var word strings.Builder
	flush := func() {
		if word.Len() == 0 {
			return
		}
		yield(strings.ToLower(word.String()))
		word.Reset()
	}
	runes := []rune(s)
	for i, r := range runes {
		if !unicode.IsLetter(r) && !unicode.IsDigit(r) {
			flush()
			continue
		}
		if word.Len() > 0 && unicode.IsUpper(r) {
			previous := runes[i-1]
			if unicode.IsLower(previous) || unicode.IsDigit(previous) ||
				(unicode.IsUpper(previous) && i+1 < len(runes) && unicode.IsLower(runes[i+1])) {
				flush()
			}
		}
		word.WriteRune(r)
	}
	flush()
}

func termOverlap(query, candidate map[string]bool) float64 {
	if len(query) == 0 || len(candidate) == 0 {
		return 0
	}
	hits := 0
	for term := range query {
		if candidate[term] {
			hits++
		}
	}
	return float64(hits) / float64(len(query))
}

// candidateTieBreak orders candidates deterministically when scores tie,
// using section, path, start line, entity ID, and mode (spec 10.8).
func candidateTieBreak(a, b *candidateItem, modeA, modeB ProjectionMode) bool {
	if sectionRank(a.Section) != sectionRank(b.Section) {
		return sectionRank(a.Section) < sectionRank(b.Section)
	}
	if a.Path != b.Path {
		return a.Path < b.Path
	}
	if a.StartLine != b.StartLine {
		return a.StartLine < b.StartLine
	}
	if a.EntityID != b.EntityID {
		return a.EntityID < b.EntityID
	}
	return modeA < modeB
}
