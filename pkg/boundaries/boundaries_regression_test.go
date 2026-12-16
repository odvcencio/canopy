package boundaries

import "testing"

func TestMatchGlobDoubleStarOrderedSegments(t *testing.T) {
	cases := []struct {
		pattern, value string
		want           bool
	}{
		{"pkg/**/model", "pkg/a/b/model", true},
		{"pkg/**/model", "pkg/model", true}, // ** matches zero segments
		{"pkg/**/model", "pkg/a/lang", false},
		{"pkg/**/model", "other/a/model", false},
		{"**/model", "model", true},
		{"**/model", "a/b/model", true},
		{"**/model", "amodel", false}, // segment boundary, not substring
		{"pkg/**", "pkg/a/b", true},
		{"pkg/**", "pkg", true},
		{"**", "anything/at/all", true},
		{"src/**/gen/**/*.pb.go", "src/api/gen/v1/user.pb.go", true},
		{"src/**/gen/**/*.pb.go", "src/gen/user.pb.go", true},
		{"src/**/gen/**/*.pb.go", "src/api/user.pb.go", false},        // no gen segment
		{"src/**/gen/**/*.pb.go", "src/genius/api/user.pb.go", false}, // genius != gen
		{"src/**/gen/**/*.pb.go", "src/api/user.pb.go/gen", false},    // gen after the file
		{"a/**/b/**/c", "a/b/c", true},
		{"a/**/b/**/c", "a/x/b/y/c", true},
		{"a/**/b/**/c", "a/c/b", false}, // segments out of order
		{"**/gen/**", "a/gen/b/c", true},
		{"**/gen/**", "genesis/foo", false},
		{"**/b/**/a", "x/b/y/a", true},
		{"**/b/**/a", "a/x/b", false},
	}
	for _, tc := range cases {
		if got := matchGlob(tc.pattern, tc.value); got != tc.want {
			t.Errorf("matchGlob(%q, %q) = %v, want %v", tc.pattern, tc.value, got, tc.want)
		}
	}
}

func TestMatchGlobSingleStarIsOneSegment(t *testing.T) {
	cases := []struct {
		pattern, value string
		want           bool
	}{
		{"pkg/*", "pkg/model", true},
		{"pkg/*", "pkg/model/sub", false}, // * stays within one segment; use ** for deep
		{"pkg/*", "pkg", false},
		{"*/model", "pkg/model", true},
		{"*/model", "a/b/model", false},
		{"pkg/*/sub", "pkg/a/sub", true},
		{"pkg/*/sub", "pkg/a/b/sub", false},
		{"pkg/m*", "pkg/model", true},
		{"*", "pkg/model", true}, // historical shorthand, preserved
	}
	for _, tc := range cases {
		if got := matchGlob(tc.pattern, tc.value); got != tc.want {
			t.Errorf("matchGlob(%q, %q) = %v, want %v", tc.pattern, tc.value, got, tc.want)
		}
	}
}

func TestEvaluateDeduplicatesOverlappingViolations(t *testing.T) {
	cfg := &Config{Rules: []Rule{
		// Overlapping module globs both deny the same import.
		{Module: "pkg/**", Type: "deny", Targets: []string{"pkg/internal"}},
		{Module: "pkg/*", Type: "deny", Targets: []string{"pkg/internal"}},
		// Overlapping allow rules both fail the same import.
		{Module: "pkg/**", Type: "allow", Targets: []string{"pkg/model"}},
		{Module: "pkg/*", Type: "allow", Targets: []string{"pkg/model"}},
	}}
	edges := []ImportEdge{
		{From: "pkg/a", To: "pkg/internal"}, // deny (deduped to 1) + allow-fail (deduped to 1)
		{From: "pkg/a", To: "pkg/internal"}, // duplicated edge must not duplicate findings
		{From: "pkg/a", To: "pkg/lang"},     // allow-fail only (deduped to 1)
	}
	violations := Evaluate(cfg, edges)
	if len(violations) != 3 {
		t.Fatalf("expected 3 deduplicated violations (allow+deny for pkg/internal, allow for pkg/lang), got %d: %+v", len(violations), violations)
	}
	seen := map[string]bool{}
	for _, v := range violations {
		key := v.From + "->" + v.To + ":" + v.Rule
		if seen[key] {
			t.Errorf("duplicate violation %q in %+v", key, violations)
		}
		seen[key] = true
	}
}

func TestEvaluateOverlappingAllowAndDenyRemainDistinct(t *testing.T) {
	cfg := &Config{Rules: []Rule{
		{Module: "internal/**", Type: "allow", Targets: []string{"pkg/**"}},
		{Module: "internal/*", Type: "allow", Targets: []string{"pkg/**"}},
		{Module: "internal/**", Type: "deny", Targets: []string{"internal/**"}},
		{Module: "internal/*", Type: "deny", Targets: []string{"internal/**"}},
	}}
	violations := Evaluate(cfg, []ImportEdge{{From: "internal/deps", To: "internal/lint"}})
	// One allow finding plus one deny finding; overlapping module globs
	// within each rule type collapse to a single finding each.
	if len(violations) != 2 {
		t.Fatalf("expected 2 violations (1 allow + 1 deny), got %d: %+v", len(violations), violations)
	}
}
