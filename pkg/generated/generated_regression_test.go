package generated

import "testing"

func TestMatchGlobOrderedSegments(t *testing.T) {
	cases := []struct {
		pattern, path string
		want          bool
	}{
		{"api/**/*.pb.go", "api/user.pb.go", true}, // ** matches zero segments
		{"api/**/*.pb.go", "api/v1/v2/user.pb.go", true},
		{"api/**/*.pb.go", "api/v1/user.pb.go.bak", false},
		{"api/**/*.pb.go", "api/v1/user.pb.go/extra", false},
		{"**/*.pb.go", "user.pb.go", true},
		{"**/*.pb.go", "a/b/user.pb.go", true},
		{"**/gen/**", "a/gen/b/c.go", true},
		{"**/gen/**", "genesis/foo.go", false}, // segment boundary, not substring
		{"**/gen/**", "a/genesis/b.go", false},
		{"a/**/b/**/c.go", "a/b/c.go", true},
		{"a/**/b/**/c.go", "a/x/c/b/c.go", true},
		{"a/**/b/**/c.go", "a/c/b.go", false}, // b must precede the final segment, in order
		{"a/**/b/**/c.go", "a/x/y.go", false},
		{"src/**/gen/**/*.pb.go", "src/api/gen/v1/user.pb.go", true},
		{"src/**/gen/**/*.pb.go", "src/api/genius/user.pb.go", false},
		{"src/**/gen/**/*.pb.go", "src/user.pb.go/gen/api", false},
		{"internal/**/gen/*.go", "internal/gen/x.go", true},
		{"internal/**/gen/*.go", "internal/gen/sub/x.go", false}, // * is one segment
		{"internal/gen/**", "internal/gen", true},
		{"*.pb.go", "sub/user.pb.go", false},
	}
	for _, tc := range cases {
		if got := matchGlob(tc.pattern, tc.path); got != tc.want {
			t.Errorf("matchGlob(%q, %q) = %v, want %v", tc.pattern, tc.path, got, tc.want)
		}
	}
}

func TestDetectConfigOrderedGlob(t *testing.T) {
	// Use a suffix no built-in filename pattern claims, so only the
	// config pattern (whose middle segments the old unordered
	// strings.Contains check mishandled) can fire.
	d := NewDetector([]ConfigEntry{
		{Generator: "custom-gen", Pattern: "src/**/gen/**/*.out"},
	})
	if info := d.Detect("src/api/gen/v1/result.out", nil); info == nil || info.Generator != "custom-gen" {
		t.Fatalf("ordered ** pattern should match src/api/gen/v1/result.out, got %+v", info)
	}
	for _, path := range []string{
		"src/api/genius/result.out",
		"src/genius/api/result.out",
		"src/api/result.out/gen/v1",
		"other/api/gen/v1/result.out",
	} {
		if info := d.Detect(path, nil); info != nil {
			t.Errorf("Detect(%q) = %+v, want nil (segments must match in order on boundaries)", path, info)
		}
	}
}
