package hotspot

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"m31labs.dev/canopy/pkg/model"
)

func TestAnalyzeGraftChurnAndDrift(t *testing.T) {
	root, idx := graftHotspotFixture(t)
	writeGraftMock(t, `
case "$*" in
  'log --json --limit 2147483647')
    printf '%s\n' '{"commits":[
      {"hash":"new","author":"Alice","timestamp":1735689600},
      {"hash":"old","author":"Carol","timestamp":1672531200},
      {"hash":"middle","author":"Alice","timestamp":1711929600},
      {"hash":"first","author":"Bob","timestamp":1704067200}]}' ;;
  'show --json -- new')
    printf '%s\n' '{"hash":"new","changes":[{"path":"pkg/worker.go"},{"path":"./pkg/worker.go"}]}' ;;
  'show --json -- middle')
    printf '%s\n' '{"hash":"middle","changes":[{"path":"pkg/worker.go"}]}' ;;
  'show --json -- first')
    printf '%s\n' '{"hash":"first","changes":[{"path":"pkg/worker.go"},{"path":"other.go"}]}' ;;
  'log --semantic-drift --json --limit 4')
    printf '%s\n' '{"commits":[
      {"hash":"new","topChunks":[{"path":"pkg/worker.go","name":"Work","semantic_drift":0.25},
                                   {"path":"other.go","name":"Work","semantic_drift":0.99}]},
      {"hash":"middle","topChunks":[{"path":"pkg/worker.go","name":"Work","semantic_drift":0.75}]},
      {"hash":"old","topChunks":[{"path":"pkg/worker.go","name":"Work","semantic_drift":0.95}]}]}' ;;
  *) exit 1 ;;
esac
`)
	fn := analyzeGraftFixture(t, root, idx)
	if fn.Commits != 3 || fn.Authors != 2 || fn.SemanticDrift != 0.75 {
		t.Fatalf("Work hotspot = %+v, want three commits, two authors, and 0.75 drift", fn)
	}
	data, err := json.Marshal(fn)
	if err != nil || !strings.Contains(string(data), `"semantic_drift":0.75`) {
		t.Fatalf("hotspot JSON = %s, %v", data, err)
	}
}

func TestAnalyzeGraftChurnFallback(t *testing.T) {
	git, err := exec.LookPath("git")
	if err != nil {
		t.Skip("git is required to exercise the Git fallback")
	}
	root, idx := graftHotspotFixture(t)
	for _, args := range [][]string{
		{"init", "-q"}, {"add", "--", "pkg/worker.go"},
		{"-c", "user.name=Git Author", "-c", "user.email=git@example.test", "commit", "-qm", "initial"},
	} {
		cmd := exec.Command(git, args...)
		cmd.Dir = root
		cmd.Env = append(os.Environ(), "GIT_AUTHOR_DATE=2025-01-01T00:00:00Z", "GIT_COMMITTER_DATE=2025-01-01T00:00:00Z")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}

	for _, tc := range []struct {
		name   string
		script string
	}{
		{name: "missing CLI"},
		{name: "log failure", script: `exit 1`},
		{name: "malformed JSON", script: `printf '%s\n' 'broken JSON'`},
		{name: "unexpected JSON", script: `printf '%s\n' '{}'`},
		{name: "show failure after native churn", script: `
case "$2:$4" in
  --json:2147483647) printf '%s\n' '{"commits":[{"hash":"a","timestamp":1735689600},{"hash":"b","timestamp":1735689600}]}' ;;
  --json:a) printf '%s\n' '{"hash":"a","changes":[{"path":"pkg/worker.go"}]}' ;;
  *) exit 1 ;;
esac`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bin := writeGraftMock(t, tc.script)
			if err := os.Symlink(git, filepath.Join(bin, "git")); err != nil {
				t.Fatal(err)
			}
			fn := analyzeGraftFixture(t, root, idx)
			if fn.Commits != 1 || fn.Authors != 1 || fn.SemanticDrift != 0 {
				t.Fatalf("Work hotspot = %+v, want one Git commit and author", fn)
			}
			data, err := json.Marshal(fn)
			if err != nil || strings.Contains(string(data), "semantic_drift") {
				t.Fatalf("hotspot JSON = %s, %v", data, err)
			}
		})
	}
}

func TestAnalyzeGraftChurnWithoutDrift(t *testing.T) {
	root, idx := graftHotspotFixture(t)
	writeGraftMock(t, `
case "$1:$2" in
  log:--json) printf '%s\n' '{"commits":[{"hash":"a","author":"Alice","timestamp":1735689600}]}' ;;
  show:--json) printf '%s\n' '{"hash":"a","changes":[{"path":"pkg/worker.go"}]}' ;;
  *) exit 1 ;;
esac`)
	fn := analyzeGraftFixture(t, root, idx)
	if fn.Commits != 1 || fn.Authors != 1 || fn.SemanticDrift != 0 {
		t.Fatalf("Work hotspot = %+v, want native churn with drift omitted", fn)
	}
}

func TestGraftSince(t *testing.T) {
	now := time.Date(2025, 3, 15, 12, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		input string
		want  time.Time
	}{
		{"", time.Time{}},
		{"2024-01-01", time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC)},
		{"90d", now.AddDate(0, 0, -90)},
		{"2 weeks ago", now.AddDate(0, 0, -14)},
		{"6m", now.AddDate(0, -6, 0)},
		{"1y", now.AddDate(-1, 0, 0)},
	} {
		if got, err := graftSince(tc.input, now); err != nil || !got.Equal(tc.want) {
			t.Errorf("graftSince(%q) = %s, %v, want %s", tc.input, got, err, tc.want)
		}
	}
}

func TestGraftHistoryRequiresMarker(t *testing.T) {
	root, _ := graftHotspotFixture(t)
	if err := os.Remove(filepath.Join(root, ".graft")); err != nil {
		t.Fatal(err)
	}
	writeGraftMock(t, `exit 1`)
	if got, err := readGraftHistory(root, ""); got != nil || err != nil {
		t.Fatalf("readGraftHistory without .graft = %+v, %v", got, err)
	}
}

func writeGraftMock(t *testing.T, script string) string {
	t.Helper()
	bin := t.TempDir()
	if script != "" {
		const header = "#!/bin/sh\ntest -d .graft || exit 2\n"
		if err := os.WriteFile(filepath.Join(bin, "graft"), []byte(header+script+"\n"), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", bin)
	return bin
}

func graftHotspotFixture(t *testing.T) (string, *model.Index) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("mock Graft uses a POSIX shell")
	}
	root := t.TempDir()
	for _, dir := range []string{".graft", "pkg"} {
		if err := os.Mkdir(filepath.Join(root, dir), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	const path = "pkg/worker.go"
	if err := os.WriteFile(filepath.Join(root, path), []byte("package worker\n\nfunc Work() {}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	idx := &model.Index{Files: []model.FileSummary{{Path: path, Language: "go", Symbols: []model.Symbol{
		{File: path, Name: "Work", Kind: "function_definition", StartLine: 3, EndLine: 3},
	}}}}
	return root, idx
}

func analyzeGraftFixture(t *testing.T, root string, idx *model.Index) FunctionHotspot {
	t.Helper()
	report, err := Analyze(idx, Options{Root: root, Since: "2024-01-01T00:00:00Z"})
	if err != nil {
		t.Fatal(err)
	}
	if len(report.Functions) != 1 {
		t.Fatalf("expected one function, got %+v", report)
	}
	return report.Functions[0]
}
