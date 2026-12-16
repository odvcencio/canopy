package vcs

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"m31labs.dev/canopy/pkg/scope"
)

func TestParseGitBlame(t *testing.T) {
	// Minimal git blame --porcelain output
	porcelain := `abc123def456789012345678901234567890abcd 1 1 1
author Alice
author-mail <alice@example.com>
author-time 1710000000
author-tz +0000
committer Alice
committer-mail <alice@example.com>
committer-time 1710000000
committer-tz +0000
summary initial commit
filename main.go
	package main
def456789012345678901234567890abcdef1234 2 2 1
author Bob
author-mail <bob@example.com>
author-time 1710100000
author-tz +0000
committer Bob
committer-mail <bob@example.com>
committer-time 1710100000
committer-tz +0000
summary add function
filename main.go
	func Hello() {}
`

	result, err := parseGitBlame([]byte(porcelain))
	if err != nil {
		t.Fatalf("parseGitBlame error: %v", err)
	}

	if len(result) != 2 {
		t.Fatalf("expected 2 entries, got %d", len(result))
	}

	e1, ok := result[1]
	if !ok {
		t.Fatal("missing entry for line 1")
	}
	if e1.Author != "Alice" {
		t.Errorf("line 1 author = %q, want Alice", e1.Author)
	}
	if e1.Commit != "abc123def456789012345678901234567890abcd" {
		t.Errorf("line 1 commit = %q", e1.Commit)
	}

	e2, ok := result[2]
	if !ok {
		t.Fatal("missing entry for line 2")
	}
	if e2.Author != "Bob" {
		t.Errorf("line 2 author = %q, want Bob", e2.Author)
	}
}

func TestDetectNoVCS(t *testing.T) {
	dir := t.TempDir()
	f := Detect(dir)
	if f != nil {
		t.Error("expected nil Feed for directory without VCS")
	}
}

func TestFeedName(t *testing.T) {
	f := &Feed{vcsType: "git"}
	if f.Name() != "vcs" {
		t.Errorf("Name() = %q, want vcs", f.Name())
	}
	if f.Priority() != 50 {
		t.Errorf("Priority() = %d, want 50", f.Priority())
	}
	if !f.Supports("go") {
		t.Error("should support all languages")
	}
}

func TestFeedSkipsNoScope(t *testing.T) {
	graph := scope.NewGraph()
	f := &Feed{vcsType: "git", vcsRoot: "/tmp"}
	err := f.Feed(graph, "nonexistent.go", nil, nil)
	if err != nil {
		t.Errorf("expected nil error for missing scope, got %v", err)
	}
}

func TestParseGraftBlame(t *testing.T) {
	entries, err := parseGraftBlame([]byte(`[
		{"start_line":2,"end_line":4,"author":"Alice","commit":"abc","timestamp":1710000000,"entity_key":"decl:function_definition::Hello:0"},
		{"start_line":6,"author":"Bob","commit":"def","timestamp":"2024-03-10T00:00:00Z","entity_key":"decl:function_definition::Bye:0"}
	]`))
	if err != nil || len(entries) != 2 {
		t.Fatalf("parseGraftBlame: %+v, %v", entries, err)
	}
	entry := graftSpanMatch(scope.Definition{Name: "Hello", Loc: scope.Location{StartLine: 3}}, entries)
	if entry == nil || entry.Author != "Alice" || entry.Commit != "abc" ||
		entry.EntityKey != "decl:function_definition::Hello:0" || jsonTimestamp(entry.Timestamp) != "1710000000" {
		t.Fatalf("line 3 blame = %+v", entry)
	}
	if got := jsonTimestamp(entries[1].Timestamp); got != "2024-03-10T00:00:00Z" {
		t.Fatalf("string timestamp = %q", got)
	}
	if entry := graftSpanMatch(scope.Definition{Name: "Unknown", Loc: scope.Location{StartLine: 3}}, entries); entry != nil {
		t.Fatalf("unrelated definition received blame %+v", entry)
	}
	for _, invalid := range []string{`{broken`, `{}`, `{"entities":[]}`, `[{"entity_key":"key"}]`} {
		if _, err := parseGraftBlame([]byte(invalid)); err == nil {
			t.Errorf("accepted invalid blame %s", invalid)
		}
	}
}

func TestFeedGraftBlame(t *testing.T) {
	root, bin, graph, defs := blameFixture(t)
	writeExecutable(t, bin, "graft", `#!/bin/sh
[ -f 'source file.go' ] || exit 1
if [ "$1" = blame ] && [ "$2" = --json ] && [ "$3" = 'source file.go' ]; then
  /bin/cat <<'JSON'
{"schemaVersion":1,"path":"source file.go","entities":[
  {"entityKey":"decl:function_definition::Hello:0","author":"Alice","commitHash":"abc"},
  {"entityKey":"decl:function_declaration::Bye:func Bye() int:0","author":"Alice","commitHash":"abc"},
  {"entityKey":"decl:function_definition::Other:0","author":"Someone","commitHash":"def"},
  {"entityKey":"decl:function_definition::Other:1","author":"Someone else","commitHash":"ghi"}
]}
JSON
elif [ "$1" = show ] && [ "$2" = --json ] && [ "$3" = -- ] && [ "$4" = abc ]; then
  printf '%s\n' show >> show-calls
  printf '%s\n' '{"timestamp":1710000000}'
else
  exit 1
fi
`)
	feed := Detect(root)
	if feed == nil || feed.vcsType != "graft" {
		t.Fatalf("Detect(%q) = %+v", root, feed)
	}
	if err := feed.Feed(graph, "source file.go", nil, nil); err != nil {
		t.Fatal(err)
	}
	keys := []string{"decl:function_definition::Hello:0", "decl:function_declaration::Bye:func Bye() int:0"}
	for i, def := range defs[:2] {
		assertBlame(t, def, map[string]string{
			"vcs.last_author": "Alice", "vcs.last_commit": "abc", "vcs.last_modified": "1710000000",
			"vcs.type": "graft", "vcs.entity_key": keys[i],
		})
	}
	if defs[2].Metadata != nil || defs[3].Metadata != nil {
		t.Fatalf("ambiguous declarations received blame: %+v %+v", defs[2].Metadata, defs[3].Metadata)
	}
	if calls, err := os.ReadFile(filepath.Join(root, "show-calls")); err != nil || string(calls) != "show\n" {
		t.Fatalf("expected one timestamp lookup per commit, got %q, %v", calls, err)
	}
}

func TestFeedGraftFallsBackToGit(t *testing.T) {
	git, err := exec.LookPath("git")
	if err != nil {
		t.Skip("git not installed")
	}
	for _, tc := range []struct{ name, script string }{
		{name: "missing"},
		{name: "command error", script: "#!/bin/sh\nexit 1\n"},
		{name: "invalid JSON", script: "#!/bin/sh\nprintf '%s\\n' '{broken'\n"},
		{name: "no attribution", script: "#!/bin/sh\nprintf '%s\\n' '{\"entities\":[]}'\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root, bin, graph, defs := blameFixture(t)
			if tc.script != "" {
				writeExecutable(t, bin, "graft", tc.script)
			}
			if err := os.Symlink(git, filepath.Join(bin, "git")); err != nil {
				t.Fatal(err)
			}
			t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
			t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
			t.Setenv("GIT_AUTHOR_DATE", "2024-03-09T16:00:00Z")
			t.Setenv("GIT_COMMITTER_DATE", "2024-03-09T16:00:00Z")
			runGit := func(args ...string) string {
				t.Helper()
				cmd := exec.Command(git, args...)
				cmd.Dir = root
				out, err := cmd.CombinedOutput()
				if err != nil {
					t.Fatalf("git %v: %s (%v)", args, out, err)
				}
				return string(out)
			}
			runGit("init", "--quiet")
			runGit("add", "--", "source file.go")
			runGit("-c", "user.name=Git Author", "-c", "user.email=git@example.test", "commit", "--quiet", "-m", "fixture")
			commit := strings.TrimSpace(runGit("rev-parse", "HEAD"))
			if err := Detect(root).Feed(graph, "source file.go", nil, nil); err != nil {
				t.Fatal(err)
			}
			for _, def := range defs {
				assertBlame(t, def, map[string]string{
					"vcs.last_author": "Git Author", "vcs.last_commit": commit,
					"vcs.last_modified": "1710000000", "vcs.type": "git",
				})
			}
		})
	}
}

func blameFixture(t *testing.T) (string, string, *scope.Graph, []scope.Definition) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("mock Graft CLI requires a POSIX shell")
	}
	root, bin := t.TempDir(), t.TempDir()
	t.Setenv("PATH", bin)
	if err := os.Mkdir(filepath.Join(root, ".graft"), 0o700); err != nil {
		t.Fatal(err)
	}
	const file = "source file.go"
	const source = "package test\nfunc Hello() {}\nfunc Bye() {}\nfunc Other() {}\nfunc Other() {}\n"
	if err := os.WriteFile(filepath.Join(root, file), []byte(source), 0o600); err != nil {
		t.Fatal(err)
	}
	graph := scope.NewGraph()
	fs := scope.NewScope(scope.ScopeFile, nil)
	for i, name := range []string{"Hello", "Bye", "Other", "Other"} {
		fs.AddDef(scope.Definition{Name: name, Kind: scope.DefFunction, Loc: scope.Location{File: file, StartLine: i + 2}})
	}
	graph.AddFileScope(file, fs)
	return root, bin, graph, fs.Defs
}

func TestGitBlameTimeout(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("mock git CLI requires a POSIX shell")
	}
	if _, err := os.Stat("/bin/sleep"); err != nil {
		t.Skip("/bin/sleep not available")
	}
	root, bin := t.TempDir(), t.TempDir()
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	writeExecutable(t, bin, "git", "#!/bin/sh\nexec /bin/sleep 30\n")
	old := vcsCommandTimeout
	vcsCommandTimeout = 200 * time.Millisecond
	t.Cleanup(func() { vcsCommandTimeout = old })

	start := time.Now()
	f := &Feed{vcsType: "git", vcsRoot: root}
	if _, err := f.gitBlame("source.go"); err == nil {
		t.Fatal("expected gitBlame to fail on hung git")
	}
	if elapsed := time.Since(start); elapsed > 10*time.Second {
		t.Fatalf("gitBlame took %v; timeout not enforced", elapsed)
	}
}

func writeExecutable(t *testing.T, bin, name, script string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(bin, name), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
}

func assertBlame(t *testing.T, def scope.Definition, want map[string]string) {
	t.Helper()
	if len(def.Metadata) != len(want) {
		t.Errorf("%s metadata = %+v, want %+v", def.Name, def.Metadata, want)
	}
	for key, value := range want {
		if def.Metadata[key] != value {
			t.Errorf("%s %s = %v, want %q", def.Name, key, def.Metadata[key], value)
		}
	}
}
