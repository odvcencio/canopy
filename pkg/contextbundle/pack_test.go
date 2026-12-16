package contextbundle

import (
	"context"
	"errors"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestBudgetTolerance_Sanitized verifies invalid tolerances fall back to the
// default and oversized tolerances are clamped to 1.0.
func TestBudgetTolerance_Sanitized(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		in   float64
		want float64
	}{
		{"zero", 0, defaultTolerance},
		{"negative", -0.5, defaultTolerance},
		{"nan", math.NaN(), defaultTolerance},
		{"pos_inf", math.Inf(1), defaultTolerance},
		{"neg_inf", math.Inf(-1), defaultTolerance},
		{"valid", 0.05, 0.05},
		{"exactly_one", 1.0, 1.0},
		{"over_one", 5, 1.0},
	}
	for _, tc := range cases {
		if got := budgetTolerance(Budget{Tolerance: tc.in}); got != tc.want {
			t.Errorf("%s: budgetTolerance(%v) = %v, want %v", tc.name, tc.in, got, tc.want)
		}
	}
}

// TestCanonicalRoot_ResolvesSymlinks verifies a symlinked root canonicalizes
// to its target, and a missing path falls back to the cleaned absolute path.
func TestCanonicalRoot_ResolvesSymlinks(t *testing.T) {
	t.Parallel()
	base := t.TempDir()
	target := filepath.Join(base, "target")
	if err := os.Mkdir(target, 0o755); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(base, "link")
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("symlinks unsupported: %v", err)
	}
	got, err := canonicalRoot(link)
	if err != nil {
		t.Fatalf("canonicalRoot(link): %v", err)
	}
	want, err := filepath.EvalSymlinks(target)
	if err != nil {
		t.Fatal(err)
	}
	if got != want {
		t.Fatalf("canonicalRoot(link) = %q, want %q", got, want)
	}

	missing := filepath.Join(base, "missing", "..", "nope")
	got, err = canonicalRoot(missing)
	if err != nil {
		t.Fatalf("canonicalRoot(missing): %v", err)
	}
	if got != filepath.Join(base, "nope") {
		t.Fatalf("canonicalRoot(missing) = %q, want %q", got, filepath.Join(base, "nope"))
	}
}

func TestBuild_RequiredEvidenceExceedsBudget(t *testing.T) {
	dir := t.TempDir()
	writeFixtureFiles(t, dir, map[string]string{
		"main.go": "package sample\n\nfunc Greet(name string) string {\n\treturn \"hi \" + name\n}\n",
	})
	idx := buildFixtureIndex(t, dir)
	snap := Snapshot{Kind: "imported", ID: "snap_overflow", Root: dir}
	svc := newTestService(idx, snap, PlainRenderer{})

	req := Request{
		Root: dir,
		Intent: TaskIntent{
			Kind: TaskImplement,
			Focus: []Selector{
				{File: "main.go", Symbol: "Greet", Required: true},
			},
		},
		Budget: Budget{TotalTokens: 1},
	}

	_, err := svc.Build(context.Background(), req)
	if err == nil {
		t.Fatal("expected an error when required evidence exceeds the budget")
	}
	var target *ErrRequiredEvidenceExceedsBudget
	if !errors.As(err, &target) {
		t.Fatalf("expected *ErrRequiredEvidenceExceedsBudget, got %T: %v", err, err)
	}
	if target.RequestTokens != 1 {
		t.Fatalf("expected RequestTokens=1, got %d", target.RequestTokens)
	}
	if target.MinimumTokens <= target.RequestTokens {
		t.Fatalf("expected MinimumTokens > RequestTokens, got %d vs %d", target.MinimumTokens, target.RequestTokens)
	}
}

func TestBuild_BudgetTolerance(t *testing.T) {
	dir := t.TempDir()
	writeFixtureFiles(t, dir, map[string]string{
		"main.go": `package sample

func Greet(name string) string {
	return formatGreeting(name) + suffix(name) + prefix(name)
}

func formatGreeting(name string) string { return "Hello, " + name }
func suffix(name string) string         { return name + "!" }
func prefix(name string) string         { return "> " + name }
`,
	})
	idx := buildFixtureIndex(t, dir)
	snap := Snapshot{Kind: "imported", ID: "snap_tolerance", Root: dir}
	svc := newTestService(idx, snap, PlainRenderer{})

	req := Request{
		Root: dir,
		Intent: TaskIntent{
			Kind: TaskImplement,
			Focus: []Selector{
				{File: "main.go", Symbol: "Greet", Required: true},
			},
		},
		Budget: Budget{TotalTokens: 40},
	}

	result, err := svc.Build(context.Background(), req)
	if err != nil {
		t.Fatalf("Build: %v", err)
	}

	tolerance := budgetTolerance(req.Budget)
	limit := float64(req.Budget.TotalTokens) * (1 + tolerance)
	if float64(result.Receipt.EstimatedTokens) > limit {
		t.Fatalf("estimated tokens %d exceed budget*%.2f = %.1f", result.Receipt.EstimatedTokens, 1+tolerance, limit)
	}
}

func TestBuild_UnchangedItemReuse(t *testing.T) {
	dir := t.TempDir()
	writeFixtureFiles(t, dir, map[string]string{
		"main.go": "package sample\n\nfunc Greet(name string) string {\n\treturn \"hi \" + name\n}\n",
	})
	idx := buildFixtureIndex(t, dir)
	snap := Snapshot{Kind: "imported", ID: "snap_reuse", Root: dir}
	svc := newTestService(idx, snap, PlainRenderer{})

	req := Request{
		Root: dir,
		Intent: TaskIntent{
			Kind:  TaskImplement,
			Focus: []Selector{{File: "main.go", Symbol: "Greet", Required: true}},
		},
		Budget: Budget{TotalTokens: 2000},
	}

	first, err := svc.Build(context.Background(), req)
	if err != nil {
		t.Fatalf("first Build: %v", err)
	}

	// Same snapshot, no workspace change: the receipt is reusable outright.
	if !ReceiptReusable(first.Receipt, snap) {
		t.Fatal("expected receipt to be reusable against an unchanged snapshot")
	}
	reply := UnchangedReply(first.Receipt)
	if !reply.Unchanged || reply.ReceiptID != first.Receipt.ID {
		t.Fatalf("unexpected unchanged reply: %+v", reply)
	}
	if len(reply.Items) != len(first.Receipt.Items) {
		t.Fatalf("expected %d item ids in reuse reply, got %d", len(first.Receipt.Items), len(reply.Items))
	}

	// A changed snapshot is not reusable outright...
	if ReceiptReusable(first.Receipt, Snapshot{ID: "snap_changed"}) {
		t.Fatal("expected receipt to be non-reusable after snapshot changes")
	}
	// ...but an individual item whose content hash still matches is.
	for _, item := range first.Receipt.Items {
		if !ReceiptItemReusable(item, item.ContentSHA256) {
			t.Fatalf("expected item %s to be reusable by matching content hash", item.ItemID)
		}
		if ReceiptItemReusable(item, "different-hash") {
			t.Fatalf("expected item %s to be non-reusable against a different content hash", item.ItemID)
		}
	}
}

// packTestGroup builds a candidateVariants group with one variant per mode,
// using the production information values and precomputed digests.
func packTestGroup(id string, score int, required bool, modes []ProjectionMode, contents []string) candidateVariants {
	c := &candidateItem{ID: id, Path: id + ".go", Section: SectionFocus, Score: score, Required: required}
	g := candidateVariants{Candidate: c}
	for i, mode := range modes {
		content := []byte(contents[i])
		g.Variants = append(g.Variants, Variant{
			CandidateID:      id,
			Mode:             mode,
			Section:          SectionFocus,
			Content:          content,
			InformationValue: informationValue[mode],
		})
		g.ContentDigests = append(g.ContentDigests, contentDigest(content))
	}
	return g
}

func packTestTokens(groups []candidateVariants) map[string][]int64 {
	tok := defaultTokenizer{}
	out := make(map[string][]int64, len(groups))
	for _, g := range groups {
		estimates := make([]int64, len(g.Variants))
		for j, v := range g.Variants {
			estimates[j] = tok.Estimate(int64(len(v.Content)), v.Content)
		}
		out[g.Candidate.ID] = estimates
	}
	return out
}

// TestRichestUnseenVariant_SelectsFittingVariant verifies the richest
// variant is only chosen when it actually fits the remaining total and
// section budgets; leaner fitting variants win over richer non-fitting ones.
func TestRichestUnseenVariant_SelectsFittingVariant(t *testing.T) {
	t.Parallel()
	g := packTestGroup("c1", 500, false,
		[]ProjectionMode{ProjectionFull, ProjectionBody, ProjectionSignature},
		[]string{strings.Repeat("a", 4000), strings.Repeat("b", 400), strings.Repeat("c", 40)})
	s := &selection{group: &g, levelIdx: -1}
	tokensOf := packTestTokens([]candidateVariants{g}) // 1000, 100, 10 tokens

	idx, _, ok := richestUnseenVariant(s, tokensOf, 950, 1000, map[Section]int64{}, map[Section]int{}, map[string]bool{})
	if !ok || idx != 2 {
		t.Fatalf("richest fitting variant = (%d, ok=%v), want leanest fitting idx 2", idx, ok)
	}

	// A section cap that admits only the leanest variant must also be honored.
	idx, _, ok = richestUnseenVariant(s, tokensOf, 0, 1000,
		map[Section]int64{SectionFocus: 100}, map[Section]int{SectionFocus: 150}, map[string]bool{})
	if !ok || idx != 2 {
		t.Fatalf("section-capped richest fitting variant = (%d, ok=%v), want idx 2", idx, ok)
	}

	// Nothing fits when the remaining budget cannot hold even the leanest.
	if _, _, ok := richestUnseenVariant(s, tokensOf, 995, 1000, map[Section]int64{}, map[Section]int{}, map[string]bool{}); ok {
		t.Fatal("expected no fitting variant with only 5 tokens remaining")
	}
}

// TestPack_UsesPrecomputedContentDigests verifies pack/fit probes consult
// the digests stored on candidateVariants instead of re-hashing content:
// a sentinel precomputed digest marks a variant seen even though its real
// SHA-256 is unseen, and the real hash does not mark it seen.
func TestPack_UsesPrecomputedContentDigests(t *testing.T) {
	t.Parallel()
	g := packTestGroup("c1", 500, false,
		[]ProjectionMode{ProjectionSignature, ProjectionMetadata},
		[]string{"alpha-content", "beta-content"})
	g.ContentDigests = []string{"precomputed-alpha", "precomputed-beta"}
	s := &selection{group: &g, levelIdx: -1}
	tokensOf := packTestTokens([]candidateVariants{g})
	budget := func() (int64, int64, map[Section]int64, map[Section]int) {
		return 0, 1000, map[Section]int64{}, map[Section]int{}
	}

	used, capTotal, usedSection, sectionBudgets := budget()
	idx, _, ok := richestUnseenVariant(s, tokensOf, used, capTotal, usedSection, sectionBudgets, map[string]bool{"precomputed-alpha": true})
	if !ok || idx != 1 {
		t.Fatalf("precomputed digest probe = (%d, ok=%v), want idx 1 (alpha seen via precomputed digest)", idx, ok)
	}
	idx, _, ok = richestUnseenVariant(s, tokensOf, used, capTotal, usedSection, sectionBudgets, map[string]bool{contentDigest([]byte("alpha-content")): true})
	if !ok || idx != 0 {
		t.Fatalf("real-hash probe = (%d, ok=%v), want idx 0 (real hash must not be consulted)", idx, ok)
	}
	if chosen, _, _ := fitVariant(s, 0, tokensOf, used, capTotal, usedSection, sectionBudgets, map[string]bool{"precomputed-alpha": true}); chosen != 1 {
		t.Fatalf("fitVariant with precomputed seen digest = %d, want 1", chosen)
	}
}

// TestPack_SkipsNonPositiveUtilityOptional verifies optional candidates
// whose best utility is not positive are never packed, while a positive
// optional candidate in the same bundle is selected.
func TestPack_SkipsNonPositiveUtilityOptional(t *testing.T) {
	t.Parallel()
	good := packTestGroup("good", 500, false,
		[]ProjectionMode{ProjectionSignature, ProjectionMetadata},
		[]string{"good signature", "good metadata"})
	bad := packTestGroup("bad", -2000, false,
		[]ProjectionMode{ProjectionSignature, ProjectionMetadata, ProjectionReceiptOnly},
		[]string{"bad signature", "bad metadata", ""})
	groups := []candidateVariants{good, bad}
	req := Request{Budget: Budget{TotalTokens: 2000}}
	outcome, err := packBudget(context.Background(), req, Snapshot{ID: "snap"}, groups, defaultTokenizer{}, PlainRenderer{})
	if err != nil {
		t.Fatalf("packBudget: %v", err)
	}
	selected := map[string]bool{}
	for _, item := range outcome.Plan.Items {
		selected[item.Path] = true
	}
	if !selected["good.go"] {
		t.Fatalf("positive-utility candidate not selected, plan paths = %v", selected)
	}
	if selected["bad.go"] {
		t.Fatalf("non-positive-utility candidate was packed, plan paths = %v", selected)
	}
	if outcome.Omissions.ByReason["non_positive_utility"] != 1 {
		t.Fatalf("omission reasons = %v, want one non_positive_utility", outcome.Omissions.ByReason)
	}
	reason := ""
	for _, e := range outcome.Omissions.Entities {
		if e.Path == "bad.go" {
			reason = e.Reason
		}
	}
	if reason != "non_positive_utility" {
		t.Fatalf("bad.go omission reason = %q, want non_positive_utility (entities=%+v)", reason, outcome.Omissions.Entities)
	}
}

// TestLowestMarginalDowngradable_UtilityPerToken verifies downgrade choice
// compares utility per token, not raw utility: a large item with higher
// absolute utility but lower utility-per-token downgrades first.
func TestLowestMarginalDowngradable_UtilityPerToken(t *testing.T) {
	t.Parallel()
	largeGroup := packTestGroup("large", 0, false,
		[]ProjectionMode{ProjectionFull, ProjectionReceiptOnly},
		[]string{strings.Repeat("l", 4000), ""})
	largeGroup.Variants[0].InformationValue = 1000
	smallGroup := packTestGroup("small", 0, false,
		[]ProjectionMode{ProjectionSignature, ProjectionReceiptOnly},
		[]string{strings.Repeat("s", 40), ""})
	smallGroup.Variants[0].InformationValue = 300
	// large: utility 1000-(507/8)=937 over 500 tokens = 1.874/token.
	// small: utility 300-(12/8)=299 over 5 tokens = 59.8/token.
	// Raw-utility comparison would pick small (299 < 937); per-token picks large.
	large := &selection{group: &largeGroup, levelIdx: 0, tokens: 500}
	small := &selection{group: &smallGroup, levelIdx: 0, tokens: 5}
	if got := lowestMarginalDowngradable([]*selection{small, large}); got != large {
		t.Fatalf("lowest marginal downgradable = candidate %q, want large (lowest utility per token)", got.group.Candidate.ID)
	}
}

type alwaysOverRenderer struct{}

func (alwaysOverRenderer) Render(ctx context.Context, plan RenderPlan, budget int) (RenderedBundle, error) {
	return RenderedBundle{Content: []byte("over budget"), EstimatedTokens: 99999}, nil
}

// TestPack_OverflowLoopReachesFloor verifies the overflow loop keeps
// downgrading past the old len(sels)+4 iteration cap until every item is at
// its floor, then records that the floor minimum still exceeds the budget.
func TestPack_OverflowLoopReachesFloor(t *testing.T) {
	t.Parallel()
	modes := []ProjectionMode{ProjectionFull, ProjectionBody, ProjectionSignature, ProjectionReceiptOnly}
	var groups []candidateVariants
	for _, id := range []string{"a", "b", "c"} {
		groups = append(groups, packTestGroup(id, 1000, false, modes,
			[]string{strings.Repeat("x", 400), strings.Repeat("x", 300), strings.Repeat("x", 200), ""}))
	}
	req := Request{Budget: Budget{TotalTokens: 10000}}
	outcome, err := packBudget(context.Background(), req, Snapshot{ID: "snap"}, groups, defaultTokenizer{}, alwaysOverRenderer{})
	if err != nil {
		t.Fatalf("packBudget: %v", err)
	}
	// 3 candidates x 3 downgrade steps each = 9 > len(sels)+4 = 7.
	if outcome.Downgrades != 9 {
		t.Fatalf("downgrades = %d, want 9 (every candidate at floor)", outcome.Downgrades)
	}
	if !outcome.OverBudgetAtFloor || outcome.MinimumEstimatedTokens != 99999 {
		t.Fatalf("floor reporting = (over=%v, min=%d), want (true, 99999)", outcome.OverBudgetAtFloor, outcome.MinimumEstimatedTokens)
	}
	for _, item := range outcome.Plan.Items {
		if item.Path == "omissions" {
			continue
		}
		if item.Variant.Mode != ProjectionReceiptOnly {
			t.Fatalf("item %s mode = %s at floor, want receipt_only", item.Path, item.Variant.Mode)
		}
	}
}

// TestPack_RequiredFloorOverToleranceRecorded verifies a tight budget whose
// leanest possible render (required floor plus renderer overhead) exceeds
// tolerance is explicitly reported with its floor minimum.
func TestPack_RequiredFloorOverToleranceRecorded(t *testing.T) {
	t.Parallel()
	required := packTestGroup("req", 1000, true,
		[]ProjectionMode{ProjectionSignature},
		[]string{strings.Repeat("r", 380)}) // 95 tokens at 4 bytes/token
	req := Request{Budget: Budget{TotalTokens: 100}}
	outcome, err := packBudget(context.Background(), req, Snapshot{ID: "snap"}, []candidateVariants{required}, defaultTokenizer{}, PlainRenderer{})
	if err != nil {
		t.Fatalf("packBudget: %v", err)
	}
	if !outcome.OverBudgetAtFloor {
		t.Fatal("expected OverBudgetAtFloor for a floor render exceeding tolerance")
	}
	if outcome.MinimumEstimatedTokens <= 102 {
		t.Fatalf("floor minimum = %d, want > 100*1.02=102", outcome.MinimumEstimatedTokens)
	}
	if outcome.MinimumEstimatedTokens != outcome.Rendered.EstimatedTokens {
		t.Fatalf("floor minimum %d != rendered estimate %d", outcome.MinimumEstimatedTokens, outcome.Rendered.EstimatedTokens)
	}
}

// TestBuildVariants_StoresPrecomputedDigests verifies every built variant
// group carries a content digest parallel to its variants, computed at
// construction time, so packing never re-hashes.
func TestBuildVariants_StoresPrecomputedDigests(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	writeFixtureFiles(t, dir, map[string]string{
		"main.go": "package sample\n\nfunc Greet(name string) string {\n\treturn name\n}\n",
	})
	c := &candidateItem{ID: "c1", Path: "main.go", Kind: "function", Name: "Greet", Signature: "func Greet(name string) string", StartLine: 3, EndLine: 5, Section: SectionFocus}
	groups := buildVariantsWithCache(nil, dir, []*candidateItem{c}, Request{Root: dir}, newSourceCache(dir))
	if len(groups) != 1 {
		t.Fatalf("groups = %d, want 1", len(groups))
	}
	g := groups[0]
	if len(g.ContentDigests) != len(g.Variants) {
		t.Fatalf("ContentDigests len = %d, variants len = %d", len(g.ContentDigests), len(g.Variants))
	}
	for i, v := range g.Variants {
		if g.ContentDigests[i] == "" || g.ContentDigests[i] != contentDigest(v.Content) {
			t.Fatalf("variant %d digest = %q, want precomputed %q", i, g.ContentDigests[i], contentDigest(v.Content))
		}
		if g.digestAt(i) != g.ContentDigests[i] {
			t.Fatalf("digestAt(%d) = %q, want stored %q", i, g.digestAt(i), g.ContentDigests[i])
		}
	}
}
