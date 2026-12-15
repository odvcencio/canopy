package similarity

import (
	"crypto/sha256"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"m31labs.dev/canopy/pkg/model"
)

// FunctionPrint represents a normalized fingerprint of a function.
type FunctionPrint struct {
	File           string `json:"file"`
	Name           string `json:"name"`
	StartLine      int    `json:"start_line"`
	EndLine        int    `json:"end_line"`
	BodyHash       string `json:"body_hash"`
	normalizedBody string // cached, not serialized
	signature      string
}

// Pair represents a pair of similar functions.
type Pair struct {
	A      FunctionPrint `json:"a"`
	B      FunctionPrint `json:"b"`
	Score  float64       `json:"score"`
	Method string        `json:"method"` // "exact", "ngram", "turboquant", or "hybrid"
}

const (
	ModeExact      = "exact"
	ModeNgram      = "ngram"
	ModeTurboQuant = "turboquant"
	ModeHybrid     = "hybrid"
)

var (
	hexAddr  = regexp.MustCompile(`0x[0-9a-fA-F]+`)
	localVar = regexp.MustCompile(`(?:var|local)_\d+`)
	wsRun    = regexp.MustCompile(`\s+`)
)

// NormalizeBody strips addresses, renames local vars sequentially, collapses whitespace.
func NormalizeBody(body string) string {
	result := hexAddr.ReplaceAllString(body, "ADDR")
	varCounter := 0
	seen := make(map[string]string)
	result = localVar.ReplaceAllStringFunc(result, func(match string) string {
		if replacement, ok := seen[match]; ok {
			return replacement
		}
		replacement := fmt.Sprintf("v%d", varCounter)
		seen[match] = replacement
		varCounter++
		return replacement
	})
	result = wsRun.ReplaceAllString(strings.TrimSpace(result), " ")
	return result
}

func hashBody(body string) string {
	h := sha256.Sum256([]byte(body))
	return fmt.Sprintf("%x", h)
}

// Ngrams generates token n-grams from a string.
func Ngrams(s string, n int) map[string]bool {
	tokens := strings.Fields(s)
	grams := make(map[string]bool)
	for i := 0; i <= len(tokens)-n; i++ {
		gram := strings.Join(tokens[i:i+n], " ")
		grams[gram] = true
	}
	return grams
}

// Jaccard computes the Jaccard similarity between two sets.
func Jaccard(a, b map[string]bool) float64 {
	if len(a) == 0 && len(b) == 0 {
		return 0
	}
	intersection := 0
	for k := range a {
		if b[k] {
			intersection++
		}
	}
	union := len(a) + len(b) - intersection
	if union == 0 {
		return 0
	}
	return float64(intersection) / float64(union)
}

func extractPrints(idx *model.Index, root string) []FunctionPrint {
	var prints []FunctionPrint
	for _, f := range idx.Files {
		var lines []string
		for _, sym := range f.Symbols {
			if sym.Kind != "function_definition" && sym.Kind != "method_definition" {
				continue
			}
			if lines == nil {
				path := f.Path
				if !filepath.IsAbs(path) {
					path = filepath.Join(root, path)
				}
				data, err := os.ReadFile(path)
				if err != nil {
					break
				}
				lines = strings.Split(string(data), "\n")
			}
			start, end := max(1, sym.StartLine), min(len(lines), sym.EndLine)
			if start > end {
				continue
			}
			normalized := NormalizeBody(strings.Join(lines[start-1:end], "\n"))
			prints = append(prints, FunctionPrint{
				File:           f.Path,
				Name:           sym.Name,
				StartLine:      sym.StartLine,
				EndLine:        sym.EndLine,
				BodyHash:       hashBody(normalized),
				normalizedBody: normalized,
				signature:      sym.Signature,
			})
		}
	}
	return prints
}

// Compare finds exact and n-gram matches between two indexes.
// maxFuncs caps the number of functions from each index (0 = unlimited).
func Compare(a, b *model.Index, aRoot, bRoot string, threshold float64, top int, maxFuncs int) ([]Pair, error) {
	return CompareWithMode(a, b, aRoot, bRoot, threshold, top, maxFuncs, ModeNgram)
}

// CompareWithMode selects exact hashing, legacy trigram Jaccard, structural
// cosine similarity, or hybrid scoring. TurboQuant and hybrid scan the right
// index once per left-hand function and verify a shortlist of up to
// max(64, top) neighbors per function. Hybrid also includes exact body matches
// and blends verified cosine similarity with trigram Jaccard.
// top caps the total result count and maxFuncs caps each input index (0 is unlimited).
func CompareWithMode(a, b *model.Index, aRoot, bRoot string, threshold float64, top, maxFuncs int, mode string) ([]Pair, error) {
	switch mode {
	case ModeExact, ModeNgram, ModeTurboQuant, ModeHybrid:
	default:
		return nil, fmt.Errorf("unknown similarity mode %q", mode)
	}
	if math.IsNaN(threshold) || threshold < 0 || threshold > 1 {
		return nil, fmt.Errorf("invalid similarity threshold %v: must be in [0, 1]", threshold)
	}

	aPrints := extractPrints(a, aRoot)
	bPrints := extractPrints(b, bRoot)

	if maxFuncs > 0 {
		// Sort by body size descending so we keep the largest/most interesting functions.
		sort.Slice(aPrints, func(i, j int) bool {
			return len(aPrints[i].normalizedBody) > len(aPrints[j].normalizedBody)
		})
		sort.Slice(bPrints, func(i, j int) bool {
			return len(bPrints[i].normalizedBody) > len(bPrints[j].normalizedBody)
		})
		if len(aPrints) > maxFuncs {
			aPrints = aPrints[:maxFuncs]
		}
		if len(bPrints) > maxFuncs {
			bPrints = bPrints[:maxFuncs]
		}
	}

	var pairs []Pair
	switch mode {
	case ModeExact:
		pairs = exactPairs(aPrints, bPrints)
	case ModeNgram:
		pairs = ngramPairs(aPrints, bPrints, threshold)
	case ModeTurboQuant, ModeHybrid:
		pairs = turboQuantPairs(aPrints, bPrints, threshold, top, mode)
	}
	sort.Slice(pairs, func(i, j int) bool {
		return pairs[i].Score > pairs[j].Score
	})
	if top > 0 && len(pairs) > top {
		pairs = pairs[:top]
	}
	return pairs, nil
}

func comparable(a, b FunctionPrint) bool {
	// Only exact duplicate/identical-span entries in the same file are
	// skipped (e.g. tree-sitter emitting several symbols for one body, or
	// a function compared with itself). Distinct-span overloads with the
	// same name in the same file are distinct functions and are comparable.
	if a.File != b.File {
		return true
	}
	return a.StartLine != b.StartLine || a.EndLine != b.EndLine
}

func exactPairs(a, b []FunctionPrint) []Pair {
	byHash := make(map[string][]FunctionPrint, len(b))
	for _, bp := range b {
		byHash[bp.BodyHash] = append(byHash[bp.BodyHash], bp)
	}
	var pairs []Pair
	for _, ap := range a {
		for _, bp := range byHash[ap.BodyHash] {
			if comparable(ap, bp) {
				pairs = append(pairs, Pair{A: ap, B: bp, Score: 1, Method: ModeExact})
			}
		}
	}
	return pairs
}

func ngramPairs(aPrints, bPrints []FunctionPrint, threshold float64) []Pair {
	var pairs []Pair
	for _, ap := range aPrints {
		for _, bp := range bPrints {
			if !comparable(ap, bp) {
				continue
			}

			// Exact match
			if ap.BodyHash == bp.BodyHash {
				pairs = append(pairs, Pair{A: ap, B: bp, Score: 1, Method: ModeExact})
				continue
			}

			// Size-ratio short-circuit: if shorter body < 1/3 longer, Jaccard can't reach 0.7
			aNorm := ap.normalizedBody
			bNorm := bp.normalizedBody
			shorter, longer := len(aNorm), len(bNorm)
			if shorter > longer {
				shorter, longer = longer, shorter
			}
			if longer > 0 && float64(shorter)/float64(longer) < 0.33 {
				continue
			}

			aGrams := Ngrams(aNorm, 3)
			bGrams := Ngrams(bNorm, 3)
			score := Jaccard(aGrams, bGrams)
			if score >= threshold {
				pairs = append(pairs, Pair{A: ap, B: bp, Score: score, Method: ModeNgram})
			}
		}
	}

	return pairs
}
