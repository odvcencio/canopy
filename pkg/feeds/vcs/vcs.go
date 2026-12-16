// Package vcs implements a VCS feed that enriches scope graph definitions
// with authorship and change history from graft or git.
package vcs

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"m31labs.dev/canopy/pkg/feeds"
	"m31labs.dev/canopy/pkg/scope"
)

// vcsCommandTimeout bounds each graft/git subprocess so a hung CLI cannot
// stall the language server indefinitely.
var vcsCommandTimeout = 30 * time.Second

// Feed implements FeedProvider for VCS blame data.
type Feed struct {
	vcsType string // "graft", "git", or ""
	vcsRoot string
}

// Detect checks for .graft or .git in the workspace and returns a Feed, or nil.
func Detect(workspaceRoot string) *Feed {
	// Prefer graft
	if info, err := os.Stat(filepath.Join(workspaceRoot, ".graft")); err == nil && info.IsDir() {
		return &Feed{vcsType: "graft", vcsRoot: workspaceRoot}
	}
	// Fall back to git
	if info, err := os.Stat(filepath.Join(workspaceRoot, ".git")); err == nil && (info.IsDir() || info.Mode().IsRegular()) {
		return &Feed{vcsType: "git", vcsRoot: workspaceRoot}
	}
	return nil
}

func (f *Feed) Name() string              { return "vcs" }
func (f *Feed) Supports(lang string) bool { return true }
func (f *Feed) Priority() int             { return 50 }

func (f *Feed) Feed(graph *scope.Graph, file string, src []byte, ctx *feeds.FeedContext) error {
	fs := graph.FileScope(file)
	if fs == nil || len(fs.Defs) == 0 {
		return nil
	}

	if _, err := os.Stat(filepath.Join(f.vcsRoot, file)); err != nil {
		return nil // VCS errors are non-fatal
	}

	if f.vcsType == "graft" {
		if entries, err := f.graftBlame(file); err == nil {
			f.enrichGraft(fs.Defs, entries)
			return nil
		}
	}
	lines, err := f.gitBlame(file)
	if err != nil {
		return nil
	}
	for i := range fs.Defs {
		def := &fs.Defs[i]
		if entry, ok := lines[def.Loc.StartLine]; ok {
			setBlameMetadata(def, entry, "git", "")
		}
	}
	return nil
}

// blameEntry holds parsed blame data for a declaration or line.
type blameEntry struct {
	Author    string
	Commit    string
	Timestamp string
}

func setBlameMetadata(def *scope.Definition, entry blameEntry, vcsType, entityKey string) {
	scope.SetMeta(def, "vcs.last_author", entry.Author)
	scope.SetMeta(def, "vcs.last_commit", entry.Commit)
	scope.SetMeta(def, "vcs.last_modified", entry.Timestamp)
	scope.SetMeta(def, "vcs.type", vcsType)
	if entityKey != "" {
		scope.SetMeta(def, "vcs.entity_key", entityKey)
	} else {
		delete(def.Metadata, "vcs.entity_key")
	}
}

type graftBlameEntry struct {
	Author     string          `json:"author"`
	Commit     string          `json:"commit"`
	CommitHash string          `json:"commitHash"`
	Timestamp  json.RawMessage `json:"timestamp"`
	EntityKey  string          `json:"entity_key"`
	Key        string          `json:"entityKey"`
	StartLine  int             `json:"start_line"`
	EndLine    int             `json:"end_line"`
}

func (f *Feed) graftBlame(file string) ([]graftBlameEntry, error) {
	if strings.HasPrefix(file, "-") {
		file = "./" + file
	}
	ctx, cancel := context.WithTimeout(context.Background(), vcsCommandTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "graft", "blame", "--json", file)
	cmd.Dir = f.vcsRoot
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("graft blame: %w", err)
	}
	return parseGraftBlame(out)
}

func parseGraftBlame(data []byte) ([]graftBlameEntry, error) {
	var result struct {
		Entities []graftBlameEntry `json:"entities"`
	}
	var err error
	if bytes.HasPrefix(bytes.TrimSpace(data), []byte("[")) {
		err = json.Unmarshal(data, &result.Entities)
	} else {
		err = json.Unmarshal(data, &result)
	}
	if err != nil {
		return nil, fmt.Errorf("decode graft blame: %w", err)
	}
	entries := result.Entities[:0]
	for _, entry := range result.Entities {
		if entry.Commit == "" {
			entry.Commit = entry.CommitHash
		}
		if entry.EntityKey == "" {
			entry.EntityKey = entry.Key
		}
		if entry.Commit != "" && (entry.EntityKey != "" || entry.StartLine > 0) {
			entries = append(entries, entry)
		}
	}
	if len(entries) == 0 {
		return nil, fmt.Errorf("graft blame returned no attributed entities")
	}
	return entries, nil
}

// Graft's batch output can omit source spans. Match its declaration keys by
// name only when both the definition and blamed entity are unambiguous.
func (f *Feed) enrichGraft(defs []scope.Definition, entries []graftBlameEntry) {
	defCounts := make(map[string]int, len(defs))
	for _, def := range defs {
		defCounts[def.Name]++
	}
	byName := make(map[string][]graftBlameEntry, len(entries))
	var bySpan []graftBlameEntry
	for _, entry := range entries {
		if entry.StartLine > 0 {
			bySpan = append(bySpan, entry)
		} else if name := graftEntityName(entry.EntityKey); name != "" {
			byName[name] = append(byName[name], entry)
		}
	}
	timestamps := make(map[string]string)
	for i := range defs {
		def := &defs[i]
		entry := graftSpanMatch(*def, bySpan)
		if entry == nil && defCounts[def.Name] == 1 && len(byName[def.Name]) == 1 {
			entry = &byName[def.Name][0]
		}
		if entry == nil {
			continue
		}
		timestamp := jsonTimestamp(entry.Timestamp)
		if timestamp == "" {
			var loaded bool
			timestamp, loaded = timestamps[entry.Commit]
			if !loaded {
				timestamp = f.graftCommitTimestamp(entry.Commit)
				timestamps[entry.Commit] = timestamp
			}
		}
		setBlameMetadata(def, blameEntry{entry.Author, entry.Commit, timestamp}, "graft", entry.EntityKey)
	}
}

func graftEntityName(key string) string {
	// Declaration keys have the form decl:<kind>:<receiver>:<name>:<ordinal>.
	// Older Graft releases include the signature before the ordinal.
	parts := strings.SplitN(key, ":", 5)
	if len(parts) == 5 && parts[0] == "decl" {
		return parts[3]
	}
	return ""
}

func graftSpanMatch(def scope.Definition, entries []graftBlameEntry) *graftBlameEntry {
	var match *graftBlameEntry
	width := 0
	for i := range entries {
		entry := &entries[i]
		end := max(entry.StartLine, entry.EndLine)
		if def.Loc.StartLine < entry.StartLine || def.Loc.StartLine > end {
			continue
		}
		if name := graftEntityName(entry.EntityKey); name != "" && name != def.Name {
			continue
		}
		if span := end - entry.StartLine; match == nil || span < width {
			match, width = entry, span
		}
	}
	return match
}

func jsonTimestamp(raw json.RawMessage) string {
	if len(raw) > 0 && raw[0] == '"' {
		var stamp string
		if json.Unmarshal(raw, &stamp) == nil {
			return stamp
		}
	}
	if _, err := strconv.ParseInt(string(raw), 10, 64); err == nil {
		return string(raw)
	}
	return ""
}

func (f *Feed) graftCommitTimestamp(commit string) string {
	ctx, cancel := context.WithTimeout(context.Background(), vcsCommandTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "graft", "show", "--json", "--", commit)
	cmd.Dir = f.vcsRoot
	out, err := cmd.Output()
	if err != nil {
		return ""
	}
	var result struct {
		Timestamp json.RawMessage `json:"timestamp"`
	}
	if json.Unmarshal(out, &result) != nil {
		return ""
	}
	return jsonTimestamp(result.Timestamp)
}

// gitBlame requests metadata on every line so repeated commits keep their
// authorship even when another commit appears between their lines.
func (f *Feed) gitBlame(file string) (map[int]blameEntry, error) {
	ctx, cancel := context.WithTimeout(context.Background(), vcsCommandTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", "blame", "--line-porcelain", "--", file)
	cmd.Dir = f.vcsRoot
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("git blame: %w", err)
	}
	return parseGitBlame(out)
}

// parseGitBlame parses git blame --porcelain output into a line -> entry map.
func parseGitBlame(data []byte) (map[int]blameEntry, error) {
	result := make(map[int]blameEntry)
	scanner := bufio.NewScanner(bytes.NewReader(data))
	scanner.Buffer(make([]byte, 4096), len(data)+1)

	var currentCommit string
	var currentAuthor string
	var currentTimestamp string
	var currentLine int

	for scanner.Scan() {
		line := scanner.Text()

		// Commit line: "<hash> <orig_line> <final_line> [<num_lines>]"
		if len(line) >= 40 && !strings.HasPrefix(line, "\t") && !strings.Contains(line[:40], " ") {
			parts := strings.Fields(line)
			if len(parts) >= 3 {
				currentCommit = parts[0]
				currentLine, _ = strconv.Atoi(parts[2])
			}
			continue
		}

		if strings.HasPrefix(line, "author ") {
			currentAuthor = strings.TrimPrefix(line, "author ")
		} else if strings.HasPrefix(line, "author-time ") {
			currentTimestamp = strings.TrimPrefix(line, "author-time ")
		} else if strings.HasPrefix(line, "\t") {
			// Content line -- record the entry for this line number
			if currentLine > 0 {
				result[currentLine] = blameEntry{
					Author:    currentAuthor,
					Commit:    currentCommit,
					Timestamp: currentTimestamp,
				}
			}
		}
	}
	return result, scanner.Err()
}
