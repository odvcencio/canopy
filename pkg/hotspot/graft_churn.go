package hotspot

import (
	"encoding/json"
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

type graftLocation struct {
	file string
	name string
}

type graftHistory struct {
	churn map[string]*graftTally
	drift map[graftLocation]float64
}

type graftTally struct {
	commits int
	authors map[string]struct{}
}

type graftLog struct {
	Commits []struct {
		Hash      string `json:"hash"`
		Author    string `json:"author"`
		Timestamp int64  `json:"timestamp"`
		TopChunks []struct {
			Path  string  `json:"path"`
			Name  string  `json:"name"`
			Drift float64 `json:"semantic_drift"`
		} `json:"topChunks"`
	} `json:"commits"`
}

type graftChanges struct {
	Hash    string `json:"hash"`
	Changes []struct {
		Path string `json:"path"`
	} `json:"changes"`
}

func readGraftHistory(root, since string) (*graftHistory, error) {
	if info, err := os.Stat(filepath.Join(root, ".graft")); err != nil || !info.IsDir() {
		return nil, nil
	}
	cutoff, err := graftSince(since, time.Now())
	if err != nil {
		return nil, err
	}
	var log graftLog
	// Graft's default log shows 20 commits and has no --since flag.
	if err := graftJSON(root, &log, "log", "--json", "--limit", strconv.Itoa(math.MaxInt32)); err != nil {
		return nil, err
	}
	if log.Commits == nil {
		return nil, fmt.Errorf("graft log omitted commits")
	}

	history := &graftHistory{churn: make(map[string]*graftTally)}
	inWindow := make(map[string]struct{})
	driftLimit := 0
	for i, commit := range log.Commits {
		if !cutoff.IsZero() && commit.Timestamp < cutoff.Unix() {
			continue
		}
		if commit.Hash == "" {
			return nil, fmt.Errorf("graft log commit is missing a hash")
		}
		if _, seen := inWindow[commit.Hash]; seen {
			continue
		}
		var changes graftChanges
		// The log lists commits. Show supplies the changed paths for each hash.
		if err := graftJSON(root, &changes, "show", "--json", "--", commit.Hash); err != nil {
			return nil, err
		}
		if changes.Hash != commit.Hash {
			return nil, fmt.Errorf("graft show did not return commit %q", commit.Hash)
		}
		history.addCommit(changes, commit.Author)
		inWindow[commit.Hash] = struct{}{}
		driftLimit = i + 1
	}

	if driftLimit > 0 {
		history.readDrift(root, driftLimit, inWindow)
	}
	return history, nil
}

func (h *graftHistory) addCommit(changes graftChanges, author string) {
	seen := make(map[string]struct{}, len(changes.Changes))
	for _, change := range changes.Changes {
		file := graftPath(change.Path)
		if _, ok := seen[file]; ok || file == "" {
			continue
		}
		seen[file] = struct{}{}
		tally := h.churn[file]
		if tally == nil {
			tally = &graftTally{authors: make(map[string]struct{})}
			h.churn[file] = tally
		}
		tally.commits++
		if author != "" {
			tally.authors[author] = struct{}{}
		}
	}
}

// readDrift records the largest reported chunk drift per declaration in the window.
func (h *graftHistory) readDrift(root string, limit int, inWindow map[string]struct{}) {
	var log graftLog
	if err := graftJSON(root, &log, "log", "--semantic-drift", "--json", "--limit", strconv.Itoa(limit)); err != nil {
		return
	}
	h.drift = make(map[graftLocation]float64)
	for _, commit := range log.Commits {
		if _, ok := inWindow[commit.Hash]; !ok {
			continue
		}
		for _, chunk := range commit.TopChunks {
			if file := graftPath(chunk.Path); file != "" && chunk.Name != "" {
				loc := graftLocation{file: file, name: chunk.Name}
				h.drift[loc] = max(h.drift[loc], chunk.Drift)
			}
		}
	}
}

func (h *graftHistory) function(file, name string) (FileChurn, float64) {
	loc := graftLocation{file: graftPath(file), name: name}
	tally := h.churn[loc.file]
	if tally == nil {
		return FileChurn{}, h.drift[loc]
	}
	return FileChurn{Commits: tally.commits, Authors: len(tally.authors)}, h.drift[loc]
}

func graftPath(path string) string {
	path = filepath.Clean(filepath.FromSlash(path))
	if path == "." || !filepath.IsLocal(path) {
		return ""
	}
	return filepath.ToSlash(path)
}

func graftJSON(root string, result any, args ...string) error {
	cmd := exec.Command("graft", args...)
	cmd.Dir = root
	out, err := cmd.Output()
	if err != nil {
		return fmt.Errorf("graft %s: %w", args[0], err)
	}
	if err := json.Unmarshal(out, result); err != nil {
		return fmt.Errorf("decode graft %s: %w", args[0], err)
	}
	return nil
}

func graftSince(since string, now time.Time) (time.Time, error) {
	since = strings.TrimSpace(since)
	if since == "" {
		return time.Time{}, nil
	}
	for _, layout := range []string{time.RFC3339, time.DateTime, time.DateOnly} {
		if cutoff, err := time.ParseInLocation(layout, since, now.Location()); err == nil {
			return cutoff, nil
		}
	}
	parts := strings.Fields(normalizeSince(since))
	if len(parts) == 3 && parts[2] == "ago" {
		n, err := strconv.Atoi(parts[0])
		if err == nil && n >= 0 && n <= math.MaxInt32/7 {
			switch strings.TrimSuffix(parts[1], "s") {
			case "day":
				return now.AddDate(0, 0, -n), nil
			case "week":
				return now.AddDate(0, 0, -7*n), nil
			case "month":
				return now.AddDate(0, -n, 0), nil
			case "year":
				return now.AddDate(-n, 0, 0), nil
			}
		}
	}
	return time.Time{}, fmt.Errorf("unsupported Graft churn date %q", since)
}
