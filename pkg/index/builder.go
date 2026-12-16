// Package index builds and caches structural indexes by walking source trees and parsing files with registered language parsers.
package index

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unsafe"

	"github.com/odvcencio/gotreesitter"
	"github.com/odvcencio/gotreesitter/grammars"

	"m31labs.dev/canopy/pkg/generated"
	"m31labs.dev/canopy/pkg/ignore"
	"m31labs.dev/canopy/pkg/lang"
	"m31labs.dev/canopy/pkg/lang/treesitter"
	"m31labs.dev/canopy/pkg/model"
)

const schemaVersion = "0.3.0"

type Builder struct {
	parsers       map[string]lang.Parser
	parsersByLang map[string]lang.Parser
	explicitExts  map[string]bool
	ignore        *ignore.Matcher
	detector      *generated.Detector
	configHashes  map[string]string
	// mu guards all mutable Builder state above. Readers snapshot references
	// under RLock; long file parses never run while holding it.
	mu sync.RWMutex
}

// SetConfigHashes stores pre-computed config file hashes to embed in built indexes.
func (b *Builder) SetConfigHashes(h map[string]string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.configHashes = h
}

func (b *Builder) currentConfigHashes() map[string]string {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return b.configHashes
}

func (b *Builder) currentIgnore() *ignore.Matcher {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return b.ignore
}

func (b *Builder) currentDetector() *generated.Detector {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return b.detector
}

type BuildStats struct {
	CandidateFiles int `json:"candidate_files"`
	ParsedFiles    int `json:"parsed_files"`
	ReusedFiles    int `json:"reused_files"`
}

func NewBuilder() *Builder {
	builder := &Builder{
		parsers:       make(map[string]lang.Parser),
		parsersByLang: make(map[string]lang.Parser),
		explicitExts:  make(map[string]bool),
	}
	builder.registerTreesitterParsers()
	return builder
}

func (b *Builder) registerTreesitterParsers() {
	// AllLanguages returns metadata without loading grammars. We register lazy
	// parsers that defer grammar loading and tags-query inference until the
	// first file of each language is actually parsed — avoiding the 2-4 GB
	// memory spike from decompressing all 200+ grammars at startup.
	entries := append([]grammars.LangEntry(nil), grammars.AllLanguages()...)
	sort.Slice(entries, func(i, j int) bool {
		return entries[i].Name < entries[j].Name
	})

	for _, entry := range entries {
		// Skip entries that have no Language loader — they can never parse.
		if entry.Language == nil {
			continue
		}

		lp := newLazyParser(entry)
		b.parsersByLang[entry.Name] = lp
		for _, ext := range entry.Extensions {
			normalized := normalizeExtension(ext)
			if normalized == "" {
				continue
			}
			if _, exists := b.parsers[normalized]; exists {
				continue
			}
			b.parsers[normalized] = lp
		}
	}
}

// fallbackTagsQueries provides custom tags queries for languages where
// gotreesitter's inference produces nothing (typically RE-oriented grammars
// with non-standard node structures).
var fallbackTagsQueries = map[string]string{
	"llvm": "(fn_define (function_header name: (global_var) @name)) @definition.function\n" +
		"(declare (function_header name: (global_var) @name)) @definition.function\n" +
		"(_ callee: (value (var (global_var) @name))) @reference.call",
	"asm":         "(label (ident) @name) @definition.function",
	"disassembly": "(code_location (identifier) @name) @definition.function",
}

// lazyParser implements lang.Parser but defers grammar loading and tags-query
// inference until the first call to Parse. This avoids loading all 200+
// grammars at NewBuilder time (the root cause of OOM on large repos).
type lazyParser struct {
	entry  grammars.LangEntry
	parser *treesitter.Parser
	once   sync.Once
	err    error
}

func newLazyParser(entry grammars.LangEntry) *lazyParser {
	return &lazyParser{entry: entry}
}

func (lp *lazyParser) init() {
	// Infer the tags query on demand (loads the grammar for this one language).
	entry := lp.entry
	entry.TagsQuery = treesitter.ResolveTagsQuery(entry)
	if strings.TrimSpace(entry.TagsQuery) == "" {
		entry.TagsQuery = fallbackTagsQueries[entry.Name]
	}
	if strings.TrimSpace(entry.TagsQuery) == "" {
		lp.err = fmt.Errorf("no tags query available for %q", entry.Name)
		return
	}
	lp.parser, lp.err = treesitter.NewParser(entry)
}

func (lp *lazyParser) Language() string {
	return lp.entry.Name
}

func (lp *lazyParser) TreesitterParser() (*treesitter.Parser, error) {
	lp.once.Do(lp.init)
	if lp.err != nil {
		return nil, lp.err
	}
	return lp.parser, nil
}

func (lp *lazyParser) Parse(path string, src []byte) (model.FileSummary, error) {
	lp.once.Do(lp.init)
	if lp.err != nil {
		return model.FileSummary{}, lp.err
	}
	return lp.parser.Parse(path, src)
}

// SetIgnore configures a .canopyignore-style matcher to skip paths during indexing.
func (b *Builder) SetIgnore(m *ignore.Matcher) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.ignore = m
}

// Ignore returns the current ignore matcher, or nil if none is set.
func (b *Builder) Ignore() *ignore.Matcher {
	return b.currentIgnore()
}

// SetDetector configures a generated-file detector to tag files during indexing.
func (b *Builder) SetDetector(d *generated.Detector) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.detector = d
}

func (b *Builder) Register(extension string, parser lang.Parser) {
	if parser == nil {
		return
	}
	normalized := normalizeExtension(extension)
	if normalized == "" {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.parsers == nil {
		b.parsers = make(map[string]lang.Parser)
	}
	if b.explicitExts == nil {
		b.explicitExts = make(map[string]bool)
	}
	b.parsers[normalized] = parser
	b.explicitExts[normalized] = true
}

func normalizeExtension(extension string) string {
	normalized := strings.ToLower(strings.TrimSpace(extension))
	if normalized == "" {
		return ""
	}
	if normalized[0] != '.' {
		normalized = "." + normalized
	}
	return normalized
}

func (b *Builder) BuildPath(path string) (*model.Index, error) {
	idx, _, err := b.BuildPathIncrementalWithOptions(context.Background(), path, nil, BuildOptions{})
	return idx, err
}

// BuildPaths builds one index from selected paths under root.
// Missing paths are ignored because a git diff can contain deleted files.
func (b *Builder) BuildPaths(ctx context.Context, root string, paths []string) (*model.Index, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	root, info, err := resolveBuildTarget(root)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("selected-path index root is not a directory: %s", root)
	}

	selected := append([]string(nil), paths...)
	sort.Strings(selected)
	filesByPath := map[string]model.FileSummary{}
	errorsByPath := map[string]model.ParseError{}
	seen := make(map[string]struct{}, len(selected))
	for _, path := range selected {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return snapshotIndex(root, filesByPath, errorsByPath), ctxErr
		}
		target := filepath.Clean(path)
		if !filepath.IsAbs(target) {
			target = filepath.Join(root, filepath.FromSlash(target))
		}
		relPath, relErr := filepath.Rel(root, target)
		if relErr != nil {
			return nil, fmt.Errorf("resolve selected path %q: %w", path, relErr)
		}
		relPath = filepath.ToSlash(relPath)
		if relPath == ".." || strings.HasPrefix(relPath, "../") {
			return nil, fmt.Errorf("selected path is outside the index root: %s", path)
		}
		if _, exists := seen[relPath]; exists {
			continue
		}
		seen[relPath] = struct{}{}
		if shouldSkipIndexPath(root, target, false, b.currentIgnore()) {
			continue
		}

		fileInfo, statErr := os.Lstat(target)
		if os.IsNotExist(statErr) {
			continue
		}
		if statErr != nil {
			return nil, statErr
		}
		if fileInfo.IsDir() || fileInfo.Mode()&os.ModeSymlink != 0 {
			continue
		}

		single, _, buildErr := b.buildSingleFileWithOptions(ctx, target, fileInfo, nil, BuildOptions{})
		if buildErr != nil {
			return nil, buildErr
		}
		for _, summary := range single.Files {
			summary.Path = relPath
			for index := range summary.Symbols {
				summary.Symbols[index].File = relPath
			}
			for index := range summary.References {
				summary.References[index].File = relPath
			}
			filesByPath[relPath] = summary
		}
		for _, parseErr := range single.Errors {
			parseErr.Path = relPath
			errorsByPath[relPath] = parseErr
		}
	}

	idx := snapshotIndex(root, filesByPath, errorsByPath)
	idx.ConfigHashes = b.currentConfigHashes()
	return idx, nil
}

func (b *Builder) BuildPathIncremental(ctx context.Context, path string, previous *model.Index) (*model.Index, BuildStats, error) {
	return b.BuildPathIncrementalWithOptions(ctx, path, previous, BuildOptions{})
}

func (b *Builder) BuildPathIncrementalWithOptions(ctx context.Context, path string, previous *model.Index, opts BuildOptions) (*model.Index, BuildStats, error) {
	stats := BuildStats{}
	if ctx == nil {
		ctx = context.Background()
	}

	target, info, err := resolveBuildTarget(path)
	if err != nil {
		return nil, stats, err
	}

	// Single-file mode: parse one file directly without the gateway walk.
	if !info.IsDir() {
		return b.buildSingleFileWithOptions(ctx, target, info, previous, opts)
	}

	return b.buildDirectoryWithOptions(ctx, target, previous, opts)
}

func resolveBuildTarget(path string) (string, os.FileInfo, error) {
	if strings.TrimSpace(path) == "" {
		path = "."
	}
	target, err := filepath.Abs(path)
	if err != nil {
		return "", nil, err
	}
	target = filepath.Clean(target)
	info, err := os.Stat(target)
	if err != nil {
		return "", nil, err
	}
	return target, info, nil
}

func (b *Builder) buildDirectoryWithOptions(ctx context.Context, root string, previous *model.Index, opts BuildOptions) (*model.Index, BuildStats, error) {
	stats := BuildStats{}
	root = filepath.Clean(root)
	previousByPath := previousFilesByPath(previous, root)
	filesByPath := make(map[string]model.FileSummary, len(previousByPath))
	errorsByPath := map[string]model.ParseError{}

	b.collectReusableFiles(root, previousByPath, filesByPath, &stats, opts)
	policy := b.buildWalkPolicy(root, previousByPath)
	b.consumeWalkResults(ctx, root, policy, filesByPath, errorsByPath, &stats, opts)

	if langCount := countDistinctLanguages(filesByPath); langCount > 20 {
		fmt.Fprintf(os.Stderr, "warning: %d distinct languages detected — this may cause high memory usage\n", langCount)
	}

	index := snapshotIndex(root, filesByPath, errorsByPath)
	index.ConfigHashes = b.currentConfigHashes()
	if ctxErr := ctx.Err(); ctxErr != nil {
		return index, stats, ctxErr
	}
	return index, stats, nil
}

const defaultMaxConcurrent = 8

func (b *Builder) buildWalkPolicy(root string, previousByPath map[string]model.FileSummary) grammars.ParsePolicy {
	policy := grammars.DefaultPolicy()
	for dir := range DefaultSkipDirs() {
		policy.SkipDirs = append(policy.SkipDirs, dir)
	}
	if b.currentIgnore() != nil {
		policy.SkipDirs = append(policy.SkipDirs, b.currentIgnore().DirectoryBasenames()...)
	}
	policy.ShouldSkipDir = func(absPath string) bool {
		return shouldSkipIndexPath(root, absPath, true, b.currentIgnore())
	}

	readyByLang := map[string]bool{}
	// Cap default concurrency to defaultMaxConcurrent so multi-core builds scale
	// cleanly while keeping peak heap bounded. Explicit GTS_MAX_CONCURRENT still
	// overrides this default.
	if strings.TrimSpace(os.Getenv("GTS_MAX_CONCURRENT")) == "" && policy.MaxConcurrent > defaultMaxConcurrent {
		policy.MaxConcurrent = defaultMaxConcurrent
		policy.ChannelBuffer = policy.MaxConcurrent + 1
	}
	policy.ShouldParse = func(absPath string, size int64, modTime time.Time) bool {
		if shouldSkipIndexPath(root, absPath, false, b.currentIgnore()) {
			return false
		}
		relPath, relErr := filepath.Rel(root, absPath)
		if relErr != nil {
			return false
		}
		relPath = filepath.ToSlash(relPath)

		// Skip files we have no parser for, or languages that cannot produce
		// structural tags. The gateway parses before handing the tree back to
		// canopy, so reject unsupported languages here to avoid expensive AST
		// builds that would only become "no tags query" errors later.
		parser, ok := b.parserForIndexPath(absPath, readyByLang)
		if !ok {
			return false
		}

		// Incremental reuse: skip files that haven't changed.
		if prev, ok := previousByPath[relPath]; ok {
			lang := ""
			if parser != nil {
				lang = parser.Language()
			}
			if canReuseSummary(prev, size, modTime.UnixNano(), lang) {
				return false
			}
		}
		return true
	}

	// Skip tree-sitter parsing in the gateway when:
	// 1. A large file matches generated-file preflight (fast regex path), OR
	// 2. An ambiguous extension (.fs, .m, .h, .hh, .v, .pl, .pp) disambiguates
	//    to a different grammar than grammars.DetectLanguage's filename default,
	//    avoiding a wasted parse with the wrong grammar.
	policy.SkipTreeParse = func(absPath string, size int64) bool {
		if isAmbiguousExtension(filepath.Ext(absPath)) {
			if p, ok := b.parserForPath(absPath); ok {
				if det := grammars.DetectLanguage(absPath); det == nil || det.Name != p.Language() {
					return true
				}
			}
		}
		if b.currentDetector() == nil || size < generated.FastExtractThreshold {
			return false
		}
		relPath, relErr := filepath.Rel(root, absPath)
		if relErr != nil {
			return false
		}
		relPath = filepath.ToSlash(relPath)
		info := b.currentDetector().Detect(relPath, nil)
		return info != nil && info.Reason == "filename" ||
			generated.ShouldInspectBeforeParse(relPath, size)
	}

	return policy
}

func (b *Builder) collectReusableFiles(root string, previousByPath map[string]model.FileSummary, filesByPath map[string]model.FileSummary, stats *BuildStats, opts BuildOptions) {
	readyByExt := map[string]bool{}
	for relPath, prev := range previousByPath {
		absPath := filepath.Join(root, filepath.FromSlash(relPath))
		fi, statErr := os.Stat(absPath)
		if statErr != nil {
			// File removed or inaccessible — don't reuse.
			continue
		}
		parser, ok := b.parserForIndexPath(absPath, readyByExt)
		if !ok {
			continue
		}
		if !canReuseSummary(prev, fi.Size(), fi.ModTime().UnixNano(), parser.Language()) {
			continue
		}
		if shouldSkipIndexPath(root, absPath, false, b.currentIgnore()) {
			continue
		}
		// Clone the summary's slices before rewriting File fields: prev
		// shares its Symbols/References backing arrays with the caller's
		// previous Index, and mutating them in place would corrupt it.
		entry := cloneReusedFileSummary(prev, relPath, parser.Language(), fi.Size(), fi.ModTime().UnixNano())
		filesByPath[relPath] = entry
		stats.CandidateFiles++
		stats.ReusedFiles++
		emitBuildEvent(opts, BuildEvent{
			Kind:    BuildEventReused,
			Path:    relPath,
			Summary: entry,
			Stats:   *stats,
		})
	}
}

// cloneReusedFileSummary returns a copy of prev retargeted at relPath, with
// Symbols and References deep-copied (slice elements are values) so callers
// can rewrite per-symbol File fields without mutating the previous index's
// summaries that share the same backing arrays.
func cloneReusedFileSummary(prev model.FileSummary, relPath, language string, sizeBytes, modTimeUnixNano int64) model.FileSummary {
	entry := prev
	entry.Path = relPath
	entry.Language = language
	entry.SizeBytes = sizeBytes
	entry.ModTimeUnixNano = modTimeUnixNano
	if prev.Symbols != nil {
		entry.Symbols = make([]model.Symbol, len(prev.Symbols))
		copy(entry.Symbols, prev.Symbols)
		for i := range entry.Symbols {
			entry.Symbols[i].File = relPath
		}
	}
	if prev.References != nil {
		entry.References = make([]model.Reference, len(prev.References))
		copy(entry.References, prev.References)
		for i := range entry.References {
			entry.References[i].File = relPath
		}
	}
	return entry
}

func (b *Builder) consumeWalkResults(ctx context.Context, root string, policy grammars.ParsePolicy, filesByPath map[string]model.FileSummary, errorsByPath map[string]model.ParseError, stats *BuildStats, opts BuildOptions) {
	results, statsFn := grammars.WalkAndParse(ctx, root, policy)
	gcEvery := indexGCEvery()
	workers := policy.MaxConcurrent
	if workers < 1 {
		workers = 1
	}
	if workers > defaultMaxConcurrent {
		workers = defaultMaxConcurrent
	}

	var (
		mu        sync.Mutex
		wg        sync.WaitGroup
		processed int
	)

	workerFn := func() {
		defer wg.Done()
		for file := range results {
			b.processWalkedFile(file, root, &mu, filesByPath, errorsByPath, stats, opts)
			if gcEvery > 0 {
				mu.Lock()
				processed++
				doGC := processed%gcEvery == 0
				mu.Unlock()
				if doGC {
					runtime.GC()
				}
			}
		}
	}

	wg.Add(workers)
	for i := 0; i < workers; i++ {
		go workerFn()
	}
	wg.Wait()
	_ = statsFn()
}

func (b *Builder) processWalkedFile(file grammars.ParsedFile, root string, mu *sync.Mutex, filesByPath map[string]model.FileSummary, errorsByPath map[string]model.ParseError, stats *BuildStats, opts BuildOptions) {
	relPath, relErr := filepath.Rel(root, file.Path)
	if relErr != nil {
		relPath = file.Path
	}
	relPath = filepath.ToSlash(relPath)

	parser, ok := b.parserForPathWithContent(file.Path, file.Source)
	if !ok {
		file.Close()
		mu.Lock()
		stats.CandidateFiles++
		mu.Unlock()
		return
	}

	if file.Err != nil && !file.IsRead {
		parseErr := model.ParseError{
			Path:  relPath,
			Error: file.Err.Error(),
		}
		file.Close()
		mu.Lock()
		stats.CandidateFiles++
		errorsByPath[relPath] = parseErr
		emitBuildEvent(opts, BuildEvent{
			Kind:       BuildEventError,
			Path:       relPath,
			ParseError: parseErr,
			Stats:      *stats,
		})
		mu.Unlock()
		return
	}

	// Skip languages that lack a tags query after content-based disambiguation
	// (e.g., a Forth .fs or Wolfram .m file).
	if !parserReadyForIndex(parser) {
		file.Close()
		return
	}

	// Fast path: file was read but tree-sitter parse was skipped
	// (SkipTreeParse hook returned true, either for generated-file preflight
	// or because an ambiguous extension disambiguated away from the default).
	if file.Tree == nil && file.IsRead && file.Err == nil {
		var genInfo *model.GeneratedInfo
		if b.currentDetector() != nil {
			genInfo = b.currentDetector().Detect(relPath, file.Source)
		}
		var (
			summary  model.FileSummary
			parseErr error
		)
		if genInfo != nil {
			summary = generated.FastExtractSymbols(relPath, file.Source, parser.Language())
			summary.ParseCoverage = &model.ParseCoverage{
				Status:     model.ParseCoverageGenerated,
				StopReason: "generated_file_fast_path",
			}
		} else {
			summary, parseErr = parser.Parse(file.Path, file.Source)
		}
		file.Close()
		if parseErr != nil {
			parseFailure := model.ParseError{Path: relPath, Error: parseErr.Error()}
			mu.Lock()
			stats.CandidateFiles++
			errorsByPath[relPath] = parseFailure
			emitBuildEvent(opts, BuildEvent{
				Kind:       BuildEventError,
				Path:       relPath,
				ParseError: parseFailure,
				Stats:      *stats,
			})
			mu.Unlock()
			return
		}
		summary.Path = relPath
		summary.SizeBytes = file.Size
		summary.Language = parser.Language()
		summary.Generated = genInfo
		if fi, statErr := os.Stat(file.Path); statErr == nil {
			summary.ModTimeUnixNano = fi.ModTime().UnixNano()
		}
		for i := range summary.Symbols {
			summary.Symbols[i].File = relPath
		}
		for i := range summary.References {
			summary.References[i].File = relPath
		}
		mu.Lock()
		stats.CandidateFiles++
		delete(errorsByPath, relPath)
		filesByPath[relPath] = summary
		stats.ParsedFiles++
		emitBuildEvent(opts, BuildEvent{
			Kind:    BuildEventParsed,
			Path:    relPath,
			Summary: summary,
			Stats:   *stats,
		})
		mu.Unlock()
		return
	}

	var (
		summary  model.FileSummary
		parseErr error
	)
	// Reuse the gateway BoundTree only when it was parsed with the same grammar
	// selected after disambiguation.
	if file.Tree != nil && file.Lang != nil && file.Lang.Name == parser.Language() {
		summary, parseErr = parseIndexedFile(parser, file.Path, file.Source, file.Tree)
	} else {
		summary, parseErr = parser.Parse(file.Path, file.Source)
	}

	// Run generated-file detection before Close(), which nils Source.
	var genInfo *model.GeneratedInfo
	if b.currentDetector() != nil {
		genInfo = b.currentDetector().Detect(relPath, file.Source)
	}
	file.Close()

	if parseErr != nil {
		parseFailure := model.ParseError{
			Path:  relPath,
			Error: parseErr.Error(),
		}
		mu.Lock()
		stats.CandidateFiles++
		errorsByPath[relPath] = parseFailure
		emitBuildEvent(opts, BuildEvent{
			Kind:       BuildEventError,
			Path:       relPath,
			ParseError: parseFailure,
			Stats:      *stats,
		})
		mu.Unlock()
		return
	}

	summary.Path = relPath
	summary.SizeBytes = file.Size
	summary.ModTimeUnixNano = 0 // filled below from stat
	summary.Language = parser.Language()

	// Get mod time from disk for the summary.
	if fi, statErr := os.Stat(file.Path); statErr == nil {
		summary.ModTimeUnixNano = fi.ModTime().UnixNano()
	}

	for i := range summary.Symbols {
		summary.Symbols[i].File = relPath
	}
	for i := range summary.References {
		summary.References[i].File = relPath
	}

	summary.Generated = genInfo

	mu.Lock()
	stats.CandidateFiles++
	delete(errorsByPath, relPath)
	filesByPath[relPath] = summary
	stats.ParsedFiles++
	emitBuildEvent(opts, BuildEvent{
		Kind:    BuildEventParsed,
		Path:    relPath,
		Summary: summary,
		Stats:   *stats,
	})
	mu.Unlock()
}

type indexTreesitterParser interface {
	TreesitterParser() (*treesitter.Parser, error)
}

func parseIndexedFile(parser lang.Parser, path string, source []byte, tree *gotreesitter.BoundTree) (model.FileSummary, error) {
	if tsParser, ok := parser.(*treesitter.Parser); ok && tree != nil {
		return tsParser.ParseBoundTree(path, tree)
	}
	if lazy, ok := parser.(indexTreesitterParser); ok && tree != nil {
		tsParser, err := lazy.TreesitterParser()
		if err != nil {
			return model.FileSummary{}, err
		}
		return tsParser.ParseBoundTree(path, tree)
	}
	return parser.Parse(path, source)
}

const defaultIndexGCEvery = 0

func indexGCEvery() int {
	if raw := strings.TrimSpace(os.Getenv("CANOPY_INDEX_GC_EVERY")); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 0 {
			return defaultIndexGCEvery
		}
		return n
	}
	return defaultIndexGCEvery
}

func parserReadyForIndex(parser lang.Parser) bool {
	if parser == nil {
		return false
	}
	if lazy, ok := parser.(indexTreesitterParser); ok {
		_, err := lazy.TreesitterParser()
		return err == nil
	}
	return true
}

func shouldSkipIndexPath(root, absPath string, isDir bool, matcher *ignore.Matcher) bool {
	relPath, relErr := filepath.Rel(root, absPath)
	if relErr != nil {
		return true
	}
	relPath = filepath.ToSlash(relPath)
	if relPath == "." {
		return false
	}

	// Consult the ignore matcher first: a positive final match always
	// skips, and a negated final match (Match == false because a "!"
	// pattern was the last to match) must be able to override the
	// dot-prefixed default below instead of being unconditionally
	// skipped. Paths the matcher does not positively match fall through
	// to the dot-prefix default, preserving prior behaviour for
	// matchers that never mention the path (e.g. ".cache" stays skipped
	// under a matcher containing only "generated/**").
	if matcher != nil && matcher.Match(relPath, isDir) {
		return true
	}

	for _, seg := range strings.Split(relPath, "/") {
		if strings.HasPrefix(seg, ".") {
			if matcherNegatesPath(matcher, relPath, isDir) {
				return false
			}
			return true
		}
	}

	return false
}

// matcherNegatesPath reports whether any negated ("!") pattern in matcher
// matches relPath. Matcher.Match alone cannot answer this: an explicit
// negation and no matching pattern both surface as Match == false, yet only
// the former should override the dot-prefix skip above. Matcher exposes no
// negation query, so the negated raw patterns are recovered (see
// negatedRawPatterns) and re-parsed with "!" stripped, letting the ignore
// package's own matching semantics (dir-only patterns, "**", per-component
// matching) decide whether the negation covers this path.
func matcherNegatesPath(matcher *ignore.Matcher, relPath string, isDir bool) bool {
	negated := negatedPatternMatcher(matcher)
	return negated != nil && negated.Match(relPath, isDir)
}

func negatedPatternMatcher(matcher *ignore.Matcher) *ignore.Matcher {
	raws := negatedRawPatterns(matcher)
	if len(raws) == 0 {
		return nil
	}
	lines := make([]string, 0, len(raws))
	for _, raw := range raws {
		if stripped := strings.TrimSpace(strings.TrimPrefix(raw, "!")); stripped != "" {
			lines = append(lines, stripped)
		}
	}
	if len(lines) == 0 {
		return nil
	}
	return ignore.ParsePatterns(lines)
}

// negatedRawPatterns extracts the raw text of every negated pattern stored
// in matcher. Patterns are unexported and Matcher intentionally offers no
// accessor for them; reading them via reflection here keeps the negation
// check in pkg/index without widening the ignore package's API. Any
// mismatch (renamed fields, unexpected shape) fails closed to no negations,
// i.e. the historical dot-prefix skip behaviour. The recovered values are
// only read, never mutated through the reflected value.
func negatedRawPatterns(matcher *ignore.Matcher) (raws []string) {
	defer func() {
		if recover() != nil {
			raws = nil
		}
	}()
	if matcher == nil {
		return nil
	}
	v := reflect.ValueOf(matcher)
	if v.Kind() != reflect.Ptr || v.IsNil() {
		return nil
	}
	patterns := v.Elem().FieldByName("patterns")
	if !patterns.IsValid() || patterns.Kind() != reflect.Slice {
		return nil
	}
	// patterns is unexported; NewAt with the field address yields a
	// readable copy of the slice header without mutating the matcher.
	patterns = reflect.NewAt(patterns.Type(), unsafe.Pointer(patterns.UnsafeAddr())).Elem()
	for i := 0; i < patterns.Len(); i++ {
		p := patterns.Index(i)
		negated := p.FieldByName("negated")
		raw := p.FieldByName("raw")
		if !negated.IsValid() || !raw.IsValid() ||
			negated.Kind() != reflect.Bool || raw.Kind() != reflect.String {
			continue
		}
		if negated.Bool() {
			raws = append(raws, raw.String())
		}
	}
	return raws
}

// buildSingleFile handles the single-file indexing path (when the target is
// a file rather than a directory).
func (b *Builder) buildSingleFileWithOptions(ctx context.Context, target string, info os.FileInfo, previous *model.Index, opts BuildOptions) (*model.Index, BuildStats, error) {
	stats := BuildStats{}
	root := filepath.Clean(filepath.Dir(target))
	filesByPath := map[string]model.FileSummary{}
	errorsByPath := map[string]model.ParseError{}

	parser, ok := b.parserForPath(target)
	if !ok {
		return snapshotIndex(root, filesByPath, errorsByPath), stats, nil
	}
	if !parserReadyForIndex(parser) {
		return snapshotIndex(root, filesByPath, errorsByPath), stats, nil
	}

	relPath, relErr := filepath.Rel(root, target)
	if relErr != nil {
		relPath = filepath.Base(target)
	}
	relPath = filepath.ToSlash(relPath)

	stats.CandidateFiles = 1

	previousByPath := previousFilesByPath(previous, root)
	if prev, ok := previousByPath[relPath]; ok && canReuseSummary(prev, info.Size(), info.ModTime().UnixNano(), parser.Language()) {
		reused := cloneReusedFileSummary(prev, relPath, parser.Language(), info.Size(), info.ModTime().UnixNano())
		filesByPath[relPath] = reused
		stats.ReusedFiles = 1
		emitBuildEvent(opts, BuildEvent{
			Kind:    BuildEventReused,
			Path:    relPath,
			Summary: reused,
			Stats:   stats,
		})
		return snapshotIndex(root, filesByPath, errorsByPath), stats, nil
	}

	if ctxErr := ctx.Err(); ctxErr != nil {
		return snapshotIndex(root, filesByPath, errorsByPath), stats, ctxErr
	}

	source, readErr := os.ReadFile(target)
	if readErr != nil {
		parseErr := model.ParseError{
			Path:  relPath,
			Error: readErr.Error(),
		}
		errorsByPath[relPath] = parseErr
		emitBuildEvent(opts, BuildEvent{
			Kind:       BuildEventError,
			Path:       relPath,
			ParseError: parseErr,
			Stats:      stats,
		})
		return snapshotIndex(root, filesByPath, errorsByPath), stats, nil
	}

	summary, parseErr := parser.Parse(target, source)
	if parseErr != nil {
		parseFailure := model.ParseError{
			Path:  relPath,
			Error: parseErr.Error(),
		}
		errorsByPath[relPath] = parseFailure
		emitBuildEvent(opts, BuildEvent{
			Kind:       BuildEventError,
			Path:       relPath,
			ParseError: parseFailure,
			Stats:      stats,
		})
		return snapshotIndex(root, filesByPath, errorsByPath), stats, nil
	}

	summary.Path = relPath
	summary.SizeBytes = info.Size()
	summary.ModTimeUnixNano = info.ModTime().UnixNano()
	summary.Language = parser.Language()
	for i := range summary.Symbols {
		summary.Symbols[i].File = relPath
	}
	for i := range summary.References {
		summary.References[i].File = relPath
	}
	if b.currentDetector() != nil {
		summary.Generated = b.currentDetector().Detect(relPath, source)
	}
	filesByPath[relPath] = summary
	stats.ParsedFiles = 1
	emitBuildEvent(opts, BuildEvent{
		Kind:    BuildEventParsed,
		Path:    relPath,
		Summary: summary,
		Stats:   stats,
	})

	index := snapshotIndex(root, filesByPath, errorsByPath)
	index.ConfigHashes = b.currentConfigHashes()
	if ctxErr := ctx.Err(); ctxErr != nil {
		return index, stats, ctxErr
	}
	return index, stats, nil
}

func previousFilesByPath(previous *model.Index, root string) map[string]model.FileSummary {
	reused := map[string]model.FileSummary{}
	if previous == nil || previous.Version != schemaVersion {
		return reused
	}

	previousRoot := filepath.Clean(previous.Root)
	if previousRoot != root {
		return reused
	}

	for _, file := range previous.Files {
		reused[file.Path] = file
	}
	return reused
}

func canReuseSummary(summary model.FileSummary, sizeBytes int64, modTimeUnixNano int64, language string) bool {
	if summary.Language != language {
		return false
	}
	if summary.SizeBytes != sizeBytes {
		return false
	}
	if summary.ModTimeUnixNano != modTimeUnixNano {
		return false
	}
	return true
}

func (b *Builder) parserForPath(path string) (lang.Parser, bool) {
	return b.parserForPathWithContent(path, nil)
}

func (b *Builder) parserForPathWithContent(path string, content []byte) (lang.Parser, bool) {
	b.mu.RLock()
	defer b.mu.RUnlock()
	ext := strings.ToLower(filepath.Ext(path))
	if b.explicitExts != nil && b.explicitExts[ext] {
		parser, ok := b.parsers[ext]
		return parser, ok
	}
	if isAmbiguousExtension(ext) && len(b.parsersByLang) > 0 {
		if content == nil {
			content = sniffFileHeader(path)
		}
		if langName := DisambiguateExtension(path, content); langName != "" {
			if parser, ok := b.parsersByLang[langName]; ok {
				return parser, true
			}
		}
	}
	parser, ok := b.parsers[ext]
	return parser, ok
}

// parserForIndexPathMu guards every readyByLang cache map passed to
// parserForIndexPath. buildWalkPolicy's ShouldParse callback captures such a
// map and may be invoked concurrently by the gateway walker, so the map must
// never be read or written without holding this mutex. The (comparatively
// expensive) parserReadyForIndex probe runs outside the lock: concurrent
// probes for the same language are harmless because lazy parsers initialise
// via sync.Once, and the map write is what the lock protects.
var parserForIndexPathMu sync.Mutex

func (b *Builder) parserForIndexPath(path string, readyByLang map[string]bool) (lang.Parser, bool) {
	parser, ok := b.parserForPath(path)
	if !ok {
		return nil, false
	}
	key := parser.Language()
	if key == "" {
		key = strings.ToLower(filepath.Ext(path))
	}
	if readyByLang != nil {
		parserForIndexPathMu.Lock()
		ready, cached := readyByLang[key]
		parserForIndexPathMu.Unlock()
		if cached {
			if !ready {
				return nil, false
			}
			return parser, true
		}
	}
	ready := parserReadyForIndex(parser)
	if readyByLang != nil {
		parserForIndexPathMu.Lock()
		readyByLang[key] = ready
		parserForIndexPathMu.Unlock()
	}
	if !ready {
		return nil, false
	}
	return parser, true
}

func (b *Builder) ParserForPath(path string) (lang.Parser, bool) {
	return b.parserForPath(path)
}

func countDistinctLanguages(files map[string]model.FileSummary) int {
	langs := make(map[string]bool)
	for _, f := range files {
		if f.Language != "" {
			langs[f.Language] = true
		}
	}
	return len(langs)
}
