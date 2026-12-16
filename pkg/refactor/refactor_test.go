package refactor

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"m31labs.dev/canopy/pkg/index"
	"m31labs.dev/canopy/pkg/model"
	"m31labs.dev/canopy/pkg/query"
)

func TestRenameDeclarations_DryRun(t *testing.T) {
	tmpDir := t.TempDir()
	sourcePath := filepath.Join(tmpDir, "main.go")
	source := `package sample

func OldName() {}
`
	if err := os.WriteFile(sourcePath, []byte(source), 0o644); err != nil {
		t.Fatalf("WriteFile failed: %v", err)
	}

	idx, err := index.NewBuilder().BuildPath(tmpDir)
	if err != nil {
		t.Fatalf("BuildPath returned error: %v", err)
	}
	selector, err := query.ParseSelector("function_definition[name=/^OldName$/]")
	if err != nil {
		t.Fatalf("ParseSelector returned error: %v", err)
	}

	report, err := RenameDeclarations(idx, selector, "NewName", Options{})
	if err != nil {
		t.Fatalf("RenameDeclarations returned error: %v", err)
	}
	if report.PlannedEdits != 1 {
		t.Fatalf("expected 1 planned edit, got %d", report.PlannedEdits)
	}
	if report.AppliedEdits != 0 || report.ChangedFiles != 0 {
		t.Fatalf("dry run should not apply edits: %+v", report)
	}

	after, err := os.ReadFile(sourcePath)
	if err != nil {
		t.Fatalf("ReadFile failed: %v", err)
	}
	if !strings.Contains(string(after), "OldName") {
		t.Fatalf("dry run should not mutate file, got:\n%s", string(after))
	}
}

func TestRenameDeclarations_Write(t *testing.T) {
	tmpDir := t.TempDir()
	sourcePath := filepath.Join(tmpDir, "main.go")
	source := `package sample

type OldType struct{}

func OldName() {}
`
	if err := os.WriteFile(sourcePath, []byte(source), 0o644); err != nil {
		t.Fatalf("WriteFile failed: %v", err)
	}

	idx, err := index.NewBuilder().BuildPath(tmpDir)
	if err != nil {
		t.Fatalf("BuildPath returned error: %v", err)
	}
	selector, err := query.ParseSelector("*[name=/^Old(Name|Type)$/]")
	if err != nil {
		t.Fatalf("ParseSelector returned error: %v", err)
	}

	report, err := RenameDeclarations(idx, selector, "Renamed", Options{Write: true})
	if err != nil {
		t.Fatalf("RenameDeclarations returned error: %v", err)
	}
	if report.AppliedEdits != 2 {
		t.Fatalf("expected 2 applied edits, got %d", report.AppliedEdits)
	}
	if report.ChangedFiles != 1 {
		t.Fatalf("expected 1 changed file, got %d", report.ChangedFiles)
	}

	after, err := os.ReadFile(sourcePath)
	if err != nil {
		t.Fatalf("ReadFile failed: %v", err)
	}
	text := string(after)
	if !strings.Contains(text, "type Renamed struct{}") {
		t.Fatalf("expected type rename, got:\n%s", text)
	}
	if !strings.Contains(text, "func Renamed() {}") {
		t.Fatalf("expected function rename, got:\n%s", text)
	}
}

func TestRenameDeclarations_WriteCallsites(t *testing.T) {
	tmpDir := t.TempDir()
	defPath := filepath.Join(tmpDir, "a.go")
	usePath := filepath.Join(tmpDir, "b.go")

	defSource := `package sample

func OldName() {}
`
	useSource := `package sample

func Use() {
	OldName()
}
`
	if err := os.WriteFile(defPath, []byte(defSource), 0o644); err != nil {
		t.Fatalf("WriteFile a.go failed: %v", err)
	}
	if err := os.WriteFile(usePath, []byte(useSource), 0o644); err != nil {
		t.Fatalf("WriteFile b.go failed: %v", err)
	}

	idx, err := index.NewBuilder().BuildPath(tmpDir)
	if err != nil {
		t.Fatalf("BuildPath returned error: %v", err)
	}
	selector, err := query.ParseSelector("function_definition[name=/^OldName$/]")
	if err != nil {
		t.Fatalf("ParseSelector returned error: %v", err)
	}

	report, err := RenameDeclarations(idx, selector, "NewName", Options{
		Write:           true,
		UpdateCallsites: true,
	})
	if err != nil {
		t.Fatalf("RenameDeclarations returned error: %v", err)
	}
	if report.AppliedEdits != 2 {
		t.Fatalf("expected declaration + callsite edits, got %d", report.AppliedEdits)
	}
	if report.PlannedUseEdits == 0 {
		t.Fatalf("expected callsite edits to be planned, got %+v", report)
	}

	updatedUse, err := os.ReadFile(usePath)
	if err != nil {
		t.Fatalf("ReadFile b.go failed: %v", err)
	}
	if !strings.Contains(string(updatedUse), "NewName()") {
		t.Fatalf("expected callsite rename, got:\n%s", string(updatedUse))
	}
}

func TestRenameDeclarations_DeclarationsOnly(t *testing.T) {
	tmpDir := t.TempDir()
	defPath := filepath.Join(tmpDir, "a.go")
	usePath := filepath.Join(tmpDir, "b.go")

	defSource := `package sample

func OldName() {}
`
	useSource := `package sample

func Use() {
	OldName()
}
`
	if err := os.WriteFile(defPath, []byte(defSource), 0o644); err != nil {
		t.Fatalf("WriteFile a.go failed: %v", err)
	}
	if err := os.WriteFile(usePath, []byte(useSource), 0o644); err != nil {
		t.Fatalf("WriteFile b.go failed: %v", err)
	}

	idx, err := index.NewBuilder().BuildPath(tmpDir)
	if err != nil {
		t.Fatalf("BuildPath returned error: %v", err)
	}
	selector, err := query.ParseSelector("function_definition[name=/^OldName$/]")
	if err != nil {
		t.Fatalf("ParseSelector returned error: %v", err)
	}

	_, err = RenameDeclarations(idx, selector, "NewName", Options{
		Write:           true,
		UpdateCallsites: false,
	})
	if err != nil {
		t.Fatalf("RenameDeclarations returned error: %v", err)
	}

	updatedUse, err := os.ReadFile(usePath)
	if err != nil {
		t.Fatalf("ReadFile b.go failed: %v", err)
	}
	if strings.Contains(string(updatedUse), "NewName()") {
		t.Fatalf("did not expect callsite rename when callsites disabled, got:\n%s", string(updatedUse))
	}
}

func TestRenameDeclarations_CrossPackageCallsites(t *testing.T) {
	tmpDir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(tmpDir, "lib"), 0o755); err != nil {
		t.Fatalf("MkdirAll lib failed: %v", err)
	}
	if err := os.MkdirAll(filepath.Join(tmpDir, "app"), 0o755); err != nil {
		t.Fatalf("MkdirAll app failed: %v", err)
	}
	if err := os.WriteFile(filepath.Join(tmpDir, "go.mod"), []byte("module sample\n"), 0o644); err != nil {
		t.Fatalf("WriteFile go.mod failed: %v", err)
	}

	libSource := `package lib

func OldName() {}
`
	appSource := `package app

import "sample/lib"

func Use() {
	lib.OldName()
}
`
	libPath := filepath.Join(tmpDir, "lib", "lib.go")
	appPath := filepath.Join(tmpDir, "app", "app.go")
	if err := os.WriteFile(libPath, []byte(libSource), 0o644); err != nil {
		t.Fatalf("WriteFile lib.go failed: %v", err)
	}
	if err := os.WriteFile(appPath, []byte(appSource), 0o644); err != nil {
		t.Fatalf("WriteFile app.go failed: %v", err)
	}

	idx, err := index.NewBuilder().BuildPath(tmpDir)
	if err != nil {
		t.Fatalf("BuildPath returned error: %v", err)
	}
	selector, err := query.ParseSelector("function_definition[name=/^OldName$/]")
	if err != nil {
		t.Fatalf("ParseSelector returned error: %v", err)
	}

	report, err := RenameDeclarations(idx, selector, "NewName", Options{
		Write:                 true,
		UpdateCallsites:       true,
		CrossPackageCallsites: true,
	})
	if err != nil {
		t.Fatalf("RenameDeclarations returned error: %v", err)
	}
	if report.PlannedUseEdits == 0 {
		t.Fatalf("expected cross-package callsite edits, got %+v", report)
	}

	updatedApp, err := os.ReadFile(appPath)
	if err != nil {
		t.Fatalf("ReadFile app.go failed: %v", err)
	}
	if !strings.Contains(string(updatedApp), "lib.NewName()") {
		t.Fatalf("expected cross-package callsite rename, got:\n%s", string(updatedApp))
	}
}

func TestRenameDeclarations_InvalidIdentifier(t *testing.T) {
	_, err := RenameDeclarations(nil, query.Selector{}, "not-valid-name!", Options{})
	if err == nil {
		t.Fatal("expected RenameDeclarations to fail")
	}
}

func TestRenameDeclarations_TreeSitterEngine_JavaScript(t *testing.T) {
	tmpDir := t.TempDir()
	sourcePath := filepath.Join(tmpDir, "main.js")
	source := `function OldName() {}

function Use() {
	OldName()
}
`
	if err := os.WriteFile(sourcePath, []byte(source), 0o644); err != nil {
		t.Fatalf("WriteFile main.js failed: %v", err)
	}

	idx, err := index.NewBuilder().BuildPath(tmpDir)
	if err != nil {
		t.Fatalf("BuildPath returned error: %v", err)
	}
	selector, err := query.ParseSelector("function_definition[name=/^OldName$/]")
	if err != nil {
		t.Fatalf("ParseSelector returned error: %v", err)
	}

	report, err := RenameDeclarations(idx, selector, "NewName", Options{
		Write:           true,
		UpdateCallsites: true,
		Engine:          "treesitter",
	})
	if err != nil {
		t.Fatalf("RenameDeclarations returned error: %v", err)
	}
	if report.Engine != "treesitter" {
		t.Fatalf("expected treesitter engine report, got %q", report.Engine)
	}
	if report.AppliedEdits != 2 {
		t.Fatalf("expected declaration + callsite edits, got %+v", report)
	}

	updated, err := os.ReadFile(sourcePath)
	if err != nil {
		t.Fatalf("ReadFile main.js failed: %v", err)
	}
	text := string(updated)
	if !strings.Contains(text, "function NewName()") {
		t.Fatalf("expected declaration rename, got:\n%s", text)
	}
	if !strings.Contains(text, "NewName()") {
		t.Fatalf("expected callsite rename, got:\n%s", text)
	}
}

func TestWriteFileAtomicPreserveMode_PreservesMode(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "main.go")
	if err := os.WriteFile(path, []byte("old\n"), 0o755); err != nil {
		t.Fatalf("WriteFile failed: %v", err)
	}
	if err := os.Chmod(path, 0o755); err != nil {
		t.Fatalf("Chmod failed: %v", err)
	}

	if err := writeFileAtomicPreserveMode(root, path, []byte("new\n")); err != nil {
		t.Fatalf("writeFileAtomicPreserveMode failed: %v", err)
	}

	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("Stat failed: %v", err)
	}
	if got := info.Mode().Perm(); got != 0o755 {
		t.Fatalf("expected mode 0o755 preserved, got %o", got)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("ReadFile failed: %v", err)
	}
	if string(data) != "new\n" {
		t.Fatalf("expected updated contents, got %q", string(data))
	}

	newPath := filepath.Join(root, "new.go")
	if err := writeFileAtomicPreserveMode(root, newPath, []byte("created\n")); err != nil {
		t.Fatalf("writeFileAtomicPreserveMode for new file failed: %v", err)
	}
	info, err = os.Stat(newPath)
	if err != nil {
		t.Fatalf("Stat new file failed: %v", err)
	}
	if got := info.Mode().Perm(); got != 0o644 {
		t.Fatalf("expected default mode 0o644 for new file, got %o", got)
	}

	entries, err := os.ReadDir(root)
	if err != nil {
		t.Fatalf("ReadDir failed: %v", err)
	}
	if len(entries) != 2 {
		t.Fatalf("expected only the two target files (no temp leftovers), got %d entries", len(entries))
	}
}

func TestWriteFileAtomicPreserveMode_RejectsPathTraversal(t *testing.T) {
	tmpDir := t.TempDir()
	root := filepath.Join(tmpDir, "root")
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatalf("MkdirAll failed: %v", err)
	}

	escapePath := filepath.Join(root, "../../escape")
	_ = os.Remove(escapePath)

	if err := writeFileAtomicPreserveMode(root, root+"/../../escape", []byte("escaped\n")); err == nil {
		t.Fatal("expected ../../escape traversal outside root to be rejected")
	}
	if _, err := os.Stat(escapePath); !os.IsNotExist(err) {
		t.Fatalf("expected no file at escaped path %q, stat err=%v", escapePath, err)
	}

	entries, err := os.ReadDir(root)
	if err != nil {
		t.Fatalf("ReadDir failed: %v", err)
	}
	if len(entries) != 0 {
		t.Fatalf("expected no temp leftovers in root after rejection, got %d entries", len(entries))
	}
}

func TestResolveIndexAbsPath_RejectsTraversal(t *testing.T) {
	root := t.TempDir()
	for _, bad := range []string{"../escape.go", "a/../../escape.go", "/etc/passwd"} {
		if _, err := resolveIndexAbsPath(root, bad); err == nil {
			t.Fatalf("expected %q to be rejected", bad)
		}
	}
	got, err := resolveIndexAbsPath(root, "sub/ok.go")
	if err != nil {
		t.Fatalf("unexpected error for local path: %v", err)
	}
	if want := filepath.Join(root, "sub", "ok.go"); got != want {
		t.Fatalf("resolveIndexAbsPath = %q, want %q", got, want)
	}
}

func TestBuildPackageGroups_RejectsTraversalFilePath(t *testing.T) {
	root := t.TempDir()
	idx := &model.Index{
		Root:  root,
		Files: []model.FileSummary{{Path: "../escape.go", Language: "go"}},
	}
	targets := map[string][]model.Symbol{
		"../escape.go": {{Kind: "function_definition", Name: "X", File: "../escape.go", StartLine: 1}},
	}
	if _, err := buildPackageGroups(idx, targets, false); err == nil {
		t.Fatal("expected traversal file path to be rejected before reading")
	}
}

func TestWriteFileAtomicPreserveMode_RejectsSymlinkedDirEscape(t *testing.T) {
	base := t.TempDir()
	root := filepath.Join(base, "root")
	outside := filepath.Join(base, "outside")
	for _, d := range []string{root, outside} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	link := filepath.Join(root, "linkdir")
	if err := os.Symlink(outside, link); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}

	target := filepath.Join(link, "victim.go")
	if err := writeFileAtomicPreserveMode(root, target, []byte("pwned\n")); err == nil {
		t.Fatal("expected write through symlinked dir escaping root to be rejected")
	}
	if _, err := os.Stat(filepath.Join(outside, "victim.go")); !os.IsNotExist(err) {
		t.Fatalf("expected no file written outside root, stat err=%v", err)
	}

	// A symlinked directory that stays inside root must still be writable.
	inner := filepath.Join(root, "inner")
	if err := os.MkdirAll(inner, 0o755); err != nil {
		t.Fatal(err)
	}
	innerLink := filepath.Join(root, "innerlink")
	if err := os.Symlink(inner, innerLink); err != nil {
		t.Fatalf("symlink inner failed: %v", err)
	}
	if err := writeFileAtomicPreserveMode(root, filepath.Join(innerLink, "ok.go"), []byte("ok\n")); err != nil {
		t.Fatalf("expected in-root symlinked dir write to succeed: %v", err)
	}
}
