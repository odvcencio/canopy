package mcp

import (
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
	"m31labs.dev/canopy/pkg/model"
)

const (
	defaultMCPQueryParseTimeout = 2 * time.Second
	defaultMCPQueryWorkers      = 4
)

func (s *Service) callQuery(args map[string]any) (any, error) {
	pattern, err := requiredStringArg(args, "pattern")
	if err != nil {
		return nil, err
	}
	captures := stringSliceArg(args, "capture")
	target := s.stringArgOrDefault(args, "path", s.defaultRoot)
	cachePath := s.stringArgOrDefault(args, "cache", s.defaultCache)
	langArg := stringArg(args, "lang")
	limit := intArg(args, "limit", 0)

	langFilter := ""
	if langArg != "" {
		entry := grammars.DetectLanguageByName(langArg)
		if entry == nil {
			return nil, fmt.Errorf("unknown language %q", langArg)
		}
		langFilter = entry.Name
	}

	idx, err := s.loadFilteredIndex(cachePath, target, boolArg(args, "include_generated", false), stringArg(args, "generator"))
	if err != nil {
		return nil, err
	}

	captureFilter := map[string]bool{}
	for _, capture := range captures {
		captureFilter[strings.TrimSpace(capture)] = true
	}

	entriesByLanguage := map[string]grammars.LangEntry{}
	for _, entry := range grammars.AllLanguages() {
		if strings.TrimSpace(entry.Name) == "" || entry.Language == nil {
			continue
		}
		entriesByLanguage[entry.Name] = entry
	}

	queryByLanguage := map[string]*gotreesitter.Query{}
	queryErrorByLanguage := map[string]string{}
	langByName := map[string]*gotreesitter.Language{}

	type queryCaptureMatch struct {
		File        string `json:"file"`
		Language    string `json:"language"`
		Pattern     int    `json:"pattern"`
		Capture     string `json:"capture"`
		NodeType    string `json:"node_type"`
		Text        string `json:"text"`
		StartLine   int    `json:"start_line"`
		EndLine     int    `json:"end_line"`
		StartColumn int    `json:"start_column"`
		EndColumn   int    `json:"end_column"`
	}
	type queryLanguageError struct {
		Language string `json:"language"`
		Error    string `json:"error"`
	}

	type fileJob struct {
		file  model.FileSummary
		entry grammars.LangEntry
		lang  *gotreesitter.Language
		query *gotreesitter.Query
	}
	jobs := make([]fileJob, 0, len(idx.Files))
	for _, file := range idx.Files {
		if langFilter != "" && file.Language != langFilter {
			continue
		}
		entry, ok := entriesByLanguage[file.Language]
		if !ok {
			continue
		}
		if _, failed := queryErrorByLanguage[file.Language]; failed {
			continue
		}

		lang, ok := langByName[file.Language]
		if !ok {
			lang = entry.Language()
			if lang == nil {
				queryErrorByLanguage[file.Language] = "language loader returned nil"
				continue
			}
			langByName[file.Language] = lang
		}

		queryForLanguage, ok := queryByLanguage[file.Language]
		if !ok {
			compiled, compileErr := gotreesitter.NewQuery(pattern, lang)
			if compileErr != nil {
				queryErrorByLanguage[file.Language] = compileErr.Error()
				continue
			}
			queryByLanguage[file.Language] = compiled
			queryForLanguage = compiled
		}
		jobs = append(jobs, fileJob{file: file, entry: entry, lang: lang, query: queryForLanguage})
	}

	perFile := make([][]queryCaptureMatch, len(jobs))
	perFileErr := make([]error, len(jobs))
	workerCount := min(defaultMCPQueryWorkers, runtime.GOMAXPROCS(0), len(jobs))
	if workerCount < 1 {
		workerCount = 1
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var totalCount atomic.Int64
	var truncatedFlag atomic.Bool

	jobCh := make(chan int, workerCount*2)
	var wg sync.WaitGroup
	for range workerCount {
		wg.Add(1)
		go func() {
			defer wg.Done()
			parsers := map[string]*gotreesitter.Parser{}
			timeoutMicros := uint64(defaultMCPQueryParseTimeout / time.Microsecond)
			for i := range jobCh {
				if ctx.Err() != nil {
					continue
				}
				job := jobs[i]
				sourcePath := filepath.Join(idx.Root, filepath.FromSlash(job.file.Path))
				source, readErr := os.ReadFile(sourcePath)
				if readErr != nil {
					perFileErr[i] = readErr
					continue
				}

				parser, ok := parsers[job.file.Language]
				if !ok {
					parser = gotreesitter.NewParser(job.lang)
					parser.SetTimeoutMicros(timeoutMicros)
					parsers[job.file.Language] = parser
				}

				var tree *gotreesitter.Tree
				var parseErr error
				if job.entry.TokenSourceFactory != nil {
					tokenSource := job.entry.TokenSourceFactory(source, job.lang)
					if tokenSource != nil {
						tree, parseErr = parser.ParseWithTokenSource(source, tokenSource)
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

				matches := job.query.Execute(tree)
				local := make([]queryCaptureMatch, 0, len(matches))
				for _, match := range matches {
					for _, capture := range match.Captures {
						if len(captureFilter) > 0 && !captureFilter[capture.Name] {
							continue
						}
						node := capture.Node
						if node == nil {
							continue
						}
						startLine := int(node.StartPoint().Row) + 1
						endLine := int(node.EndPoint().Row) + 1
						if endLine < startLine {
							endLine = startLine
						}
						startColumn := int(node.StartPoint().Column) + 1
						endColumn := int(node.EndPoint().Column) + 1
						if endColumn < startColumn {
							endColumn = startColumn
						}
						local = append(local, queryCaptureMatch{
							File:        job.file.Path,
							Language:    job.file.Language,
							Pattern:     match.PatternIndex,
							Capture:     capture.Name,
							NodeType:    node.Type(job.lang),
							Text:        compactNodeText(node.Text(source)),
							StartLine:   startLine,
							EndLine:     endLine,
							StartColumn: startColumn,
							EndColumn:   endColumn,
						})
					}
				}
				tree.Release()
				if len(local) > 0 {
					perFile[i] = local
					if limit > 0 && int(totalCount.Add(int64(len(local)))) >= limit {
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

	for _, e := range perFileErr {
		if e != nil {
			return nil, e
		}
	}

	results := make([]queryCaptureMatch, 0, int(totalCount.Load()))
	for _, list := range perFile {
		results = append(results, list...)
	}

	sort.Slice(results, func(i, j int) bool {
		if results[i].File == results[j].File {
			if results[i].StartLine == results[j].StartLine {
				if results[i].StartColumn == results[j].StartColumn {
					return results[i].Capture < results[j].Capture
				}
				return results[i].StartColumn < results[j].StartColumn
			}
			return results[i].StartLine < results[j].StartLine
		}
		return results[i].File < results[j].File
	})

	truncated := truncatedFlag.Load()
	if limit > 0 && len(results) > limit {
		results = results[:limit]
		truncated = true
	}

	languageErrors := make([]queryLanguageError, 0, len(queryErrorByLanguage))
	for language, value := range queryErrorByLanguage {
		languageErrors = append(languageErrors, queryLanguageError{
			Language: language,
			Error:    value,
		})
	}
	sort.Slice(languageErrors, func(i, j int) bool {
		return languageErrors[i].Language < languageErrors[j].Language
	})

	out := map[string]any{
		"matches":         results,
		"count":           len(results),
		"language_errors": languageErrors,
	}
	if truncated {
		out["truncated"] = true
	}
	return out, nil
}
