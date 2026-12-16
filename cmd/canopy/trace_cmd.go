package main

import (
	"fmt"
	"strings"

	"github.com/spf13/cobra"

	"m31labs.dev/canopy/pkg/xref"
)

type traceHop struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	File      string `json:"file"`
	StartLine int    `json:"start_line"`
	EndLine   int    `json:"end_line"`
	Signature string `json:"signature,omitempty"`
}

type traceResult struct {
	From     string     `json:"from"`
	To       string     `json:"to"`
	MaxDepth int        `json:"max_depth"`
	Found    bool       `json:"found"`
	Hops     int        `json:"hops"`
	Path     []traceHop `json:"path"`
}

func newTraceCmd() *cobra.Command {
	var (
		cachePath  string
		noCache    bool
		jsonOutput bool
		format     string
		maxDepth   int
		pathFlag   string
	)

	cmd := &cobra.Command{
		Use:   "trace <from> <to> [path]",
		Short: "Find shortest call path between two symbols",
		Args:  cobra.RangeArgs(2, 3),
		RunE: func(cmd *cobra.Command, args []string) error {
			fromName := strings.TrimSpace(args[0])
			toName := strings.TrimSpace(args[1])
			target := "."
			if len(args) == 3 {
				target = args[2]
			} else if strings.TrimSpace(pathFlag) != "" {
				target = pathFlag
			}
			if maxDepth < 1 {
				return fmt.Errorf("--max-depth must be >= 1, got %d", maxDepth)
			}

			outFormat := strings.ToLower(strings.TrimSpace(format))
			if jsonOutput {
				outFormat = "json"
			}
			switch outFormat {
			case "", "text", "json", "mermaid":
			default:
				return fmt.Errorf("unsupported --format %q (expected text, json, or mermaid)", format)
			}
			if outFormat == "" {
				outFormat = "text"
			}

			idx, err := loadOrBuild(cmd, cachePath, target, noCache)
			if err != nil {
				return err
			}
			idx = applyGeneratedFilter(cmd, idx)

			graph, err := xref.Build(idx)
			if err != nil {
				return err
			}

			result, err := findShortestCallPath(&graph, fromName, toName, maxDepth)
			if err != nil {
				return err
			}

			switch outFormat {
			case "json":
				return emitJSON(result)
			case "mermaid":
				fmt.Print(formatTraceMermaid(result))
				return nil
			default:
				if !result.Found {
					fmt.Printf("trace: no path from %q to %q within depth %d\n", fromName, toName, maxDepth)
					return nil
				}
				fmt.Printf("trace: %s -> %s (%d hops)\n", fromName, toName, result.Hops)
				for i, hop := range result.Path {
					fmt.Printf("  %d. %s (%s:%d)\n", i+1, hop.Name, hop.File, hop.StartLine)
				}
				return nil
			}
		},
	}

	cmd.Flags().StringVar(&cachePath, "cache", "", "load index from cache instead of parsing")
	cmd.Flags().BoolVar(&noCache, "no-cache", false, "skip auto-discovery of cached index")
	cmd.Flags().BoolVar(&jsonOutput, "json", false, "emit JSON output")
	cmd.Flags().StringVar(&format, "format", "text", "output format: text, json, mermaid")
	cmd.Flags().IntVar(&maxDepth, "max-depth", 6, "maximum hop depth to search")
	cmd.Flags().StringVar(&pathFlag, "path", "", "target repository path (defaults to positional path or .)")
	return cmd
}

func findShortestCallPath(graph *xref.Graph, fromName, toName string, maxDepth int) (traceResult, error) {
	result := traceResult{
		From:     fromName,
		To:       toName,
		MaxDepth: maxDepth,
		Path:     []traceHop{},
	}
	starts, err := graph.FindDefinitions(fromName, false)
	if err != nil {
		return result, err
	}
	targets, err := graph.FindDefinitions(toName, false)
	if err != nil {
		return result, err
	}
	if len(starts) == 0 || len(targets) == 0 {
		return result, nil
	}
	targetSet := make(map[string]bool, len(targets))
	for _, t := range targets {
		targetSet[t.ID] = true
	}

	type nodeState struct {
		def   xref.Definition
		depth int
		prev  string
	}
	parent := make(map[string]nodeState)
	queue := make([]string, 0, len(starts))
	for _, st := range starts {
		if _, seen := parent[st.ID]; !seen {
			parent[st.ID] = nodeState{def: st, depth: 0}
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
		return result, nil
	}

	var hops []traceHop
	for cur := matchedID; cur != ""; {
		st := parent[cur]
		hops = append(hops, traceHop{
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
	result.Found = true
	result.Hops = len(hops) - 1
	result.Path = hops
	return result, nil
}

func formatTraceMermaid(res traceResult) string {
	var b strings.Builder
	b.WriteString("flowchart LR\n")
	if !res.Found || len(res.Path) == 0 {
		b.WriteString(fmt.Sprintf("  empty[\"No path from %s to %s\"]\n", res.From, res.To))
		return b.String()
	}
	for i, hop := range res.Path {
		label := fmt.Sprintf("%s (%s:%d)", hop.Name, hop.File, hop.StartLine)
		label = strings.ReplaceAll(label, "\"", "'")
		b.WriteString(fmt.Sprintf("  n%d[\"%s\"]\n", i, label))
	}
	for i := 0; i+1 < len(res.Path); i++ {
		b.WriteString(fmt.Sprintf("  n%d --> n%d\n", i, i+1))
	}
	return b.String()
}
