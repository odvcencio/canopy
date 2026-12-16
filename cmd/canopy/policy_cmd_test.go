package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func runPolicyCmdCapture(cmdArgs []string) (string, error) {
	cmd := newPolicyCmd()
	cmd.SilenceUsage = true
	cmd.SilenceErrors = true
	cmd.SetArgs(cmdArgs)

	origStdout := os.Stdout
	r, w, err := os.Pipe()
	if err != nil {
		return "", err
	}
	os.Stdout = w
	execErr := cmd.Execute()
	_ = w.Close()
	os.Stdout = origStdout

	var buf bytes.Buffer
	_, _ = buf.ReadFrom(r)
	return buf.String(), execErr
}

func TestAnalyzePolicyCmdPassFailAndFormats(t *testing.T) {
	tmpDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(tmpDir, "go.mod"), []byte("module example.com/poltest\n\ngo 1.24\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(tmpDir, "app.go"), []byte(`package sample

func Compute() int { return 42 }
`), 0o644); err != nil {
		t.Fatal(err)
	}

	// Passing check (no gates triggered)
	rawPass, err := runPolicyCmdCapture([]string{"--no-cache", "--json", tmpDir})
	if err != nil {
		t.Fatalf("expected policy pass, got err=%v output=%s", err, rawPass)
	}
	var passRes policyCLIResult
	if err := json.Unmarshal([]byte(rawPass), &passRes); err != nil {
		t.Fatalf("unmarshal pass json: %v", err)
	}
	if !passRes.Passed {
		t.Fatalf("expected Passed=true, got %+v", passRes)
	}

	// Failing check: require min coverage 0.90 when Compute has no test -> exitCodeError 3
	rawFail, failErr := runPolicyCmdCapture([]string{"--no-cache", "--json", "--min-coverage", "0.9", tmpDir})
	if failErr == nil {
		t.Fatalf("expected policy failure error, output=%s", rawFail)
	}
	var exitErr exitCodeError
	if !errors.As(failErr, &exitErr) || exitErr.ExitCode() != 3 {
		t.Fatalf("expected exitCodeError(3), got %T %v", failErr, failErr)
	}
	var failRes policyCLIResult
	if err := json.Unmarshal([]byte(rawFail), &failRes); err != nil {
		t.Fatalf("unmarshal fail json: %v", err)
	}
	if failRes.Passed || len(failRes.Findings) == 0 {
		t.Fatalf("expected Passed=false with findings, got %+v", failRes)
	}

	// SARIF format also reports exit code 3 on violation and valid SARIF JSON
	rawSARIF, sarifErr := runPolicyCmdCapture([]string{"--no-cache", "--format", "sarif", "--min-coverage", "0.9", tmpDir})
	if !errors.As(sarifErr, &exitErr) || exitErr.ExitCode() != 3 {
		t.Fatalf("expected sarif exitCodeError(3), got %T %v", sarifErr, sarifErr)
	}
	if !strings.Contains(rawSARIF, `"runs"`) {
		t.Fatalf("expected SARIF runs payload, got:\n%s", rawSARIF)
	}
}
