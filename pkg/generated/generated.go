// Package generated detects machine-generated source files using filename
// patterns and header markers from a built-in registry of code generators.
package generated

import (
	"bytes"
	"fmt"
	"path"
	"path/filepath"
	"regexp"
	"strings"

	"m31labs.dev/canopy/pkg/model"
)

const (
	maxScanLines              = 40
	minifiedBundleMinBytes    = 100 * 1024
	minifiedBundleMaxLines    = 20
	minifiedBundleMinLineSize = 4 * 1024
)

var preamblePatterns = []*regexp.Regexp{
	regexp.MustCompile(`(?i)^\s*(//|#|/\*|\*|--)\s*(copyright|license|SPDX|Permission is hereby|Licensed under|All rights reserved)`),
	regexp.MustCompile(`^\s*$`),
	regexp.MustCompile(`^\s*\*\s*$`),
}

// ConfigEntry represents a user-defined generated file pattern from .canopygenerated.
type ConfigEntry struct {
	Generator string
	Pattern   string
}

// Detector identifies generated files using config overrides, filename patterns,
// and header marker regexps.
type Detector struct {
	configs         []ConfigEntry
	compiledMarkers []compiledSignature
	scanDepth       int
}

type compiledSignature struct {
	generator string
	patterns  []string
	markers   []*regexp.Regexp
}

// NewDetector creates a Detector with the given user config entries (may be nil)
// and the built-in registry. An optional scan depth overrides the default
// maxScanLines when scanning file headers for generation markers.
func NewDetector(configs []ConfigEntry, scanDepth ...int) *Detector {
	d := &Detector{configs: configs}
	if len(scanDepth) > 0 && scanDepth[0] > 0 {
		d.scanDepth = scanDepth[0]
	}
	for _, sig := range builtinRegistry {
		cs := compiledSignature{
			generator: sig.Generator,
			patterns:  sig.Patterns,
		}
		for _, m := range sig.Markers {
			re, err := regexp.Compile(m)
			if err != nil {
				panic(fmt.Sprintf("generated: invalid marker regexp %q for %q: %v", m, sig.Generator, err))
			}
			cs.markers = append(cs.markers, re)
		}
		d.compiledMarkers = append(d.compiledMarkers, cs)
	}
	return d
}

// Detect checks whether the file at relPath (slash-separated, relative to repo root)
// is generated. Source bytes are needed for header marker scanning; pass nil to
// skip marker detection (filename patterns still work).
// Returns nil if the file is not generated.
func (d *Detector) Detect(relPath string, source []byte) *model.GeneratedInfo {
	if d == nil {
		return nil
	}

	// Phase 1: user config patterns (highest priority).
	for _, cfg := range d.configs {
		if matchGlob(cfg.Pattern, relPath) {
			return &model.GeneratedInfo{
				Generator: cfg.Generator,
				Reason:    "config",
			}
		}
	}

	// Phase 2: built-in filename patterns.
	for _, cs := range d.compiledMarkers {
		for _, pat := range cs.patterns {
			base := filepath.Base(relPath)
			if matched, _ := filepath.Match(pat, base); matched {
				return &model.GeneratedInfo{
					Generator: cs.generator,
					Reason:    "filename",
				}
			}
			// Also try full path match for patterns with slashes (** aware).
			if strings.Contains(pat, "/") {
				if matchGlob(pat, relPath) {
					return &model.GeneratedInfo{
						Generator: cs.generator,
						Reason:    "filename",
					}
				}
			}
		}
	}

	// Phase 3: minified bundle shape.
	if info := DetectMinifiedBundle(relPath, source); info != nil {
		return info
	}

	// Phase 4: header markers (scan first N lines of source).
	if len(source) == 0 {
		return nil
	}

	depth := maxScanLines
	if d.scanDepth > 0 {
		depth = d.scanDepth
	}
	header := extractHeader(source, depth)
	for _, cs := range d.compiledMarkers {
		for _, re := range cs.markers {
			if loc := re.Find(header); loc != nil {
				return &model.GeneratedInfo{
					Generator: cs.generator,
					Reason:    "marker",
					Marker:    strings.TrimSpace(string(loc)),
				}
			}
		}
	}

	return nil
}

// DetectMinifiedBundle identifies large JavaScript bundles with very long lines.
// These files are compiler output even when they do not contain a marker.
func DetectMinifiedBundle(path string, source []byte) *model.GeneratedInfo {
	if len(source) < minifiedBundleMinBytes || !isBundleExtension(path) {
		return nil
	}
	lines := bytes.Count(source, []byte{'\n'}) + 1
	if lines > minifiedBundleMaxLines || len(source)/lines < minifiedBundleMinLineSize {
		return nil
	}
	return &model.GeneratedInfo{
		Generator: "bundler",
		Reason:    "minified",
	}
}

// ShouldInspectBeforeParse reports whether a large JavaScript file can be
// classified from its bytes before the structural parser runs.
func ShouldInspectBeforeParse(path string, size int64) bool {
	return size >= minifiedBundleMinBytes && isBundleExtension(path)
}

// ClassifyMinifiedBundles annotates legacy index entries that predate bundle
// detection. It returns the original index when no annotation is necessary.
func ClassifyMinifiedBundles(idx *model.Index) *model.Index {
	if idx == nil {
		return nil
	}
	var classified *model.Index
	for i := range idx.Files {
		file := idx.Files[i]
		if file.Generated != nil || !isMinifiedBundleSummary(file) {
			continue
		}
		if classified == nil {
			copyIndex := *idx
			copyIndex.Files = append([]model.FileSummary(nil), idx.Files...)
			classified = &copyIndex
		}
		classified.Files[i].Generated = &model.GeneratedInfo{
			Generator: "bundler",
			Reason:    "minified",
		}
	}
	if classified != nil {
		return classified
	}
	return idx
}

func isMinifiedBundleSummary(file model.FileSummary) bool {
	if file.SizeBytes < minifiedBundleMinBytes || !isBundleExtension(file.Path) {
		return false
	}
	maxLine := 0
	for _, symbol := range file.Symbols {
		if symbol.EndLine > maxLine {
			maxLine = symbol.EndLine
		}
	}
	return maxLine > 0 &&
		maxLine <= minifiedBundleMaxLines &&
		file.SizeBytes/int64(maxLine) >= minifiedBundleMinLineSize
}

func isBundleExtension(path string) bool {
	switch strings.ToLower(filepath.Ext(path)) {
	case ".js", ".mjs", ".cjs":
		return true
	default:
		return false
	}
}

func extractHeader(source []byte, maxLines int) []byte {
	var result []byte
	contentLines := 0
	totalLines := 0
	offset := 0
	for offset < len(source) {
		nl := bytes.IndexByte(source[offset:], '\n')
		var lineEnd int
		if nl < 0 {
			lineEnd = len(source)
		} else {
			lineEnd = offset + nl + 1
		}

		line := source[offset:lineEnd]
		trimmedLine := bytes.TrimRight(line, "\r\n")

		isPreamble := false
		for _, re := range preamblePatterns {
			if re.Match(trimmedLine) {
				isPreamble = true
				break
			}
		}

		if !isPreamble {
			contentLines++
			if contentLines > maxLines {
				break
			}
			result = append(result, line...)
		}

		totalLines++
		if totalLines > maxLines*3 {
			break
		}

		if nl < 0 {
			break
		}
		offset = lineEnd
	}
	return result
}

// matchGlob matches a pattern against a slash-separated path, supporting **
// for recursive directory matching. Falls back to filepath.Match for patterns
// without **. Multiple ** segments (e.g. src/**/gen/**/*.pb.go) are supported.
// matchGlob matches a pattern against a slash-separated path segment by
// segment, in order. A "**" segment matches zero or more whole path
// segments; every other segment must path.Match exactly one path segment
// (so "*" never crosses "/", and middle segments must appear in pattern
// order — "src/**/gen/**/*.pb.go" does not match "src/genius/api/x.pb.go"
// or a path whose "gen" segment appears only after the .pb.go file).
// Patterns without "**" behave like the previous filepath.Match fallback,
// including "*.pb.go" not matching "sub/user.pb.go".
func matchGlob(pattern, path string) bool {
	pattern = strings.TrimSuffix(strings.TrimPrefix(filepath.ToSlash(strings.TrimSpace(pattern)), "./"), "/")
	path = strings.TrimSuffix(strings.TrimPrefix(filepath.ToSlash(strings.TrimSpace(path)), "./"), "/")
	if pattern == "" {
		return path == ""
	}
	return matchGlobSegments(strings.Split(pattern, "/"), strings.Split(path, "/"))
}

// matchGlobSegments reports whether pattern segments match path segments in
// order. A "**" pattern segment consumes zero or more path segments; every
// other pattern segment must path.Match exactly one path segment.
func matchGlobSegments(pattern, segments []string) bool {
	if len(pattern) == 0 {
		return len(segments) == 0
	}
	if pattern[0] == "**" {
		for i := 0; i <= len(segments); i++ {
			if matchGlobSegments(pattern[1:], segments[i:]) {
				return true
			}
		}
		return false
	}
	if len(segments) == 0 {
		return false
	}
	matched, _ := path.Match(pattern[0], segments[0])
	if !matched {
		return false
	}
	return matchGlobSegments(pattern[1:], segments[1:])
}
