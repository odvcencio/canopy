package main

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/spf13/cobra"

	"github.com/odvcencio/gotreesitter"
	"github.com/odvcencio/gotreesitter/grammars"
	tsgrep "github.com/odvcencio/gotreesitter/grep"
	"m31labs.dev/canopy/pkg/index"
	"m31labs.dev/canopy/pkg/query"
)

const (
	defaultStructuralGrepTimeout = 2 * time.Second
	defaultStructuralGrepWorkers = 4
)

// grepMode indicates which engine to dispatch to.
type grepMode int

const (
	grepModeAuto       grepMode = iota
	grepModeStructural          // forced via --structural / -S
	grepModeSelector            // forced via --selector
)

// detectGrepMode inspects the pattern text and returns a best-guess mode.
//
//  1. If the pattern starts with "find " → structural (full query syntax).
//  2. If the pattern contains $ followed by a letter → structural (metavariable).
//  3. If the pattern matches word[ → selector DSL.
//  4. Otherwise → structural (try first, fall back to selector).
func detectGrepMode(pattern string) grepMode {
	trimmed := strings.TrimSpace(pattern)

	// Rule 1: explicit "find" keyword.
	if strings.HasPrefix(trimmed, "find ") || strings.HasPrefix(trimmed, "find\t") {
		return grepModeStructural
	}

	// Rule 2: metavariable ($NAME, $$$PARAMS, etc.)
	metavarRE := regexp.MustCompile(`\$[A-Za-z]`)
	if metavarRE.MatchString(trimmed) {
		return grepModeStructural
	}

	// Rule 3: selector DSL — word followed by [
	selectorRE := regexp.MustCompile(`^[a-z_][a-z0-9_]*\[`)
	if selectorRE.MatchString(trimmed) {
		return grepModeSelector
	}

	// Rule 3b: bare kind without brackets is also selector (e.g. "type_definition")
	bareKindRE := regexp.MustCompile(`^[a-z_][a-z0-9_]*$`)
	if bareKindRE.MatchString(trimmed) {
		return grepModeSelector
	}

	// Rule 3c: wildcard selector
	if trimmed == "*" || strings.HasPrefix(trimmed, "*[") {
		return grepModeSelector
	}

	// Rule 4: ambiguous — prefer structural.
	return grepModeStructural
}

func newGrepCmd() *cobra.Command {
	var cachePath string
	var noCache bool
	var jsonOutput bool
	var countOnly bool
	var forceStructural bool
	var forceSelector bool
	var lang string
	var rewrite string
	var where string
	var limit int

	cmd := &cobra.Command{
		Use:     "grep <pattern> [path]",
		Aliases: []string{"gtsgrep"},
		Short:   "Structural grep — code patterns and selector DSL",
		Long: `Structural grep over source code using two complementary engines.

STRUCTURAL MODE (code patterns with metavariables):
  Patterns use $NAME metavariables that match AST nodes structurally.
  Metavariables: $NAME (single), $$$NAME (variadic), $_ (wildcard).
  Uses the gotreesitter structural grep engine.

SELECTOR MODE (indexed symbol queries):
  Patterns use the selector DSL: kind[filter1,filter2,...] against the
  structural index. Useful for kind-based queries without full parsing.

AUTO-DETECTION:
  The engine is chosen automatically based on the pattern syntax:
  - Starts with "find " or contains $+letter → structural
  - Matches word[ or bare tree-sitter kind      → selector
  - Otherwise                                    → structural

  Use --structural/-S or --selector to force a specific engine.`,
		Example: `  # Structural mode — find Go functions returning error
  gts grep 'func $NAME($$$) error' pkg/

  # Structural mode — with language prefix
  gts grep 'find go::func $NAME($$$) error' .

  # Structural mode — with where clause
  gts grep 'func $NAME($$$)' pkg/ --where 'matches($NAME, "^Test")'

  # Structural mode — rewrite
  gts grep '$ERR.Unwrap()' pkg/ --rewrite '$ERR.Error()'

  # Selector mode — find functions by name regex
  gts grep 'function_definition[name=/^Test/]' ./tests/

  # Selector mode — methods by receiver
  gts grep 'method_definition[receiver=/Server/]' internal/api/

  # Force a specific mode
  gts grep -S 'error' pkg/
  gts grep --selector 'type_definition' pkg/`,
		Args: cobra.RangeArgs(1, 2),
		RunE: func(cmd *cobra.Command, args []string) error {
			pattern := args[0]
			target := "."
			if len(args) == 2 {
				target = args[1]
			}

			// Determine mode.
			mode := grepModeAuto
			if forceStructural && forceSelector {
				return fmt.Errorf("cannot use both --structural and --selector")
			}
			if forceStructural {
				mode = grepModeStructural
			} else if forceSelector {
				mode = grepModeSelector
			} else {
				mode = detectGrepMode(pattern)
			}

			// Validate mode-specific flags.
			if mode == grepModeSelector {
				if rewrite != "" {
					return fmt.Errorf("--rewrite is only supported in structural mode (-S)")
				}
				if where != "" {
					return fmt.Errorf("--where is only supported in structural mode (-S)")
				}
				if lang != "" {
					return fmt.Errorf("--lang is only supported in structural mode (-S)")
				}
			}

			switch mode {
			case grepModeStructural:
				return runStructuralGrep(pattern, target, lang, where, rewrite, jsonOutput, countOnly, limit)
			case grepModeSelector:
				return runSelectorGrep(cmd, pattern, target, cachePath, noCache, jsonOutput, countOnly, limit)
			default:
				// Auto resolved to structural above; this shouldn't happen.
				return runStructuralGrep(pattern, target, lang, where, rewrite, jsonOutput, countOnly, limit)
			}
		},
	}

	cmd.Flags().StringVar(&cachePath, "cache", "", "load index from cache instead of parsing (selector mode)")
	cmd.Flags().BoolVar(&noCache, "no-cache", false, "skip auto-discovery of cached index")
	cmd.Flags().BoolVar(&jsonOutput, "json", false, "emit JSON output")
	cmd.Flags().BoolVar(&countOnly, "count", false, "print the number of matches")
	cmd.Flags().BoolVarP(&forceStructural, "structural", "S", false, "force structural mode (code patterns)")
	cmd.Flags().BoolVar(&forceSelector, "selector", false, "force selector mode (indexed symbol queries)")
	cmd.Flags().StringVar(&lang, "lang", "", "language for structural grep (auto-detected from files if omitted)")
	cmd.Flags().StringVar(&rewrite, "rewrite", "", "replacement template for structural matches")
	cmd.Flags().StringVar(&where, "where", "", "where-clause constraint for structural matches")
	cmd.Flags().IntVar(&limit, "limit", 1000, "maximum number of results (0 for unlimited)")
	return cmd
}

// runSelectorGrep runs the original selector-DSL based grep against the structural index.
func runSelectorGrep(cmd *cobra.Command, pattern, target, cachePath string, noCache, jsonOutput, countOnly bool, limit int) error {
	selector, err := query.ParseSelector(pattern)
	if err != nil {
		return err
	}

	idx, err := loadOrBuild(cmd, cachePath, target, noCache)
	if err != nil {
		return err
	}

	truncated := false
	matches := make([]grepMatch, 0, 256)
selectorOuter:
	for _, file := range idx.Files {
		for _, symbol := range file.Symbols {
			if !selector.Match(symbol) {
				continue
			}
			matches = append(matches, grepMatch{
				File:      file.Path,
				Kind:      symbol.Kind,
				Name:      symbol.Name,
				Signature: symbol.Signature,
				StartLine: symbol.StartLine,
				EndLine:   symbol.EndLine,
			})
			if limit > 0 && len(matches) >= limit {
				truncated = true
				break selectorOuter
			}
		}
	}

	sort.Slice(matches, func(i, j int) bool {
		if matches[i].File == matches[j].File {
			if matches[i].StartLine == matches[j].StartLine {
				return matches[i].Name < matches[j].Name
			}
			return matches[i].StartLine < matches[j].StartLine
		}
		return matches[i].File < matches[j].File
	})

	if jsonOutput {
		if countOnly {
			return emitJSON(struct {
				Mode      string `json:"mode"`
				Count     int    `json:"count"`
				Truncated bool   `json:"truncated,omitempty"`
			}{
				Mode:      "selector",
				Count:     len(matches),
				Truncated: truncated,
			})
		}
		return emitJSON(struct {
			Mode      string      `json:"mode"`
			Matches   []grepMatch `json:"matches"`
			Count     int         `json:"count"`
			Truncated bool        `json:"truncated,omitempty"`
		}{
			Mode:      "selector",
			Matches:   matches,
			Count:     len(matches),
			Truncated: truncated,
		})
	}

	if countOnly {
		fmt.Println(len(matches))
		if truncated {
			fmt.Printf("truncated: limit=%d\n", limit)
		}
		return nil
	}

	for _, match := range matches {
		if match.Signature != "" {
			fmt.Printf("%s:%d:%d %s %s\n", match.File, match.StartLine, match.EndLine, match.Kind, match.Signature)
			continue
		}
		fmt.Printf("%s:%d:%d %s %s\n", match.File, match.StartLine, match.EndLine, match.Kind, match.Name)
	}
	if truncated {
		fmt.Fprintf(os.Stderr, "warning: results truncated at limit=%d, use --limit 0 for all\n", limit)
	}
	return nil
}

type structuralGrepCandidate struct {
	absPath string
	relPath string
	entry   *grammars.LangEntry
}

type compiledStructuralQuery struct {
	query     *gotreesitter.Query
	lang      *gotreesitter.Language
	capToMeta map[string]string
	isSexp    bool
}

type structuralGrepRunStats struct {
	compiledLanguages int64
	parsedFiles       int64
}

type structuralGrepOutput struct {
	matches      []structuralGrepMatch
	rewriteEdits []structuralRewriteResult
	truncated    bool
	stats        structuralGrepRunStats
}

// runStructuralGrep runs the gotreesitter structural grep engine over a file tree.
func runStructuralGrep(pattern, target, langName, whereCl, rewriteTpl string, jsonOutput, countOnly bool, limit int) error {
	out, err := executeStructuralGrep(pattern, target, langName, whereCl, rewriteTpl, limit)
	if err != nil {
		return err
	}
	matches := out.matches
	rewriteEdits := out.rewriteEdits
	truncated := out.truncated

	// Output.
	if jsonOutput {
		if countOnly {
			return emitJSON(struct {
				Mode      string `json:"mode"`
				Count     int    `json:"count"`
				Truncated bool   `json:"truncated,omitempty"`
			}{
				Mode:      "structural",
				Count:     len(matches),
				Truncated: truncated,
			})
		}
		return emitJSON(struct {
			Mode      string                    `json:"mode"`
			Matches   []structuralGrepMatch     `json:"matches"`
			Count     int                       `json:"count"`
			Truncated bool                      `json:"truncated,omitempty"`
			Edits     []structuralRewriteResult `json:"edits,omitempty"`
		}{
			Mode:      "structural",
			Matches:   matches,
			Count:     len(matches),
			Truncated: truncated,
			Edits:     rewriteEdits,
		})
	}

	if countOnly {
		fmt.Println(len(matches))
		if truncated {
			fmt.Printf("truncated: limit=%d\n", limit)
		}
		return nil
	}

	for _, m := range matches {
		fmt.Printf("%s:%d :: %s\n", m.File, m.StartLine, m.Text)
		if len(m.Captures) > 0 {
			// Sort capture names for deterministic output.
			names := make([]string, 0, len(m.Captures))
			for name := range m.Captures {
				names = append(names, name)
			}
			sort.Strings(names)
			for _, name := range names {
				fmt.Printf("  $%s = %s\n", name, m.Captures[name])
			}
		}
	}
	if truncated {
		fmt.Fprintf(os.Stderr, "warning: results truncated at limit=%d, use --limit 0 for all\n", limit)
	}

	if len(rewriteEdits) > 0 {
		fmt.Printf("\n--- rewrite edits ---\n")
		for _, rr := range rewriteEdits {
			for _, edit := range rr.Edits {
				fmt.Printf("%s: replace bytes [%d:%d] with %q\n",
					rr.File, edit.StartByte, edit.EndByte, string(edit.Replacement))
			}
		}
	}

	return nil
}

func executeStructuralGrep(pattern, target, langName, whereCl, rewriteTpl string, limit int) (structuralGrepOutput, error) {
	fullQuery := buildStructuralQuery(pattern, langName, whereCl, rewriteTpl)

	stmt, err := tsgrep.ParseQuery(fullQuery)
	if err != nil {
		return structuralGrepOutput{}, fmt.Errorf("structural grep: %w", err)
	}

	var whereFilter tsgrep.WhereFilter
	if stmt.Where != "" {
		whereFilter, err = tsgrep.CompileWhere(stmt.Where)
		if err != nil {
			return structuralGrepOutput{}, fmt.Errorf("structural grep where: %w", err)
		}
	}

	// Determine language filter: prefer explicit langName flag, otherwise stmt.Lang
	// (unless stmt.Lang is "sexp", which selects S-expression mode rather than a language).
	filterLang := strings.TrimSpace(langName)
	if filterLang == "" && stmt.Lang != "" && stmt.Lang != "sexp" {
		filterLang = stmt.Lang
	}
	targetLangName := ""
	if filterLang != "" {
		if entry := grammars.DetectLanguageByName(filterLang); entry != nil {
			targetLangName = entry.Name
		} else {
			return structuralGrepOutput{}, fmt.Errorf("structural grep: unknown language %q", filterLang)
		}
	}

	absTarget, err := filepath.Abs(target)
	if err != nil {
		return structuralGrepOutput{}, fmt.Errorf("resolve path: %w", err)
	}

	candidates, err := collectStructuralGrepFiles(absTarget, targetLangName)
	if err != nil {
		return structuralGrepOutput{}, err
	}
	if len(candidates) == 0 {
		return structuralGrepOutput{}, nil
	}

	// Compile query ONCE per distinct language present in candidates.
	compiledByLang := make(map[string]*compiledStructuralQuery)
	failedLang := make(map[string]bool)
	var stats structuralGrepRunStats

	filtered := make([]structuralGrepCandidate, 0, len(candidates))
	for _, cand := range candidates {
		name := cand.entry.Name
		if failedLang[name] {
			continue
		}
		if _, ok := compiledByLang[name]; !ok {
			lang := cand.entry.Language()
			if lang == nil {
				failedLang[name] = true
				continue
			}
			compiled, compErr := compileStructuralQueryForLang(stmt, lang)
			if compErr != nil {
				failedLang[name] = true
				continue
			}
			compiledByLang[name] = compiled
			stats.compiledLanguages++
		}
		filtered = append(filtered, cand)
	}
	if len(filtered) == 0 {
		return structuralGrepOutput{stats: stats}, nil
	}

	// Parse each matching file ONCE across bounded workers and execute the
	// pre-compiled query directly on the parsed tree.
	workerCount := min(defaultStructuralGrepWorkers, runtime.GOMAXPROCS(0), len(filtered))
	if workerCount < 1 {
		workerCount = 1
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	type fileOutput struct {
		matches []structuralGrepMatch
		rewrite *structuralRewriteResult
	}
	outputs := make([]fileOutput, len(filtered))
	var parsedCount atomic.Int64
	var matchCount atomic.Int64
	var truncatedFlag atomic.Bool

	jobs := make(chan int, workerCount*2)
	var wg sync.WaitGroup
	for range workerCount {
		wg.Add(1)
		go func() {
			defer wg.Done()
			parsers := make(map[*gotreesitter.Language]*gotreesitter.Parser)
			timeoutMicros := uint64(defaultStructuralGrepTimeout / time.Microsecond)

			for idx := range jobs {
				if ctx.Err() != nil {
					continue
				}
				cand := filtered[idx]
				compiled := compiledByLang[cand.entry.Name]
				source, readErr := os.ReadFile(cand.absPath)
				if readErr != nil {
					continue
				}

				parser, ok := parsers[compiled.lang]
				if !ok {
					parser = gotreesitter.NewParser(compiled.lang)
					parser.SetTimeoutMicros(timeoutMicros)
					parsers[compiled.lang] = parser
				}

				var (
					tree     *gotreesitter.Tree
					parseErr error
				)
				if cand.entry.TokenSourceFactory != nil {
					ts := cand.entry.TokenSourceFactory(source, compiled.lang)
					if ts != nil {
						tree, parseErr = parser.ParseWithTokenSource(source, ts)
					}
				}
				if tree == nil && parseErr == nil {
					tree, parseErr = parser.Parse(source)
				}
				parsedCount.Add(1)
				if parseErr != nil || tree == nil {
					continue
				}
				if tree.ParseStoppedEarly() || tree.RootNode() == nil {
					tree.Release()
					continue
				}

				root := tree.RootNode()
				results := matchCompiledOnTree(compiled, root, source)
				if whereFilter != nil && len(results) > 0 {
					kept := results[:0]
					for i := range results {
						if whereFilter(&results[i], source, compiled.lang) {
							kept = append(kept, results[i])
						}
					}
					results = kept
				}

				if len(results) > 0 {
					fileMatches := make([]structuralGrepMatch, 0, len(results))
					for _, res := range results {
						startLine := byteOffsetToLine(source, res.StartByte)
						endLine := byteOffsetToLine(source, res.EndByte)
						matchText := ""
						if res.EndByte <= uint32(len(source)) {
							matchText = compactNodeText(string(source[res.StartByte:res.EndByte]))
						}
						caps := make(map[string]string, len(res.Captures))
						for name, c := range res.Captures {
							caps[name] = string(c.Text)
						}
						fileMatches = append(fileMatches, structuralGrepMatch{
							File:      cand.relPath,
							StartLine: startLine,
							EndLine:   endLine,
							Text:      matchText,
							Captures:  caps,
						})
					}
					outputs[idx].matches = fileMatches

					if stmt.Replace != "" {
						edits := computeStructuralRewriteEdits(root, results, stmt.Replace, !compiled.isSexp)
						if len(edits) > 0 {
							outputs[idx].rewrite = &structuralRewriteResult{
								File:  cand.relPath,
								Edits: edits,
							}
						}
					}

					if limit > 0 && int(matchCount.Add(int64(len(fileMatches)))) >= limit {
						truncatedFlag.Store(true)
						cancel()
					}
				}
				tree.Release()
			}
		}()
	}

	for i := range filtered {
		if ctx.Err() != nil {
			break
		}
		jobs <- i
	}
	close(jobs)
	wg.Wait()

	stats.parsedFiles = parsedCount.Load()

	var matches []structuralGrepMatch
	var rewriteEdits []structuralRewriteResult
	for _, fo := range outputs {
		if len(fo.matches) > 0 {
			matches = append(matches, fo.matches...)
		}
		if fo.rewrite != nil {
			rewriteEdits = append(rewriteEdits, *fo.rewrite)
		}
	}

	// Sort deterministically before applying exact limit truncation.
	sort.Slice(matches, func(i, j int) bool {
		if matches[i].File == matches[j].File {
			if matches[i].StartLine == matches[j].StartLine {
				return matches[i].Text < matches[j].Text
			}
			return matches[i].StartLine < matches[j].StartLine
		}
		return matches[i].File < matches[j].File
	})

	truncated := truncatedFlag.Load()
	if limit > 0 && len(matches) > limit {
		matches = matches[:limit]
		truncated = true
	}

	return structuralGrepOutput{
		matches:      matches,
		rewriteEdits: rewriteEdits,
		truncated:    truncated,
		stats:        stats,
	}, nil
}

func collectStructuralGrepFiles(absTarget, targetLangName string) ([]structuralGrepCandidate, error) {
	info, err := os.Stat(absTarget)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() {
		entry := grammars.DetectLanguage(absTarget)
		if entry == nil || entry.Language == nil {
			return nil, nil
		}
		if targetLangName != "" && entry.Name != targetLangName {
			return nil, nil
		}
		return []structuralGrepCandidate{{
			absPath: absTarget,
			relPath: filepath.Base(absTarget),
			entry:   entry,
		}}, nil
	}

	matcher, err := index.LoadWorkspaceIgnoreMatcher(absTarget)
	if err != nil {
		return nil, err
	}
	skipDirs := index.DefaultSkipDirs()

	var out []structuralGrepCandidate
	walkErr := filepath.Walk(absTarget, func(path string, fi os.FileInfo, wErr error) error {
		if wErr != nil {
			return nil
		}
		rel, relErr := filepath.Rel(absTarget, path)
		if relErr != nil {
			return nil
		}
		rel = filepath.ToSlash(rel)
		if rel == "." {
			return nil
		}
		if fi.IsDir() {
			name := fi.Name()
			if name == ".git" || name == ".canopy" || skipDirs[name] {
				return filepath.SkipDir
			}
			if matcher != nil && matcher.Match(rel, true) {
				return filepath.SkipDir
			}
			return nil
		}
		if !fi.Mode().IsRegular() {
			return nil
		}
		if matcher != nil && matcher.Match(rel, false) {
			return nil
		}
		entry := grammars.DetectLanguage(path)
		if entry == nil || entry.Language == nil {
			return nil
		}
		if targetLangName != "" && entry.Name != targetLangName {
			return nil
		}
		out = append(out, structuralGrepCandidate{
			absPath: path,
			relPath: rel,
			entry:   entry,
		})
		return nil
	})
	if walkErr != nil {
		return nil, walkErr
	}
	return out, nil
}

func compileStructuralQueryForLang(stmt tsgrep.Query, lang *gotreesitter.Language) (*compiledStructuralQuery, error) {
	if stmt.Lang == "sexp" {
		q, err := gotreesitter.NewQuery(stmt.Pattern, lang)
		if err != nil {
			return nil, err
		}
		return &compiledStructuralQuery{
			query:  q,
			lang:   lang,
			isSexp: true,
		}, nil
	}
	cp, err := tsgrep.CompilePattern(lang, stmt.Pattern)
	if err != nil {
		return nil, err
	}
	var capToMeta map[string]string
	if len(cp.MetaVars) > 0 {
		capToMeta = make(map[string]string, len(cp.MetaVars))
		for _, mv := range cp.MetaVars {
			if mv.Wildcard {
				continue
			}
			capToMeta[mv.Name] = mv.Name
		}
	}
	return &compiledStructuralQuery{
		query:     cp.Query,
		lang:      lang,
		capToMeta: capToMeta,
		isSexp:    false,
	}, nil
}

func matchCompiledOnTree(compiled *compiledStructuralQuery, root *gotreesitter.Node, source []byte) []tsgrep.Result {
	qMatches := compiled.query.ExecuteNode(root, compiled.lang, source)
	if len(qMatches) == 0 {
		return nil
	}
	results := make([]tsgrep.Result, 0, len(qMatches))
	for _, qm := range qMatches {
		r := tsgrep.Result{
			StartByte: ^uint32(0),
			EndByte:   0,
			Captures:  make(map[string]tsgrep.Capture),
		}
		for _, qc := range qm.Captures {
			node := qc.Node
			if node == nil {
				continue
			}
			sb := node.StartByte()
			eb := node.EndByte()
			if sb < r.StartByte {
				r.StartByte = sb
			}
			if eb > r.EndByte {
				r.EndByte = eb
			}
			name := qc.Name
			if compiled.capToMeta != nil {
				if metaName, ok := compiled.capToMeta[name]; ok {
					name = metaName
				}
			}
			if strings.HasPrefix(name, "_lit_") {
				continue
			}
			r.Captures[name] = tsgrep.Capture{
				Name:      name,
				Text:      []byte(qc.Text(source)),
				StartByte: sb,
				EndByte:   eb,
				Node:      node,
			}
		}
		if r.StartByte == ^uint32(0) {
			r.StartByte = 0
			r.EndByte = 0
		}
		results = append(results, r)
	}
	return results
}

func computeStructuralRewriteEdits(root *gotreesitter.Node, results []tsgrep.Result, template string, hasMeta bool) []tsgrep.Edit {
	type candidate struct {
		start uint32
		end   uint32
		edit  tsgrep.Edit
	}
	var cands []candidate
	for _, r := range results {
		if len(r.Captures) == 0 {
			continue
		}
		capTexts := make(map[string]string, len(r.Captures))
		for name, c := range r.Captures {
			capTexts[name] = string(c.Text)
		}
		matchStart := r.StartByte
		matchEnd := r.EndByte
		if mroot := findSmallestEnclosingNode(root, r.StartByte, r.EndByte); mroot != nil {
			matchStart = mroot.StartByte()
			matchEnd = mroot.EndByte()
		}
		replaced := substituteRewriteTemplate(template, capTexts, hasMeta)
		cands = append(cands, candidate{
			start: matchStart,
			end:   matchEnd,
			edit: tsgrep.Edit{
				StartByte:   matchStart,
				EndByte:     matchEnd,
				Replacement: []byte(replaced),
			},
		})
	}
	if len(cands) == 0 {
		return nil
	}
	sort.Slice(cands, func(i, j int) bool {
		if cands[i].start == cands[j].start {
			return cands[i].end > cands[j].end
		}
		return cands[i].start < cands[j].start
	})
	edits := make([]tsgrep.Edit, 0, len(cands))
	edits = append(edits, cands[0].edit)
	lastEnd := cands[0].end
	for i := 1; i < len(cands); i++ {
		if cands[i].start < lastEnd {
			continue
		}
		edits = append(edits, cands[i].edit)
		lastEnd = cands[i].end
	}
	return edits
}

func findSmallestEnclosingNode(root *gotreesitter.Node, start, end uint32) *gotreesitter.Node {
	if root == nil {
		return nil
	}
	best := root
	var search func(n *gotreesitter.Node)
	search = func(n *gotreesitter.Node) {
		if n == nil {
			return
		}
		if n.StartByte() <= start && n.EndByte() >= end {
			if (n.EndByte() - n.StartByte()) < (best.EndByte() - best.StartByte()) {
				best = n
			}
			for i := 0; i < n.ChildCount(); i++ {
				search(n.Child(i))
			}
		}
	}
	search(root)
	return best
}

func substituteRewriteTemplate(template string, captures map[string]string, hasMeta bool) string {
	if len(captures) == 0 {
		return template
	}
	names := make([]string, 0, len(captures))
	for name := range captures {
		names = append(names, name)
	}
	sort.Slice(names, func(i, j int) bool {
		return len(names[i]) > len(names[j])
	})
	result := template
	if !hasMeta {
		for _, name := range names {
			result = strings.ReplaceAll(result, "@"+name, captures[name])
		}
		return result
	}
	for _, name := range names {
		result = strings.ReplaceAll(result, "$$$"+name, captures[name])
	}
	for _, name := range names {
		result = strings.ReplaceAll(result, "$"+name, captures[name])
	}
	return result
}

// structuralRewriteResult holds rewrite edits for a single file.
type structuralRewriteResult struct {
	File  string        `json:"file"`
	Edits []tsgrep.Edit `json:"edits"`
}

// buildStructuralQuery constructs a full query string from a pattern and optional flags.
func buildStructuralQuery(pattern, langName, whereCl, rewriteTpl string) string {
	trimmed := strings.TrimSpace(pattern)

	// If the pattern already starts with "find", use it as-is (full query form).
	// The user may have embedded where/replace blocks in the pattern itself.
	if strings.HasPrefix(trimmed, "find ") || strings.HasPrefix(trimmed, "find\t") {
		// Append --where and --rewrite flags if they aren't already in the query.
		result := trimmed
		if whereCl != "" && !strings.Contains(trimmed, " where ") && !strings.Contains(trimmed, " where{") {
			result += " where { " + whereCl + " }"
		}
		if rewriteTpl != "" && !strings.Contains(trimmed, " replace ") && !strings.Contains(trimmed, " replace{") {
			result += " replace { " + rewriteTpl + " }"
		}
		return result
	}

	// Build a bare pattern with optional lang prefix.
	var b strings.Builder
	if langName != "" {
		b.WriteString(langName)
		b.WriteString("::")
	}
	b.WriteString(trimmed)

	if whereCl != "" {
		b.WriteString(" where { ")
		b.WriteString(whereCl)
		b.WriteString(" }")
	}
	if rewriteTpl != "" {
		b.WriteString(" replace { ")
		b.WriteString(rewriteTpl)
		b.WriteString(" }")
	}

	return b.String()
}

// byteOffsetToLine converts a byte offset to a 1-based line number.
func byteOffsetToLine(source []byte, offset uint32) int {
	if offset > uint32(len(source)) {
		offset = uint32(len(source))
	}
	return bytes.Count(source[:offset], []byte("\n")) + 1
}

func runGrep(args []string) error {
	cmd := newGrepCmd()
	cmd.SilenceUsage = true
	cmd.SilenceErrors = true
	cmd.SetArgs(args)
	return cmd.Execute()
}
