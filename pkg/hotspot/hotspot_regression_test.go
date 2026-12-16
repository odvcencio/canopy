package hotspot

import (
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestParseGitLogRenamePaths(t *testing.T) {
	log := "Alice\n\n" +
		"1\t0\told.go => new.go\n" +
		"2\t1\tsrc/{oldname => newname}/file.go\n" +
		"3\t0\tsrc/{old.go => new.go}\n" +
		"4\t0\t{legacy => modern}/main.go\n" +
		"5\t5\tplain.go\n" +
		"\nBob\n\n" +
		"1\t0\told.go => new.go\n"
	result := ParseGitLog(log)

	cases := map[string]int{
		"new.go":              2, // plain rename, counted for both authors
		"src/newname/file.go": 1, // brace form with common prefix dir
		"src/new.go":          1, // brace form spanning the file name
		"modern/main.go":      1, // brace form at the start of the path
		"plain.go":            1,
	}
	for path, want := range cases {
		if got := result[path].Commits; got != want {
			t.Errorf("ParseGitLog renames: result[%q].Commits = %d, want %d (all: %v)", path, got, want, result)
		}
	}
	for path := range result {
		if strings.Contains(path, "=>") {
			t.Errorf("rename path was not normalized: %q", path)
		}
	}
	if got := result["new.go"].Authors; got != 2 {
		t.Errorf("new.go authors = %d, want 2", got)
	}
}

func TestParseGitLogLongLineBeyondDefaultScannerBuffer(t *testing.T) {
	// A line far beyond bufio.Scanner's default 64 KiB limit must not
	// silently truncate the rest of the log.
	longAuthor := strings.Repeat("a", 100*1024)
	log := longAuthor + "\n\n1\t0\tmain.go\n"
	result := ParseGitLog(log)
	if got := result["main.go"].Commits; got != 1 {
		t.Fatalf("main.go commits = %d, want 1 (long line truncated scan? result=%v)", got, result)
	}
}

func TestPercentileRankTiesMidrank(t *testing.T) {
	ranks := percentileRank([]float64{10, 20, 20, 40})
	want := []float64{0, 0.5, 0.5, 1.0}
	for i := range want {
		if math.Abs(ranks[i]-want[i]) > 1e-9 {
			t.Errorf("ranks[%d] = %f, want %f (all %v)", i, ranks[i], want[i], ranks)
		}
	}
	// All-equal values rank neutrally instead of collapsing to 0.
	for i, r := range percentileRank([]float64{7, 7, 7}) {
		if math.Abs(r-0.5) > 1e-9 {
			t.Errorf("all-equal rank[%d] = %f, want 0.5", i, r)
		}
	}
}

func TestNormalizeChurnMapSymlinkedScanRoot(t *testing.T) {
	// The scan root is reached through a symlink while the git root is the
	// real path (as on macOS /tmp -> /private/tmp). Subdirectory churn must
	// still be re-keyed to scan-root-relative paths.
	base := t.TempDir()
	realRoot := filepath.Join(base, "real")
	if err := os.MkdirAll(filepath.Join(realRoot, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(base, "link")
	if err := os.Symlink(realRoot, link); err != nil {
		t.Skipf("symlinks unsupported: %v", err)
	}
	scanRoot := filepath.Join(link, "sub")
	raw := map[string]FileChurn{"sub/a.go": {Commits: 3, Authors: 2}}

	got := normalizeChurnMap(raw, scanRoot, realRoot)
	if got["a.go"].Commits != 3 || got["a.go"].Authors != 2 {
		t.Fatalf("symlinked scan root must trim git prefix, got %v", got)
	}
	if _, ok := got["sub/a.go"]; ok {
		t.Fatalf("git-root-relative key should not survive normalization: %v", got)
	}
}

func TestNormalizeChurnMapScanOutsideGitRoot(t *testing.T) {
	raw := map[string]FileChurn{"pkg/a.go": {Commits: 3, Authors: 1}}
	got := normalizeChurnMap(raw, "/elsewhere", "/repo")
	if got["pkg/a.go"].Commits != 3 {
		t.Fatalf("scan root outside git root must leave keys intact, got %v", got)
	}
}
