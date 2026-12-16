// Package hotspot detects code hotspots by combining VCS churn, complexity, and call graph centrality.
package hotspot

import (
	"bufio"
	"bytes"
	"fmt"
	"math"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"m31labs.dev/canopy/pkg/complexity"
	"m31labs.dev/canopy/pkg/model"
	"m31labs.dev/canopy/pkg/xref"
)

// FunctionHotspot holds the three-dimensional hotspot score for a function.
type FunctionHotspot struct {
	File          string  `json:"file"`
	Name          string  `json:"name"`
	Kind          string  `json:"kind"`
	StartLine     int     `json:"start_line"`
	EndLine       int     `json:"end_line"`
	Churn         float64 `json:"churn"`                    // percentile-ranked 0-1
	Complexity    float64 `json:"complexity"`               // percentile-ranked 0-1
	Centrality    float64 `json:"centrality"`               // percentile-ranked 0-1
	Score         float64 `json:"score"`                    // geometric mean
	Commits       int     `json:"commits"`                  // raw commit count
	Authors       int     `json:"authors"`                  // raw author count
	Cyclomatic    int     `json:"cyclomatic"`               // raw cyclomatic
	FanIn         int     `json:"fan_in"`                   // raw incoming calls
	SemanticDrift float64 `json:"semantic_drift,omitempty"` // maximum reported Graft chunk drift
}

// Report contains the full hotspot analysis result.
type Report struct {
	Functions []FunctionHotspot `json:"functions"`
	Count     int               `json:"count"`
}

// Options controls hotspot analysis.
type Options struct {
	Root  string // repository root for churn data
	Since string // history window (e.g. "90d", "6m", "1y")
	Top   int    // limit to top N results
}

// FileChurn holds raw VCS churn counts.
type FileChurn struct {
	Commits int
	Authors int
}

// Analyze computes hotspot scores for functions in the index.
func Analyze(idx *model.Index, opts Options) (*Report, error) {
	if idx == nil {
		return &Report{}, nil
	}

	root := opts.Root
	if root == "" {
		root = idx.Root
	}

	// Get complexity metrics.
	compReport, err := complexity.Analyze(idx, root, complexity.Options{})
	if err != nil {
		return nil, fmt.Errorf("complexity analysis: %w", err)
	}

	// Build xref graph for centrality and enrich complexity.
	graph, err := xref.Build(idx)
	if err != nil {
		return nil, fmt.Errorf("xref build: %w", err)
	}
	complexity.EnrichWithXref(compReport, graph)

	graft, graftErr := readGraftHistory(root, opts.Since)
	var gitChurn map[string]FileChurn
	var nameCounts map[graftLocation]int
	if graftErr == nil && graft != nil {
		nameCounts = make(map[graftLocation]int, len(compReport.Functions))
		for _, fn := range compReport.Functions {
			nameCounts[graftLocation{file: fn.File, name: fn.Name}]++
		}
	} else if raw, err := GitChurn(root, opts.Since); err == nil {
		gitChurn = normalizeChurnMap(raw, root, resolveGitRoot(root))
	} else if ResolveGitRoot(root) != "" {
		// A Git repository is present but `git log` failed: surface the
		// error instead of silently reporting zero churn. A missing
		// repository (no Git root) legitimately yields zero churn.
		return nil, fmt.Errorf("git churn: %w", err)
	}

	// Build hotspot entries from complexity data.
	hotspots := make([]FunctionHotspot, 0, len(compReport.Functions))
	for _, fn := range compReport.Functions {
		fileChurn := gitChurn[fn.File]
		var drift float64
		if graft != nil {
			name := fn.Name
			if nameCounts[graftLocation{file: fn.File, name: name}] > 1 {
				name = ""
			}
			fileChurn, drift = graft.function(fn.File, name)
		}
		hotspots = append(hotspots, FunctionHotspot{
			File:          fn.File,
			Name:          fn.Name,
			Kind:          fn.Kind,
			StartLine:     fn.StartLine,
			EndLine:       fn.EndLine,
			Commits:       fileChurn.Commits,
			Authors:       fileChurn.Authors,
			Cyclomatic:    fn.Cyclomatic,
			FanIn:         fn.FanIn,
			SemanticDrift: drift,
		})
	}

	if len(hotspots) == 0 {
		return &Report{}, nil
	}

	// Percentile-rank each dimension.
	rankChurn(hotspots)
	rankComplexity(hotspots)
	rankCentrality(hotspots)

	// Compute composite score.
	for i := range hotspots {
		h := &hotspots[i]
		h.Score = geometricMean(h.Churn, h.Complexity, h.Centrality)
	}

	// Sort descending by score.
	sort.SliceStable(hotspots, func(i, j int) bool {
		if hotspots[i].Score != hotspots[j].Score {
			return hotspots[i].Score > hotspots[j].Score
		}
		if hotspots[i].File != hotspots[j].File {
			return hotspots[i].File < hotspots[j].File
		}
		return hotspots[i].StartLine < hotspots[j].StartLine
	})

	if opts.Top > 0 && opts.Top < len(hotspots) {
		hotspots = hotspots[:opts.Top]
	}

	return &Report{
		Functions: hotspots,
		Count:     len(hotspots),
	}, nil
}

// NormalizeChurnMap converts git-root-relative churn keys (as returned by
// GitChurn) to scan-root-relative keys for the given scan root. It resolves
// the Git root itself; callers in other packages (e.g. risk) should use this
// rather than reimplementing the scan-prefix trimming.
func NormalizeChurnMap(raw map[string]FileChurn, scanRoot string) map[string]FileChurn {
	return normalizeChurnMap(raw, scanRoot, resolveGitRoot(scanRoot))
}

// ResolveGitRoot finds the git repository root from a given path, or "" if
// the path is not inside a Git repository.
func ResolveGitRoot(path string) string {
	return resolveGitRoot(path)
}

func normalizeChurnMap(raw map[string]FileChurn, scanRoot string, gitRoot string) map[string]FileChurn {
	if len(raw) == 0 {
		return map[string]FileChurn{}
	}

	absScanRoot := scanRoot
	if abs, err := filepath.Abs(scanRoot); err == nil {
		absScanRoot = abs
	}
	// Resolve symlinks (e.g. macOS /tmp -> /private/tmp) on both sides so the
	// filepath.Rel below compares like with like. Best effort: keep the
	// original path when resolution fails.
	absScanRoot = evalSymlinksBestEffort(absScanRoot)
	if gitRoot != "" {
		gitRoot = evalSymlinksBestEffort(gitRoot)
	}

	scanPrefix := ""
	if gitRoot != "" {
		if rel, err := filepath.Rel(gitRoot, absScanRoot); err == nil && rel != "." && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			scanPrefix = filepath.ToSlash(filepath.Clean(rel))
		}
	}

	absScanRoot = filepath.ToSlash(filepath.Clean(absScanRoot))
	out := make(map[string]FileChurn, len(raw))
	// Iterate in sorted order so that any keys colliding after trimming are
	// merged deterministically instead of depending on map iteration order.
	paths := make([]string, 0, len(raw))
	for path := range raw {
		paths = append(paths, path)
	}
	sort.Strings(paths)
	for _, path := range paths {
		churn := raw[path]
		key := filepath.ToSlash(filepath.Clean(path))
		key = trimChurnPrefix(key, scanPrefix)
		key = trimChurnPrefix(key, absScanRoot)
		key = strings.TrimPrefix(key, "./")
		if existing, ok := out[key]; ok {
			churn.Commits += existing.Commits
			if existing.Authors > churn.Authors {
				churn.Authors = existing.Authors
			}
		}
		out[key] = churn
	}
	return out
}

// evalSymlinksBestEffort returns the symlink-resolved path, or p unchanged if
// resolution fails (e.g. the path does not exist).
func evalSymlinksBestEffort(p string) string {
	if resolved, err := filepath.EvalSymlinks(p); err == nil {
		return resolved
	}
	return p
}

func trimChurnPrefix(path string, prefix string) string {
	prefix = strings.TrimSpace(prefix)
	if prefix == "" {
		return path
	}
	prefix = filepath.ToSlash(filepath.Clean(prefix))
	switch {
	case path == prefix:
		return "."
	case strings.HasPrefix(path, prefix+"/"):
		return strings.TrimPrefix(path, prefix+"/")
	default:
		return path
	}
}

// GitChurn parses git log output to compute per-file churn metrics.
// maxGitLogLineBytes bounds a single `git log` line when streaming numstat
// output. The bufio.Scanner default (64 KiB) silently truncates repositories
// with very long paths or author lines; 1 MiB accommodates those while still
// bounding memory per line.
const maxGitLogLineBytes = 1024 * 1024

// GitChurn parses git log output to compute per-file churn metrics.
func GitChurn(root, since string) (map[string]FileChurn, error) {
	if root == "" {
		root = "."
	}

	// Resolve the actual git repo root — the scan path may be a subdirectory.
	gitRoot := resolveGitRoot(root)
	if gitRoot == "" {
		gitRoot = root
	}

	args := []string{"-C", gitRoot, "log", "--numstat", "--format=%aN"}
	if since != "" {
		args = append(args, "--since="+normalizeSince(since))
	}
	// Scope to the scan path within the repo.
	args = append(args, "--", root)

	cmd := exec.Command("git", args...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, fmt.Errorf("git log: %w", err)
	}
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("git log: %w", err)
	}

	scanner := bufio.NewScanner(stdout)
	scanner.Buffer(make([]byte, 0, 64*1024), maxGitLogLineBytes)
	result, scanErr := parseGitLog(scanner)
	waitErr := cmd.Wait()
	if scanErr != nil {
		return nil, fmt.Errorf("git log: %w", scanErr)
	}
	if waitErr != nil {
		if msg := strings.TrimSpace(stderr.String()); msg != "" {
			return nil, fmt.Errorf("git log: %w: %s", waitErr, msg)
		}
		return nil, fmt.Errorf("git log: %w", waitErr)
	}

	return result, nil
}

// resolveGitRoot finds the git repository root from a given path.
func resolveGitRoot(path string) string {
	cmd := exec.Command("git", "-C", path, "rev-parse", "--show-toplevel")
	out, err := cmd.Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

// ParseGitLog extracts per-file commit counts and author counts from git log --numstat output.
// ParseGitLog extracts per-file commit counts and author counts from git log --numstat output.
func ParseGitLog(output string) map[string]FileChurn {
	scanner := bufio.NewScanner(strings.NewReader(output))
	scanner.Buffer(make([]byte, 0, 64*1024), maxGitLogLineBytes)
	result, _ := parseGitLog(scanner)
	if result == nil {
		return map[string]FileChurn{}
	}
	return result
}

// parseGitLog consumes numstat lines from scanner and returns per-file churn
// plus any scanner error (e.g. a line exceeding maxGitLogLineBytes). The
// partially accumulated result is returned alongside the error so callers
// that cannot surface errors (ParseGitLog) still get the rows seen so far,
// while GitChurn can fail closed on scanErr.
func parseGitLog(scanner *bufio.Scanner) (map[string]FileChurn, error) {
	result := map[string]FileChurn{}
	fileAuthors := map[string]map[string]bool{}

	var currentAuthor string
	// Track which files we've already counted for the current commit.
	commitFiles := map[string]bool{}

	for scanner.Scan() {
		line := scanner.Text()

		// Empty line separates commits.
		if line == "" {
			commitFiles = map[string]bool{}
			continue
		}

		// Lines starting with a digit are numstat lines: added\tremoved\tfile
		if len(line) > 0 && (line[0] >= '0' && line[0] <= '9' || line[0] == '-') {
			parts := strings.SplitN(line, "\t", 3)
			if len(parts) < 3 {
				continue
			}
			file := normalizeRenamePath(parts[2])
			if file == "" {
				continue
			}

			if !commitFiles[file] {
				commitFiles[file] = true
				churn := result[file]
				churn.Commits++
				result[file] = churn

				if currentAuthor != "" {
					if fileAuthors[file] == nil {
						fileAuthors[file] = map[string]bool{}
					}
					fileAuthors[file][currentAuthor] = true
				}
			}
		} else {
			// Author name line.
			currentAuthor = strings.TrimSpace(line)
		}
	}

	for file, authors := range fileAuthors {
		churn := result[file]
		churn.Authors = len(authors)
		result[file] = churn
	}

	if err := scanner.Err(); err != nil {
		return result, err
	}
	return result, nil
}

// normalizeRenamePath converts a `git log --numstat` rename path to the new
// (post-rename) path. Git emits either the plain form "old => new" or the
// compact brace form "{old => new}/file" / "dir/{old => new}.ext" where the
// braces expand a common prefix/suffix around the rename.
func normalizeRenamePath(file string) string {
	file = strings.TrimSpace(file)
	arrow, open, closeIdx := findRenameArrow(file)
	if arrow < 0 {
		return unquoteGitPath(file)
	}
	if open >= 0 && closeIdx >= 0 {
		result := file[:open] + file[arrow+4:closeIdx] + file[closeIdx+1:]
		for strings.Contains(result, "//") {
			result = strings.ReplaceAll(result, "//", "/")
		}
		return unquoteGitPath(result)
	}
	// Plain "old => new": churn belongs to the new path.
	return strings.TrimSpace(unquoteGitPath(file[arrow+4:]))
}

// findRenameArrow locates the " => " separator outside any C-quoted segment,
// along with the enclosing "{" (last before the arrow) and "}" (first after
// it) when the brace form is used. Missing positions are -1.
func findRenameArrow(s string) (arrow, open, closeIdx int) {
	arrow, open, closeIdx = -1, -1, -1
	inQuote := false
	for i := 0; i < len(s); i++ {
		c := s[i]
		if inQuote {
			if c == '\\' {
				i++
			} else if c == '"' {
				inQuote = false
			}
			continue
		}
		switch {
		case c == '"':
			inQuote = true
		case c == '{' && arrow < 0:
			open = i
		case c == '}' && arrow >= 0 && closeIdx < 0:
			closeIdx = i
		case arrow < 0 && strings.HasPrefix(s[i:], " => "):
			arrow = i
			i += 3
		}
	}
	return arrow, open, closeIdx
}

// unquoteGitPath decodes Git's core.quotePath C-style quoting. Quoted segments
// ("...") are decoded, handling \" \\ \a \b \f \n \r \t \v and \ooo octal
// byte escapes; unquoted text is copied verbatim, so plain paths are unchanged.
func unquoteGitPath(s string) string {
	if !strings.Contains(s, `"`) {
		return s
	}
	var b strings.Builder
	for i := 0; i < len(s); {
		if s[i] != '"' {
			b.WriteByte(s[i])
			i++
			continue
		}
		end := closingQuote(s, i)
		if end < 0 {
			b.WriteString(s[i:])
			break
		}
		b.WriteString(decodeCQuoted(s[i+1 : end]))
		i = end + 1
	}
	return b.String()
}

// closingQuote returns the index of the unescaped quote closing the segment
// opened at start, or -1 if none exists.
func closingQuote(s string, start int) int {
	for j := start + 1; j < len(s); j++ {
		if s[j] == '\\' {
			j++
			continue
		}
		if s[j] == '"' {
			return j
		}
	}
	return -1
}

// decodeCQuoted decodes the body of a C-quoted Git path (without the quotes).
func decodeCQuoted(body string) string {
	var b strings.Builder
	for i := 0; i < len(body); i++ {
		c := body[i]
		if c != '\\' || i+1 >= len(body) {
			b.WriteByte(c)
			continue
		}
		i++
		n := body[i]
		if n >= '0' && n <= '7' && i+2 < len(body) && isOctal(body[i+1]) && isOctal(body[i+2]) {
			v := (int(n-'0') << 6) | (int(body[i+1]-'0') << 3) | int(body[i+2]-'0')
			b.WriteByte(byte(v))
			i += 2
			continue
		}
		switch n {
		case 'a':
			b.WriteByte('\a')
		case 'b':
			b.WriteByte('\b')
		case 'f':
			b.WriteByte('\f')
		case 'n':
			b.WriteByte('\n')
		case 'r':
			b.WriteByte('\r')
		case 't':
			b.WriteByte('\t')
		case 'v':
			b.WriteByte('\v')
		case '"', '\\':
			b.WriteByte(n)
		default:
			b.WriteByte('\\')
			b.WriteByte(n)
		}
	}
	return b.String()
}

func isOctal(c byte) bool {
	return c >= '0' && c <= '7'
}

// normalizeSince converts shorthand like "90d" to git-compatible "--since" values.
func normalizeSince(since string) string {
	since = strings.TrimSpace(since)
	if since == "" {
		return "6 months ago"
	}

	// Already a full date or phrase.
	if strings.Contains(since, " ") || strings.Contains(since, "-") {
		return since
	}

	// Parse NNunit shorthand.
	n := len(since)
	if n < 2 {
		return since
	}
	unit := since[n-1:]
	numStr := since[:n-1]
	num, err := strconv.Atoi(numStr)
	if err != nil {
		return since
	}

	switch strings.ToLower(unit) {
	case "d":
		return fmt.Sprintf("%d days ago", num)
	case "w":
		return fmt.Sprintf("%d weeks ago", num)
	case "m":
		return fmt.Sprintf("%d months ago", num)
	case "y":
		return fmt.Sprintf("%d years ago", num)
	default:
		return since
	}
}

// geometricMean computes the geometric mean of three values.
// Uses a small epsilon to avoid zeroing out the score when one dimension is 0.
func geometricMean(a, b, c float64) float64 {
	const epsilon = 0.01
	a = math.Max(a, epsilon)
	b = math.Max(b, epsilon)
	c = math.Max(c, epsilon)
	return math.Pow(a*b*c, 1.0/3.0)
}

// rankChurn assigns percentile ranks (0-1) based on commits + authors.
func rankChurn(hotspots []FunctionHotspot) {
	values := make([]float64, len(hotspots))
	for i, h := range hotspots {
		values[i] = float64(h.Commits) + float64(h.Authors)*0.5
	}
	ranks := percentileRank(values)
	for i := range hotspots {
		hotspots[i].Churn = ranks[i]
	}
}

// rankComplexity assigns percentile ranks based on cyclomatic complexity.
func rankComplexity(hotspots []FunctionHotspot) {
	values := make([]float64, len(hotspots))
	for i, h := range hotspots {
		values[i] = float64(h.Cyclomatic)
	}
	ranks := percentileRank(values)
	for i := range hotspots {
		hotspots[i].Complexity = ranks[i]
	}
}

// rankCentrality assigns percentile ranks based on fan-in count.
func rankCentrality(hotspots []FunctionHotspot) {
	values := make([]float64, len(hotspots))
	for i, h := range hotspots {
		values[i] = float64(h.FanIn)
	}
	ranks := percentileRank(values)
	for i := range hotspots {
		hotspots[i].Centrality = ranks[i]
	}
}

// percentileRank converts raw values to percentile ranks (0-1).
// Uses the "percentage of values less than or equal" method.
// percentileRank converts raw values to percentile ranks (0-1).
// Tied values share the average (mid) rank of the positions they occupy, so
// every member of a tie group receives the same rank and a tie group at the
// maximum still ranks below 1 only by its averaged span. Distinct values
// keep the endpoints 0 (minimum) and 1 (maximum) as before.
func percentileRank(values []float64) []float64 {
	n := len(values)
	if n == 0 {
		return nil
	}
	if n == 1 {
		return []float64{1.0}
	}

	// Sort a copy to get rank positions.
	sorted := make([]float64, n)
	copy(sorted, values)
	sort.Float64s(sorted)

	ranks := make([]float64, n)
	for i, v := range values {
		lo := sort.SearchFloat64s(sorted, v)
		hi := sort.Search(len(sorted), func(j int) bool { return sorted[j] > v }) - 1
		if hi < lo {
			hi = lo
		}
		ranks[i] = (float64(lo) + float64(hi)) / 2 / float64(n-1)
	}
	return ranks
}
