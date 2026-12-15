package contextbundle

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"m31labs.dev/canopy/pkg/model"
)

// This file turns already-indexed Canopy structure into projection bytes
// without reparsing source (decision #4). map/signature/skeleton content
// comes entirely from model.Symbol fields already captured at index time;
// only body/full/head_tail read source bytes, and they do so by the indexed
// line span rather than by invoking a parser (spec 9.2).

// sourceCache is a per-bundle-build cache of source bytes/lines keyed by
// normalized relative path. A single cache is threaded through doc-comment
// population, semantic scoring, unchanged-receipt hashing, and variant
// construction (each entry point creates one when the caller does not
// supply one), so a file is read from disk once per build instead of once
// per candidate/variant that touches it. Reads attempted for a missing
// file are cached as errors so repeated probes do not re-hit the disk.
// reads counts actual disk reads performed through this cache (cache hits
// and nil-cache fallbacks are not counted); tests use it to prove reuse.
type sourceCache struct {
	root  string
	files map[string]sourceCacheEntry
	reads int
}

type sourceCacheEntry struct {
	data  []byte
	lines []string
	err   error
}

func newSourceCache(root string) *sourceCache {
	return &sourceCache{root: root, files: make(map[string]sourceCacheEntry)}
}

func (c *sourceCache) load(relPath string) ([]byte, []string, error) {
	if c == nil {
		data, err := os.ReadFile(filepath.Join("", relPath))
		if err != nil {
			return nil, nil, err
		}
		return data, splitSourceLines(data), nil
	}
	key := normalizeRelPath(relPath)
	if entry, ok := c.files[key]; ok {
		return entry.data, entry.lines, entry.err
	}
	c.reads++
	data, err := os.ReadFile(filepath.Join(c.root, filepath.FromSlash(key)))
	entry := sourceCacheEntry{data: data, err: err}
	if err == nil {
		entry.lines = splitSourceLines(data)
	}
	c.files[key] = entry
	return entry.data, entry.lines, entry.err
}

func (c *sourceCache) lines(relPath string) ([]string, error) {
	_, lines, err := c.load(relPath)
	return lines, err
}

// projectSymbol renders one candidate's content at mode, reading source only
// when the mode needs raw bytes (body/full/head_tail).
func projectSymbol(root string, c *candidateItem, mode ProjectionMode, lineNumbers bool) ([]byte, int64, error) {
	return projectSymbolWithCache(newSourceCache(root), c, mode, lineNumbers)
}

func projectSymbolWithCache(cache *sourceCache, c *candidateItem, mode ProjectionMode, lineNumbers bool) ([]byte, int64, error) {
	switch mode {
	case ProjectionFull:
		return readWholeFileWithCache(cache, c.Path, lineNumbers)
	case ProjectionBody:
		return readLineSpanWithCache(cache, c.Path, c.StartLine, c.EndLine, lineNumbers)
	case ProjectionHeadTail:
		return readHeadTailWithCache(cache, c.Path, c.StartLine, c.EndLine, lineNumbers)
	case ProjectionSkeleton:
		return []byte(c.Signature), int64(len(c.Signature)), nil
	case ProjectionSignature:
		return []byte(signatureLine(c)), int64(len(c.Signature)), nil
	case ProjectionMap:
		return []byte(signatureLine(c)), int64(len(c.Signature)), nil
	case ProjectionMetadata:
		return []byte(metadataLine(c)), 0, nil
	case ProjectionReceiptOnly:
		return nil, 0, nil
	default:
		return []byte(signatureLine(c)), int64(len(c.Signature)), nil
	}
}

// projectFile renders a whole-file repository-map candidate: every symbol's
// signature, one per line, sorted by start line. This is Canopy's own
// skeleton — LX never reparses these bytes.
func projectFile(idx *model.Index, path string, mode ProjectionMode) ([]byte, int64) {
	var file *model.FileSummary
	if idx != nil {
		for i := range idx.Files {
			if normalizeRelPath(idx.Files[i].Path) == normalizeRelPath(path) {
				file = &idx.Files[i]
				break
			}
		}
	}
	return projectFileSummary(file, path, mode)
}

// projectFileSummary renders a repo-map candidate from an already-resolved
// FileSummary (nil when the path is absent from the index), letting callers
// that render many files share one index lookup instead of rescanning.
func projectFileSummary(file *model.FileSummary, path string, mode ProjectionMode) ([]byte, int64) {
	if file == nil {
		return []byte(path), 0
	}
	if mode == ProjectionMetadata || mode == ProjectionReceiptOnly {
		return []byte(fmt.Sprintf("%s (%d symbols)", file.Path, len(file.Symbols))), 0
	}

	symbols := append([]model.Symbol(nil), file.Symbols...)
	sort.Slice(symbols, func(i, j int) bool { return symbols[i].StartLine < symbols[j].StartLine })

	var b strings.Builder
	for _, sym := range symbols {
		label := sym.Signature
		if label == "" {
			label = sym.Name
		}
		fmt.Fprintf(&b, "%d: %s %s\n", sym.StartLine, sym.Kind, label)
	}
	return []byte(b.String()), file.SizeBytes
}

func signatureLine(c *candidateItem) string {
	if c.Signature != "" {
		return c.Signature
	}
	return fmt.Sprintf("%s %s", c.Kind, c.Name)
}

func metadataLine(c *candidateItem) string {
	return fmt.Sprintf("%s:%d-%d %s %s", c.Path, c.StartLine, c.EndLine, c.Kind, c.Name)
}

func readWholeFile(root, relPath string, lineNumbers bool) ([]byte, int64, error) {
	return readWholeFileWithCache(newSourceCache(root), relPath, lineNumbers)
}

func readWholeFileWithCache(cache *sourceCache, relPath string, lineNumbers bool) ([]byte, int64, error) {
	data, lines, err := cache.load(relPath)
	if err != nil {
		return nil, 0, err
	}
	if !lineNumbers {
		// Copy so a caller mutating returned bytes cannot corrupt the
		// cached copy shared by other variants in this build.
		return append([]byte(nil), data...), int64(len(data)), nil
	}
	return numberedLines(lines, 1), int64(len(data)), nil
}

func readLineSpan(root, relPath string, start, end int, lineNumbers bool) ([]byte, int64, error) {
	return readLineSpanWithCache(newSourceCache(root), relPath, start, end, lineNumbers)
}

func readLineSpanWithCache(cache *sourceCache, relPath string, start, end int, lineNumbers bool) ([]byte, int64, error) {
	data, lines, err := cache.load(relPath)
	if err != nil {
		return nil, 0, err
	}
	start = clampSpanLine(start, len(lines))
	end = clampSpanLine(end, len(lines))
	if end < start {
		end = start
	}
	slice := lines[start-1 : end]
	if lineNumbers {
		return numberedLines(slice, start), int64(len(data)), nil
	}
	return []byte(strings.Join(slice, "\n")), int64(len(data)), nil
}

func readHeadTail(root, relPath string, start, end int, lineNumbers bool) ([]byte, int64, error) {
	return readHeadTailWithCache(newSourceCache(root), relPath, start, end, lineNumbers)
}

// readHeadTailWithCache renders the first/last few lines of the candidate's
// own (startLine, endLine) span — the head/tail of the elided body — rather
// than of the whole file. Only when the span is unset (start/end <= 0 or
// end < start) or out of range (start beyond EOF) does it fall back cleanly
// to the first/last lines of the entire file; an end past EOF is clamped
// to the last line of the file.
func readHeadTailWithCache(cache *sourceCache, relPath string, start, end int, lineNumbers bool) ([]byte, int64, error) {
	data, lines, err := cache.load(relPath)
	if err != nil {
		return nil, 0, err
	}
	spanStart, spanEnd, ok := validSpan(start, end, len(lines))
	if !ok {
		spanStart, spanEnd = 1, len(lines)
	}
	slice := lines[spanStart-1 : spanEnd]
	return headTailBytes(slice, spanStart, lineNumbers), int64(len(data)), nil
}

// validSpan reports whether [start, end] is a usable 1-based inclusive span
// within total lines, clamping an over-long end to total. Unset spans
// (start < 1, end < start) and starts beyond EOF are not valid.
func validSpan(start, end, total int) (int, int, bool) {
	if total <= 0 || start < 1 || end < start || start > total {
		return 1, total, false
	}
	if end > total {
		end = total
	}
	return start, end, true
}

func headTailBytes(slice []string, firstLine int, lineNumbers bool) []byte {
	const headN, tailN = 5, 5
	var b strings.Builder
	if len(slice) <= headN+tailN {
		for i, line := range slice {
			writeLine(&b, line, firstLine+i, lineNumbers)
		}
		return []byte(b.String())
	}
	for i := 0; i < headN; i++ {
		writeLine(&b, slice[i], firstLine+i, lineNumbers)
	}
	fmt.Fprintf(&b, "... (%d lines omitted)\n", len(slice)-headN-tailN)
	for i := len(slice) - tailN; i < len(slice); i++ {
		writeLine(&b, slice[i], firstLine+i, lineNumbers)
	}
	return []byte(b.String())
}

func writeLine(b *strings.Builder, line string, num int, lineNumbers bool) {
	if lineNumbers {
		fmt.Fprintf(b, "%d| %s\n", num, line)
		return
	}
	b.WriteString(line)
	b.WriteByte('\n')
}

func numberLines(data []byte, startAt int) []byte {
	return numberedLines(splitSourceLines(data), startAt)
}

func numberedLines(lines []string, startAt int) []byte {
	var b strings.Builder
	for i, line := range lines {
		fmt.Fprintf(&b, "%d| %s\n", startAt+i, line)
	}
	return []byte(b.String())
}

func splitSourceLines(data []byte) []string {
	s := string(data)
	s = strings.TrimSuffix(s, "\n")
	if s == "" {
		return []string{""}
	}
	return strings.Split(s, "\n")
}

func clampSpanLine(n, total int) int {
	if total <= 0 {
		return 1
	}
	if n < 1 {
		return 1
	}
	if n > total {
		return total
	}
	return n
}
