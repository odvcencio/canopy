package main

import (
	"context"
	"errors"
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
	"github.com/spf13/cobra"

	"m31labs.dev/canopy/pkg/model"
)

const (
	defaultQueryParseTimeout = 2 * time.Second
	defaultQueryWorkers      = 4
)

type queryOpts struct {
	cachePath  string
	noCache    bool
	jsonOutput bool
	countOnly  bool
	limit      int
	lang       string
	captures   []string
}

type queryResult struct {
	results        []queryCaptureMatch
	languageErrors []queryLanguageError
	truncated      bool
}

func executeQuery(cmd *cobra.Command, args []string, opts queryOpts) error {
	queryText := strings.TrimSpace(args[0])
	if queryText == "" {
		return errors.New("query pattern cannot be empty")
	}

	target := "."
	if len(args) == 2 {
		target = args[1]
	}
	idx, err := loadOrBuild(cmd, opts.cachePath, target, opts.noCache)
	if err != nil {
		return err
	}

	langFilter := ""
	if trimmed := strings.TrimSpace(opts.lang); trimmed != "" {
		entry := grammars.DetectLanguageByName(trimmed)
		if entry == nil {
			return fmt.Errorf("unknown language %q", trimmed)
		}
		langFilter = entry.Name
	}

	captureFilter := map[string]bool{}
	for _, name := range opts.captures {
		captureFilter[strings.TrimSpace(name)] = true
	}

	qr := runQueryAcrossFilesWithOptions(idx, queryText, captureFilter, opts.limit, langFilter, defaultQueryParseTimeout)
	return formatQueryOutput(qr, opts)
}

func runQueryAcrossFiles(idx *model.Index, queryText string, captureFilter map[string]bool, limit int) queryResult {
	return runQueryAcrossFilesWithOptions(idx, queryText, captureFilter, limit, "", defaultQueryParseTimeout)
}

func runQueryAcrossFilesWithOptions(
	idx *model.Index,
	queryText string,
	captureFilter map[string]bool,
	limit int,
	langFilter string,
	parseTimeout time.Duration,
) queryResult {
	entriesByLanguage := map[string]grammars.LangEntry{}
	for _, entry := range grammars.AllLanguages() {
		if strings.TrimSpace(entry.Name) == "" || entry.Language == nil {
			continue
		}
		entriesByLanguage[entry.Name] = entry
	}

	// Pre-filter files by language and compile the query ONCE per language so
	// language-specific S-expressions are never compiled against unrelated files.
	queryByLanguage := map[string]*gotreesitter.Query{}
	queryErrorByLanguage := map[string]string{}
	langByName := map[string]*gotreesitter.Language{}

	type queryFileJob struct {
		file  model.FileSummary
		entry grammars.LangEntry
		lang  *gotreesitter.Language
		query *gotreesitter.Query
	}
	jobsSlice := make([]queryFileJob, 0, len(idx.Files))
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
			compiled, compileErr := gotreesitter.NewQuery(queryText, lang)
			if compileErr != nil {
				queryErrorByLanguage[file.Language] = compileErr.Error()
				continue
			}
			queryByLanguage[file.Language] = compiled
			queryForLanguage = compiled
		}
		jobsSlice = append(jobsSlice, queryFileJob{
			file:  file,
			entry: entry,
			lang:  lang,
			query: queryForLanguage,
		})
	}

	fileMatches := make([][]queryCaptureMatch, len(jobsSlice))
	workerCount := min(defaultQueryWorkers, runtime.GOMAXPROCS(0), len(jobsSlice))
	if workerCount < 1 {
		workerCount = 1
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var totalCount atomic.Int64
	var truncatedFlag atomic.Bool

	timeoutMicros := uint64(0)
	if parseTimeout > 0 {
		timeoutMicros = uint64(parseTimeout / time.Microsecond)
		if timeoutMicros == 0 {
			timeoutMicros = 1
		}
	}

	jobCh := make(chan int, workerCount*2)
	var wg sync.WaitGroup
	for range workerCount {
		wg.Add(1)
		go func() {
			defer wg.Done()
			parsers := map[string]*gotreesitter.Parser{}
			for i := range jobCh {
				if ctx.Err() != nil {
					continue
				}
				job := jobsSlice[i]
				sourcePath := filepath.Join(idx.Root, filepath.FromSlash(job.file.Path))
				source, readErr := os.ReadFile(sourcePath)
				if readErr != nil {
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
					fileMatches[i] = local
					if limit > 0 && int(totalCount.Add(int64(len(local)))) >= limit {
						truncatedFlag.Store(true)
						cancel()
					}
				}
			}
		}()
	}

	for i := range jobsSlice {
		if ctx.Err() != nil {
			break
		}
		jobCh <- i
	}
	close(jobCh)
	wg.Wait()

	results := make([]queryCaptureMatch, 0, int(totalCount.Load()))
	for _, fm := range fileMatches {
		results = append(results, fm...)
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

	return queryResult{
		results:        results,
		languageErrors: languageErrors,
		truncated:      truncated,
	}
}

func formatQueryOutput(qr queryResult, opts queryOpts) error {
	if opts.jsonOutput {
		if opts.countOnly {
			return emitJSON(struct {
				Count          int                  `json:"count"`
				Truncated      bool                 `json:"truncated,omitempty"`
				LanguageErrors []queryLanguageError `json:"language_errors,omitempty"`
			}{
				Count:          len(qr.results),
				Truncated:      qr.truncated,
				LanguageErrors: qr.languageErrors,
			})
		}
		if qr.truncated {
			return emitJSON(struct {
				Matches        []queryCaptureMatch  `json:"matches,omitempty"`
				Count          int                  `json:"count"`
				Truncated      bool                 `json:"truncated"`
				LanguageErrors []queryLanguageError `json:"language_errors,omitempty"`
			}{
				Matches:        qr.results,
				Count:          len(qr.results),
				Truncated:      true,
				LanguageErrors: qr.languageErrors,
			})
		}
		return emitJSON(struct {
			Matches        []queryCaptureMatch  `json:"matches,omitempty"`
			Count          int                  `json:"count"`
			LanguageErrors []queryLanguageError `json:"language_errors,omitempty"`
		}{
			Matches:        qr.results,
			Count:          len(qr.results),
			LanguageErrors: qr.languageErrors,
		})
	}

	for _, item := range qr.languageErrors {
		fmt.Fprintf(os.Stderr, "query: skip language=%s err=%s\n", item.Language, item.Error)
	}

	if opts.countOnly {
		fmt.Println(len(qr.results))
		if qr.truncated {
			fmt.Printf("truncated: limit=%d\n", opts.limit)
		}
		return nil
	}

	for _, match := range qr.results {
		fmt.Printf(
			"%s:%d:%d capture=%s type=%s text=%q\n",
			match.File,
			match.StartLine,
			match.StartColumn,
			match.Capture,
			match.NodeType,
			match.Text,
		)
	}
	if qr.truncated {
		fmt.Fprintf(os.Stderr, "warning: results truncated at limit=%d, use --limit 0 for all\n", opts.limit)
	}
	return nil
}

func newQueryCmd() *cobra.Command {
	var opts queryOpts

	cmd := &cobra.Command{
		Use:     "query <pattern> [path]",
		Aliases: []string{"gtsquery"},
		Short:   "Run raw tree-sitter S-expression queries across files",
		Args:    cobra.RangeArgs(1, 2),
		RunE: func(cmd *cobra.Command, args []string) error {
			return executeQuery(cmd, args, opts)
		},
	}

	cmd.Flags().StringVar(&opts.cachePath, "cache", "", "load index from cache instead of parsing")
	cmd.Flags().BoolVar(&opts.noCache, "no-cache", false, "skip auto-discovery of cached index")
	cmd.Flags().BoolVar(&opts.jsonOutput, "json", false, "emit JSON output")
	cmd.Flags().BoolVar(&opts.countOnly, "count", false, "print the number of captures")
	cmd.Flags().IntVar(&opts.limit, "limit", 1000, "maximum number of results (0 for unlimited)")
	cmd.Flags().StringVar(&opts.lang, "lang", "", "restrict query execution to a single language (e.g. go, python, typescript)")
	cmd.Flags().StringArrayVar(&opts.captures, "capture", nil, "capture name filter (repeatable)")
	return cmd
}

func runQuery(args []string) error {
	cmd := newQueryCmd()
	cmd.SilenceUsage = true
	cmd.SilenceErrors = true
	cmd.SetArgs(args)
	return cmd.Execute()
}
