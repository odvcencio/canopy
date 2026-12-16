package risk

import (
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"m31labs.dev/canopy/pkg/complexity"
)

func TestPercentileRankTiesConsistent(t *testing.T) {
	// All-equal values (e.g. zero churn everywhere) must rank neutrally at
	// 0.5, consistent with the single-value case, not collapse to 0.
	allEqual := percentileRank([]float64{0, 0, 0})
	for i, r := range allEqual {
		if math.Abs(r-0.5) > 1e-9 {
			t.Errorf("all-equal rank[%d] = %f, want 0.5", i, r)
		}
	}

	// Tied values share the average rank of the span they occupy.
	ranks := percentileRank([]float64{10, 20, 20, 40})
	want := []float64{0, 0.5, 0.5, 1.0}
	for i := range want {
		if math.Abs(ranks[i]-want[i]) > 1e-9 {
			t.Errorf("ranks[%d] = %f, want %f (all ranks %v)", i, ranks[i], want[i], ranks)
		}
	}

	// A tie at the maximum averages its span instead of taking the first
	// position of the group.
	topTie := percentileRank([]float64{5, 5, 10, 10})
	if math.Abs(topTie[0]-0.16666666666666666) > 1e-9 || math.Abs(topTie[1]-0.16666666666666666) > 1e-9 {
		t.Errorf("bottom tie ranks = %v, want [0.166... 0.166... ...] ((0+1)/2/3)", topTie)
	}
	if math.Abs(topTie[2]-0.8333333333333334) > 1e-9 || math.Abs(topTie[3]-0.8333333333333334) > 1e-9 {
		t.Errorf("top tie ranks = %v, want tied values at (2+3)/2/3 ≈ 0.833", topTie)
	}
}

func runGit(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

// initGitRepoWithSubdir creates a repo with subdir/a.go committed twice and
// subdir/b.go committed once, returning the repo root and the subdir.
func initGitRepoWithSubdir(t *testing.T) (repoRoot, subdir string) {
	t.Helper()
	repoRoot = t.TempDir()
	subdir = filepath.Join(repoRoot, "sub")
	if err := os.MkdirAll(subdir, 0o755); err != nil {
		t.Fatal(err)
	}
	runGit(t, repoRoot, "init", "-q")
	runGit(t, repoRoot, "config", "user.email", "test@example.com")
	runGit(t, repoRoot, "config", "user.name", "Tester")
	writeFile(t, filepath.Join(subdir, "a.go"), "package sub\n\nfunc A() {}\n")
	writeFile(t, filepath.Join(subdir, "b.go"), "package sub\n\nfunc B() {}\n")
	runGit(t, repoRoot, "add", ".")
	runGit(t, repoRoot, "commit", "-q", "-m", "first")
	writeFile(t, filepath.Join(subdir, "a.go"), "package sub\n\nfunc A() {}\nfunc A2() {}\n")
	runGit(t, repoRoot, "add", ".")
	runGit(t, repoRoot, "commit", "-q", "-m", "second")
	return repoRoot, subdir
}

func TestAnalyzeSubdirScanKeepsGitChurn(t *testing.T) {
	_, subdir := initGitRepoWithSubdir(t)

	compReport := &complexity.Report{
		Functions: []complexity.FunctionMetrics{
			{File: "a.go", Name: "A", Kind: "function_definition", StartLine: 1, EndLine: 3, Cyclomatic: 1, FanOut: 0},
			{File: "b.go", Name: "B", Kind: "function_definition", StartLine: 1, EndLine: 3, Cyclomatic: 1, FanOut: 0},
		},
	}

	// Scan root is the subdirectory; the complexity report keys files
	// relative to it ("a.go"), while git log reports "sub/a.go".
	report, err := Analyze(Input{Root: subdir, Complexity: compReport})
	if err != nil {
		t.Fatalf("Analyze: %v", err)
	}
	commits := map[string]int{}
	for _, fr := range report.Functions {
		commits[fr.File] = fr.Commits
	}
	if commits["a.go"] != 2 {
		t.Errorf("a.go commits = %d, want 2 (subdir churn must not be lost)", commits["a.go"])
	}
	if commits["b.go"] != 1 {
		t.Errorf("b.go commits = %d, want 1", commits["b.go"])
	}
}

func TestAnalyzeSurfacesGitErrorInsideRepo(t *testing.T) {
	repoRoot, subdir := initGitRepoWithSubdir(t)

	// Corrupt HEAD so `git log` fails while the directory is still inside
	// a Git repository (rev-parse --show-toplevel succeeds).
	writeFile(t, filepath.Join(repoRoot, ".git", "HEAD"), "ref: refs/heads/does-not-exist\n")

	compReport := &complexity.Report{
		Functions: []complexity.FunctionMetrics{
			{File: "a.go", Name: "A", Kind: "function_definition", StartLine: 1, EndLine: 3, Cyclomatic: 1, FanOut: 0},
		},
	}
	if _, err := Analyze(Input{Root: subdir, Complexity: compReport}); err == nil {
		t.Fatal("expected Analyze to surface the git log failure inside a repository, got nil error")
	}
}
