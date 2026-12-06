package main

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"

	"github.com/spf13/cobra"

	"m31labs.dev/canopy/pkg/vectorindex"
)

func newSemanticCmd() *cobra.Command {
	var root, cache, saved, save, embeddingURL, embeddingModel string
	var noCache, jsonOutput, hybrid bool
	opts := vectorindex.SearchOptions{}
	cmd := &cobra.Command{
		Use:   "semantic <query>",
		Short: "Rank symbols and code chunks by similarity to a query",
		Args:  cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			query := strings.TrimSpace(strings.Join(args, " "))
			if query == "" {
				return fmt.Errorf("semantic query is required")
			}
			if opts.Top <= 0 {
				return fmt.Errorf("--top must be positive")
			}
			if embeddingURL != "" || embeddingModel != "" {
				embedder, err := vectorindex.NewHTTPEmbedder(embeddingURL, embeddingModel, os.Getenv("CANOPY_EMBEDDING_API_KEY"))
				if err != nil {
					return err
				}
				opts.Embedder = embedder
			}
			var semantic *vectorindex.Index
			if saved != "" {
				var err error
				semantic, err = vectorindex.Open(saved)
				if err != nil {
					return fmt.Errorf("open semantic index: %w", err)
				}
			} else {
				idx, err := loadOrBuild(cmd, cache, root, noCache)
				if err != nil {
					return err
				}
				sourceRoot := idx.Root
				if cache != "" && cmd.Flags().Changed("root") {
					sourceRoot = root
				}
				semantic, err = vectorindex.LoadOrBuild(applyGeneratedFilter(cmd, idx), sourceRoot, save, vectorindex.BuildOptions{
					Context: cmd.Context(), Embedder: opts.Embedder,
				})
				if err != nil {
					return err
				}
			}

			var hits []vectorindex.SearchHit
			var err error
			if hybrid {
				hits, err = semantic.HybridSearch(cmd.Context(), query, vectorindex.HybridSearchOptions(opts))
			} else {
				hits, err = semantic.Search(cmd.Context(), query, opts)
			}
			if err != nil {
				return err
			}
			out := cmd.OutOrStdout()
			if jsonOutput {
				encoder := json.NewEncoder(out)
				encoder.SetIndent("", "  ")
				return encoder.Encode(struct {
					Hits  []vectorindex.SearchHit `json:"hits"`
					Count int                     `json:"count"`
				}{Hits: hits, Count: len(hits)})
			}
			for _, hit := range hits {
				if _, err := fmt.Fprintf(out, "%s:%d %.4f %s %s\n", hit.File, hit.StartLine, hit.Score, hit.Kind, symbolLabel(hit.Name, hit.Signature)); err != nil {
					return err
				}
			}
			return nil
		},
	}
	flags := cmd.Flags()
	flags.StringVar(&root, "root", ".", "path to index")
	flags.StringVar(&cache, "cache", "", "load a structural index from cache instead of parsing")
	flags.BoolVar(&noCache, "no-cache", false, "skip auto-discovery of the structural index cache")
	flags.StringVar(&saved, "vector-index", "", "search a saved CTQV index")
	flags.StringVar(&save, "save-vector-index", "", "save the built CTQV index to this file")
	flags.IntVar(&opts.Top, "top", vectorindex.DefaultTop, "maximum number of results")
	flags.StringVar(&opts.Language, "lang", "", "filter by file language")
	flags.StringVar(&opts.Path, "path", "", "filter by workspace-relative file or directory")
	flags.StringVar(&opts.Kind, "kind", "", "filter by symbol or chunk kind")
	flags.BoolVar(&opts.FastScan, "fastscan", false, "use FastScan scores without Matryoshka refinement")
	flags.BoolVar(&hybrid, "hybrid", true, "combine semantic and BM25 ranks with an exact identifier boost")
	flags.BoolVar(&jsonOutput, "json", false, "emit JSON output")
	flags.StringVar(&embeddingURL, "embedding-url", "", "send embedding inputs to this provider URL")
	flags.StringVar(&embeddingModel, "embedding-model", "", "provider model for 384-dimensional embeddings")
	cmd.MarkFlagsRequiredTogether("embedding-url", "embedding-model")
	cmd.MarkFlagsMutuallyExclusive("vector-index", "save-vector-index")
	return cmd
}
