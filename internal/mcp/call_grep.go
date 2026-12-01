package mcp

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/odvcencio/gotreesitter"
	"github.com/odvcencio/gotreesitter/grammars"
	tsgrep "github.com/odvcencio/gotreesitter/grep"
	"m31labs.dev/canopy/pkg/model"
	"m31labs.dev/canopy/pkg/query"
)

const (
	defaultMCPGrepParseTimeout = 2 * time.Second
	defaultMCPGrepWorkers      = 4
)

func (s *Service) callGrep(args map[string]any) (any, error) {
	selectorRaw := stringArg(args, "selector")
	patternRaw := stringArg(args, "pattern")
	sexpRaw := stringArg(args, "sexp")

	modeCount := 0
	if selectorRaw != "" {
		modeCount++
	}
	if patternRaw != "" {
		modeCount++
	}
	if sexpRaw != "" {
		modeCount++
	}
	if modeCount == 0 {
		return nil, fmt.Errorf("one of selector, pattern, or sexp is required")
	}
	if modeCount > 1 {
		return nil, fmt.Errorf("selector, pattern, and sexp are mutually exclusive")
	}

	target := s.stringArgOrDefault(args, "path", s.defaultRoot)
	cachePath := s.stringArgOrDefault(args, "cache", s.defaultCache)
	includeGenerated := boolArg(args, "include_generated", false)
	generator := stringArg(args, "generator")
	limit := intArg(args, "limit", 1000)

	idx, err := s.loadFilteredIndex(cachePath, target, includeGenerated, generator)
	if err != nil {
		return nil, err
	}

	if selectorRaw != "" {
		return runMCPSelectorGrep(idx, selectorRaw, limit)
	}
	return runMCPStructuralGrep(idx, patternRaw, sexpRaw, stringArg(args, "lang"), stringArg(args, "where"), limit)
}

func runMCPSelectorGrep(idx *model.Index, selectorRaw string, limit int) (any, error) {
	selector, err := query.ParseSelector(selectorRaw)
	if err != nil {
		return nil, err
	}

	type grepMatch struct {
		File      string `json:"file"`
		Kind      string `json:"kind"`
		Name      string `json:"name"`
		Signature string `json:"signature,omitempty"`
		StartLine int    `json:"start_line"`
		EndLine   int    `json:"end_line"`
	}

	matches := make([]grepMatch, 0, idx.SymbolCount())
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

	truncated := false
	if limit > 0 && len(matches) > limit {
		matches = matches[:limit]
		truncated = true
	}

	out := map[string]any{
		"mode":    "selector",
		"matches": matches,
		"count":   len(matches),
	}
	if truncated {
		out["truncated"] = true
	}
	return out, nil
}

type mcpStructuralMatch struct {
	File      string            `json:"file"`
	Language  string            `json:"language"`
	StartLine int               `json:"start_line"`
	EndLine   int               `json:"end_line"`
	Text      string            `json:"text"`
	Captures  map[string]string `json:"captures,omitempty"`
}

type mcpCompiledPattern struct {
	query     *gotreesitter.Query
	lang      *gotreesitter.Language
	capToMeta map[string]string
}

func runMCPStructuralGrep(idx *model.Index, patternRaw, sexpRaw, langArg, whereArg string, limit int) (any, error) {
	isSexp := sexpRaw != ""
	mode := "structural"
	if isSexp {
		mode = "sexp"
	}

	var (
		rawPattern  string
		stmtLang    string
		whereClause = strings.TrimSpace(whereArg)
	)
	if isSexp {
		rawPattern = strings.TrimSpace(sexpRaw)
	} else {
		stmt, err := tsgrep.ParseQuery(strings.TrimSpace(patternRaw))
		if err != nil {
			return nil, fmt.Errorf("structural grep: %w", err)
		}
		if stmt.Lang == "sexp" {
			isSexp = true
			mode = "sexp"
		} else if stmt.Lang != "" {
			stmtLang = stmt.Lang
		}
		rawPattern = stmt.Pattern
		if whereClause == "" && stmt.Where != "" {
			whereClause = stmt.Where
		}
	}

	var whereFilter tsgrep.WhereFilter
	if whereClause != "" {
		wf, err := tsgrep.CompileWhere(whereClause)
		if err != nil {
			return nil, fmt.Errorf("structural grep where: %w", err)
		}
		whereFilter = wf
	}

	filterLang := strings.TrimSpace(langArg)
	if filterLang == "" {
		filterLang = stmtLang
	}
	targetLangName := ""
	if filterLang != "" {
		entry := grammars.DetectLanguageByName(filterLang)
		if entry == nil {
			return nil, fmt.Errorf("unknown language %q", filterLang)
		}
		targetLangName = entry.Name
	}

	entriesByLang := make(map[string]grammars.LangEntry)
	for _, entry := range grammars.AllLanguages() {
		if strings.TrimSpace(entry.Name) == "" || entry.Language == nil {
			continue
		}
		entriesByLang[entry.Name] = entry
	}

	// Compile query ONCE per distinct language present in the filtered index.
	compiledByLang := make(map[string]*mcpCompiledPattern)
	failedLang := make(map[string]string)

	type fileJob struct {
		file     model.FileSummary
		entry    grammars.LangEntry
		compiled *mcpCompiledPattern
	}
	jobs := make([]fileJob, 0, len(idx.Files))
	for _, file := range idx.Files {
		if targetLangName != "" && file.Language != targetLangName {
			continue
		}
		entry, ok := entriesByLang[file.Language]
		if !ok {
			continue
		}
		if _, failed := failedLang[file.Language]; failed {
			continue
		}
		compiled, ok := compiledByLang[file.Language]
		if !ok {
			lang := entry.Language()
			if lang == nil {
				failedLang[file.Language] = "language loader returned nil"
				continue
			}
			var err error
			if isSexp {
				q, qErr := gotreesitter.NewQuery(rawPattern, lang)
				if qErr != nil {
					err = qErr
				} else {
					compiled = &mcpCompiledPattern{query: q, lang: lang}
				}
			} else {
				cp, cpErr := tsgrep.CompilePattern(lang, rawPattern)
				if cpErr != nil {
					err = cpErr
				} else {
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
					compiled = &mcpCompiledPattern{query: cp.Query, lang: lang, capToMeta: capToMeta}
				}
			}
			if err != nil {
				failedLang[file.Language] = err.Error()
				continue
			}
			compiledByLang[file.Language] = compiled
		}
		jobs = append(jobs, fileJob{file: file, entry: entry, compiled: compiled})
	}

	// If the caller explicitly targeted one language and compilation failed, surface the error.
	if targetLangName != "" {
		if msg, failed := failedLang[targetLangName]; failed {
			return nil, fmt.Errorf("compile %s pattern for %s: %s", mode, targetLangName, msg)
		}
	}

	if len(jobs) == 0 {
		return map[string]any{
			"mode":    mode,
			"matches": []mcpStructuralMatch{},
			"count":   0,
		}, nil
	}

	workerCount := min(defaultMCPGrepWorkers, runtime.GOMAXPROCS(0), len(jobs))
	if workerCount < 1 {
		workerCount = 1
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	perFile := make([][]mcpStructuralMatch, len(jobs))
	var matchCount atomic.Int64
	var truncatedFlag atomic.Bool

	jobCh := make(chan int, workerCount*2)
	var wg sync.WaitGroup
	for range workerCount {
		wg.Add(1)
		go func() {
			defer wg.Done()
			parsers := make(map[*gotreesitter.Language]*gotreesitter.Parser)
			timeoutMicros := uint64(defaultMCPGrepParseTimeout / time.Microsecond)

			for i := range jobCh {
				if ctx.Err() != nil {
					continue
				}
				job := jobs[i]
				sourcePath := filepath.Join(idx.Root, filepath.FromSlash(job.file.Path))
				source, readErr := os.ReadFile(sourcePath)
				if readErr != nil {
					continue
				}

				parser, ok := parsers[job.compiled.lang]
				if !ok {
					parser = gotreesitter.NewParser(job.compiled.lang)
					parser.SetTimeoutMicros(timeoutMicros)
					parsers[job.compiled.lang] = parser
				}

				var (
					tree     *gotreesitter.Tree
					parseErr error
				)
				if job.entry.TokenSourceFactory != nil {
					ts := job.entry.TokenSourceFactory(source, job.compiled.lang)
					if ts != nil {
						tree, parseErr = parser.ParseWithTokenSource(source, ts)
					}
				}
				if tree == nil && parseErr == nil {
					tree, parseErr = parser.Parse(source)
				}
				if parseErr != nil || tree == nil {
					continue
				}
				if tree.ParseStoppedEarly() || tree.RootNode() == nil {
					tree.Release()
					continue
				}

				root := tree.RootNode()
				qMatches := job.compiled.query.ExecuteNode(root, job.compiled.lang, source)
				var local []mcpStructuralMatch
				for _, qm := range qMatches {
					res := convertMCPQueryMatch(qm, source, job.compiled.capToMeta)
					if whereFilter != nil && !whereFilter(&res, source, job.compiled.lang) {
						continue
					}
					startLine := mcpByteOffsetToLine(source, res.StartByte)
					endLine := mcpByteOffsetToLine(source, res.EndByte)
					text := ""
					if res.EndByte <= uint32(len(source)) {
						text = compactNodeText(string(source[res.StartByte:res.EndByte]))
					}
					var caps map[string]string
					if len(res.Captures) > 0 {
						caps = make(map[string]string, len(res.Captures))
						for name, c := range res.Captures {
							caps[name] = string(c.Text)
						}
					}
					local = append(local, mcpStructuralMatch{
						File:      job.file.Path,
						Language:  job.file.Language,
						StartLine: startLine,
						EndLine:   endLine,
						Text:      text,
						Captures:  caps,
					})
				}
				tree.Release()
				if len(local) > 0 {
					perFile[i] = local
					if limit > 0 && int(matchCount.Add(int64(len(local)))) >= limit {
						truncatedFlag.Store(true)
						cancel()
					}
				}
			}
		}()
	}

	for i := range jobs {
		if ctx.Err() != nil {
			break
		}
		jobCh <- i
	}
	close(jobCh)
	wg.Wait()

	matches := make([]mcpStructuralMatch, 0, int(matchCount.Load()))
	for _, list := range perFile {
		matches = append(matches, list...)
	}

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

	out := map[string]any{
		"mode":    mode,
		"matches": matches,
		"count":   len(matches),
	}
	if truncated {
		out["truncated"] = true
	}
	return out, nil
}

func convertMCPQueryMatch(qm gotreesitter.QueryMatch, source []byte, capToMeta map[string]string) tsgrep.Result {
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
		if capToMeta != nil {
			if metaName, ok := capToMeta[name]; ok {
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
	return r
}

func mcpByteOffsetToLine(source []byte, offset uint32) int {
	if offset > uint32(len(source)) {
		offset = uint32(len(source))
	}
	return bytes.Count(source[:offset], []byte("\n")) + 1
}
