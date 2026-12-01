package refactor

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"m31labs.dev/canopy/pkg/index"
	"m31labs.dev/canopy/pkg/query"
)

func TestTreeSitterRename_DoesNotCorruptUnrelatedReceiverMethods(t *testing.T) {
	dir := t.TempDir()
	src := `class Worker {
  Run() {
    this.Run();
  }
}

class Scheduler {
  Run() {
    this.Run();
  }
}

function driver() {
  const w = new Worker();
  w.Run();
  const s = new Scheduler();
  s.Run();
}
`
	filePath := filepath.Join(dir, "app.ts")
	if err := os.WriteFile(filePath, []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}

	idx, err := index.NewBuilder().BuildPath(dir)
	if err != nil {
		t.Fatalf("BuildPath: %v", err)
	}
	selector, err := query.ParseSelector("method_definition[name=/^Run$/,receiver=/^Worker$/]")
	if err != nil {
		t.Fatalf("ParseSelector: %v", err)
	}

	// Dry-run first: must produce structured unified diff without mutating file.
	dry, err := RenameDeclarations(idx, selector, "Execute", Options{
		Write:           false,
		UpdateCallsites: true,
		Engine:          "treesitter",
	})
	if err != nil {
		t.Fatalf("dry-run RenameDeclarations: %v", err)
	}
	if dry.AppliedEdits != 0 || dry.ChangedFiles != 0 {
		t.Fatalf("dry run must not write files: %+v", dry)
	}
	if len(dry.Diffs) != 1 || len(dry.Diffs[0].Hunks) == 0 {
		t.Fatalf("expected structured diff preview in dry-run report, got %+v", dry.Diffs)
	}
	preview := dry.FormatDiff()
	if !strings.Contains(preview, "--- a/app.ts") || !strings.Contains(preview, "+  Execute() {") || !strings.Contains(preview, "+  w.Execute();") {
		t.Fatalf("unexpected dry-run diff preview:\n%s", preview)
	}
	if strings.Contains(preview, "+  s.Execute();") {
		t.Fatalf("dry-run diff must NOT rename unrelated Scheduler.Run call:\n%s", preview)
	}

	// Apply with Write: true.
	report, err := RenameDeclarations(idx, selector, "Execute", Options{
		Write:           true,
		UpdateCallsites: true,
		Engine:          "treesitter",
	})
	if err != nil {
		t.Fatalf("write RenameDeclarations: %v", err)
	}
	if report.AppliedEdits != 3 {
		t.Fatalf("expected exactly 3 edits (Worker.Run decl, Worker this.Run, w.Run), got %d: %+v", report.AppliedEdits, report.Edits)
	}

	gotBytes, err := os.ReadFile(filePath)
	if err != nil {
		t.Fatal(err)
	}
	got := string(gotBytes)

	wantSubstrings := []string{
		"class Worker {\n  Execute() {\n    this.Execute();",
		"class Scheduler {\n  Run() {\n    this.Run();",
		"w.Execute();",
		"s.Run();",
	}
	for _, want := range wantSubstrings {
		if !strings.Contains(got, want) {
			t.Errorf("expected %q in updated file, got:\n%s", want, got)
		}
	}
}

func TestTreeSitterRename_FunctionDoesNotRenameMethodOrUnimportedSibling(t *testing.T) {
	dir := t.TempDir()
	files := map[string]string{
		"io.js": `export function Close() {}
`,
		"consumer.js": `import { Close } from "./io";

function cleanup(conn) {
  Close();
  conn.Close();
}
`,
		"other.js": `function Close() {}

function localOnly() {
  Close();
}
`,
	}
	for name, content := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	idx, err := index.NewBuilder().BuildPath(dir)
	if err != nil {
		t.Fatalf("BuildPath: %v", err)
	}
	selector, err := query.ParseSelector("function_definition[file=/^io\\.js$/,name=/^Close$/]")
	if err != nil {
		t.Fatalf("ParseSelector: %v", err)
	}

	report, err := RenameDeclarations(idx, selector, "Shutdown", Options{
		Write:           true,
		UpdateCallsites: true,
		Engine:          "treesitter",
	})
	if err != nil {
		t.Fatalf("RenameDeclarations: %v", err)
	}
	if report.AppliedEdits != 2 {
		t.Fatalf("expected 2 edits (io.js decl + consumer.js bare Close()), got %d: %+v", report.AppliedEdits, report.Edits)
	}

	consumerBytes, _ := os.ReadFile(filepath.Join(dir, "consumer.js"))
	consumer := string(consumerBytes)
	if !strings.Contains(consumer, "Shutdown();") {
		t.Errorf("expected imported Close() call to be renamed in consumer.js:\n%s", consumer)
	}
	if !strings.Contains(consumer, "conn.Close();") {
		t.Errorf("conn.Close() method call must NOT be renamed in consumer.js:\n%s", consumer)
	}

	otherBytes, _ := os.ReadFile(filepath.Join(dir, "other.js"))
	other := string(otherBytes)
	if strings.Contains(other, "Shutdown") {
		t.Errorf("unimported sibling other.js must NOT be mutated:\n%s", other)
	}
}

func TestTreeSitterRename_CrossPackageVerifiesImportQualifier(t *testing.T) {
	dir := t.TempDir()
	files := map[string]string{
		"pkg_a/ops.py": `def Run():
    return 1
`,
		"pkg_b/use.py": `import pkg_a.ops as ops

def caller():
    return ops.Run()
`,
		"pkg_c/unrelated.py": `def Run():
    return 2

def caller(other):
    Run()
    other.Run()
`,
	}
	for rel, content := range files {
		full := filepath.Join(dir, rel)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	idx, err := index.NewBuilder().BuildPath(dir)
	if err != nil {
		t.Fatalf("BuildPath: %v", err)
	}
	selector, err := query.ParseSelector("function_definition[file=/^pkg_a\\/ops\\.py$/,name=/^Run$/]")
	if err != nil {
		t.Fatalf("ParseSelector: %v", err)
	}

	report, err := RenameDeclarations(idx, selector, "Execute", Options{
		Write:                 true,
		UpdateCallsites:       true,
		CrossPackageCallsites: true,
		Engine:                "treesitter",
	})
	if err != nil {
		t.Fatalf("RenameDeclarations: %v", err)
	}
	if report.AppliedEdits != 2 {
		t.Fatalf("expected 2 edits (pkg_a/ops.py decl + pkg_b/use.py ops.Run), got %d: %+v", report.AppliedEdits, report.Edits)
	}

	useBytes, _ := os.ReadFile(filepath.Join(dir, "pkg_b/use.py"))
	if !strings.Contains(string(useBytes), "ops.Execute()") {
		t.Errorf("expected qualified imported ops.Run() to rename in pkg_b/use.py:\n%s", string(useBytes))
	}

	unrelatedBytes, _ := os.ReadFile(filepath.Join(dir, "pkg_c/unrelated.py"))
	if strings.Contains(string(unrelatedBytes), "Execute") {
		t.Errorf("unrelated package pkg_c/unrelated.py must NOT be corrupted:\n%s", string(unrelatedBytes))
	}
}

func TestRenameDeclarations_DryRunIncludesStructuredDiffForGoEngine(t *testing.T) {
	dir := t.TempDir()
	src := `package sample

func OldName() {}

func Use() {
	OldName()
}
`
	if err := os.WriteFile(filepath.Join(dir, "main.go"), []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}
	idx, err := index.NewBuilder().BuildPath(dir)
	if err != nil {
		t.Fatalf("BuildPath: %v", err)
	}
	selector, err := query.ParseSelector("function_definition[name=/^OldName$/]")
	if err != nil {
		t.Fatalf("ParseSelector: %v", err)
	}

	report, err := RenameDeclarations(idx, selector, "NewName", Options{
		Write:           false,
		UpdateCallsites: true,
	})
	if err != nil {
		t.Fatalf("RenameDeclarations: %v", err)
	}
	if len(report.Diffs) != 1 {
		t.Fatalf("expected 1 file diff in dry-run Go report, got %d", len(report.Diffs))
	}
	diff := report.FormatDiff()
	if !strings.Contains(diff, "-func OldName() {}") || !strings.Contains(diff, "+func NewName() {}") || !strings.Contains(diff, "+\tNewName()") {
		t.Fatalf("unexpected Go dry-run diff:\n%s", diff)
	}
}
