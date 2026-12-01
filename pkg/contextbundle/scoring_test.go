package contextbundle

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"m31labs.dev/canopy/pkg/index"
)

func hasReason(reasons []SelectionReason, signal string) (int, bool) {
	for _, r := range reasons {
		if r.Signal == signal {
			return r.Points, true
		}
	}
	return 0, false
}

func TestScoring_BM25FieldsIDFReceiverSignatureDocstring(t *testing.T) {
	t.Parallel()
	// Four candidates where "handle" is common across all of them, while "jwt"
	// only appears in one candidate's docstring/signature and "backoff" only in
	// one candidate's receiver/signature.
	candidates := []*candidateItem{
		{
			ID:         "c1",
			Path:       "auth/verify.go",
			Name:       "Handle",
			Receiver:   "v *TokenVerifier",
			Signature:  "func (v *TokenVerifier) Handle(jwtToken string) error",
			DocComment: "Validates signed JWT bearer credentials and checks expiry.",
		},
		{
			ID:         "c2",
			Path:       "net/retry.go",
			Name:       "Handle",
			Receiver:   "r *ExponentialBackoff",
			Signature:  "func (r *ExponentialBackoff) Handle(attempt int) time.Duration",
			DocComment: "Computes jittered retry delay.",
		},
		{
			ID:         "c3",
			Path:       "http/mux.go",
			Name:       "Handle",
			Signature:  "func Handle(w ResponseWriter, r *Request)",
			DocComment: "Dispatches incoming HTTP requests.",
		},
		{
			ID:         "c4",
			Path:       "misc/noop.go",
			Name:       "Handle",
			Signature:  "func Handle()",
			DocComment: "Generic placeholder handler.",
		},
	}

	req := Request{
		Intent: TaskIntent{
			OriginalRequest: "handle jwt credentials",
		},
	}
	scoreCandidates(candidates, nil, req)

	if candidates[0].Score <= candidates[2].Score || candidates[0].Score <= candidates[3].Score {
		t.Fatalf("expected JWT docstring/signature match (%d) to outrank generic Handle (%d, %d)",
			candidates[0].Score, candidates[2].Score, candidates[3].Score)
	}
	pts0, ok0 := hasReason(candidates[0].Reasons, "task_term_match")
	pts3, ok3 := hasReason(candidates[3].Reasons, "task_term_match")
	if !ok0 || !ok3 || pts0 <= pts3 {
		t.Fatalf("expected BM25 task_term_match for jwt candidate (%d) > generic Handle (%d)", pts0, pts3)
	}

	// Receiver match test: querying "exponential backoff" must strongly favor c2
	// even though Name is identical ("Handle") across all candidates.
	for _, c := range candidates {
		c.Flags.TaskTermMatch = 0
		c.Score = 0
		c.Reasons = nil
	}
	scoreCandidates(candidates, nil, Request{
		Intent: TaskIntent{OriginalRequest: "exponential backoff retry"},
	})
	if candidates[1].Score <= candidates[0].Score || candidates[1].Score <= candidates[2].Score {
		t.Fatalf("expected receiver/doc match c2 (%d) to beat c1 (%d) and c3 (%d)",
			candidates[1].Score, candidates[0].Score, candidates[2].Score)
	}
}

func TestScoring_HighRiskPercentileWired(t *testing.T) {
	dir := t.TempDir()
	// Build a file with one complex function and 10 trivial functions so the
	// complex function sits in the >= 0.90 risk percentile.
	var sb strings.Builder
	sb.WriteString("package riskdemo\n\n")
	sb.WriteString(`// CriticalRouter performs complex multi-branch dispatch.
func CriticalRouter(a, b, c int, flag bool) int {
	if a > 0 && flag {
		for i := 0; i < b; i++ {
			if i%2 == 0 || c > 0 {
				switch i {
				case 1:
					a += c
				case 2:
					a -= c
				default:
					a++
				}
			}
		}
	}
	return a + trivial1() + trivial2()
}
`)
	for i := 1; i <= 10; i++ {
		sb.WriteString("func trivial" + itoa(i) + "() int { return " + itoa(i) + " }\n")
	}
	if err := os.WriteFile(filepath.Join(dir, "router.go"), []byte(sb.String()), 0o644); err != nil {
		t.Fatal(err)
	}

	idx, err := index.NewBuilder().BuildPath(dir)
	if err != nil {
		t.Fatalf("BuildPath: %v", err)
	}
	snap := Snapshot{Kind: "imported", ID: "snap_risk_test", Root: dir}
	svc := newTestService(idx, snap, PlainRenderer{})

	res, err := svc.Build(context.Background(), Request{
		Root: dir,
		Intent: TaskIntent{
			Kind:         TaskImplement,
			ChangedPaths: []string{"router.go"},
		},
		Budget: Budget{TotalTokens: 4000},
	})
	if err != nil {
		t.Fatalf("Build: %v", err)
	}

	foundHighRisk := false
	for _, item := range res.Manifest.Items {
		if pts, ok := hasReason(item.SelectionReasons, "high_risk_percentile_ge_0_90"); ok && pts == scoreHighRiskPercentile {
			foundHighRisk = true
			break
		}
	}
	if !foundHighRisk {
		t.Fatalf("expected high_risk_percentile_ge_0_90 signal on complex function, items=%+v", res.Manifest.Items)
	}
}

func TestScoring_UnchangedReceiptPenaltyWired(t *testing.T) {
	dir := t.TempDir()
	src := `package sample

func Entry() {
	Helper()
}

func Helper() {}
`
	if err := os.WriteFile(filepath.Join(dir, "main.go"), []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}
	idx, err := index.NewBuilder().BuildPath(dir)
	if err != nil {
		t.Fatalf("BuildPath: %v", err)
	}
	snap := Snapshot{Kind: "imported", ID: "snap_receipt_penalty", Root: dir}
	store := NewMemoryReceiptStore(16)
	svc := NewService(
		staticIndexProvider{idx: idx, snapshot: snap},
		PlainRenderer{},
		WithReceiptStore(store),
	)

	req1 := Request{
		Root: dir,
		Intent: TaskIntent{
			Kind:  TaskImplement,
			Focus: []Selector{{File: "main.go", Symbol: "Entry", Required: true}},
		},
		Budget: Budget{TotalTokens: 2000},
	}
	first, err := svc.Build(context.Background(), req1)
	if err != nil {
		t.Fatalf("first Build: %v", err)
	}
	if first.Receipt.ID == "" {
		t.Fatal("expected non-empty receipt ID")
	}

	// Second call passes first.Receipt.ID in PreviousReceipts against the same snapshot:
	// optional callee Helper (unchanged) must receive unchanged_since_previous_receipt (-1500),
	// while required Entry must NOT be penalized.
	req2 := req1
	req2.PreviousReceipts = []ReceiptRef{{ID: first.Receipt.ID}}
	second, err := svc.Build(context.Background(), req2)
	if err != nil {
		t.Fatalf("second Build: %v", err)
	}

	penalizedHelper := false
	for _, item := range second.Manifest.Items {
		if item.Path == "main.go" && !item.Required {
			if pts, ok := hasReason(item.SelectionReasons, "unchanged_since_previous_receipt"); ok && pts == scoreUnchangedPenalty {
				penalizedHelper = true
			}
		}
		if item.Required {
			if _, ok := hasReason(item.SelectionReasons, "unchanged_since_previous_receipt"); ok {
				t.Fatalf("required item should not receive unchanged penalty: %+v", item)
			}
		}
	}
	if !penalizedHelper {
		t.Fatalf("expected optional unchanged Helper to receive unchanged_since_previous_receipt (-1500), items=%+v", second.Manifest.Items)
	}
}

func TestScoring_RecentlyEditedGitHintWired(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git binary unavailable")
	}
	dir := t.TempDir()
	runGitCmd := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(),
			"GIT_AUTHOR_NAME=Test",
			"GIT_AUTHOR_EMAIL=test@example.com",
			"GIT_COMMITTER_NAME=Test",
			"GIT_COMMITTER_EMAIL=test@example.com",
		)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, string(out))
		}
	}

	runGitCmd("init")
	if err := os.WriteFile(filepath.Join(dir, "stable.go"), []byte("package sample\n\nfunc Stable() {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGitCmd("add", ".")
	runGitCmd("commit", "-m", "init")

	// Create an uncommitted edited file so git status flags it as recently edited.
	if err := os.WriteFile(filepath.Join(dir, "hot.go"), []byte("package sample\n\nfunc Hot() {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	mgr := NewWorkspaceManager()
	svc := NewService(mgr, PlainRenderer{})
	res, err := svc.Build(context.Background(), Request{
		Root: dir,
		Intent: TaskIntent{
			Kind: TaskExplore,
			Focus: []Selector{
				{File: "hot.go", Symbol: "Hot", Required: true},
			},
		},
		Budget: Budget{TotalTokens: 2000},
	})
	if err != nil {
		t.Fatalf("Build: %v", err)
	}

	foundRecent := false
	for _, item := range res.Manifest.Items {
		if item.Path == "hot.go" {
			if pts, ok := hasReason(item.SelectionReasons, "recently_edited"); ok && pts == scoreRecentlyEdited {
				foundRecent = true
			}
		}
	}
	if !foundRecent {
		t.Fatalf("expected recently_edited (+300) signal for dirty git file hot.go, items=%+v", res.Manifest.Items)
	}
}
