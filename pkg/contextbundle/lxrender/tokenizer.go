// Package lxrender renders a contextbundle.RenderPlan into compact Markdown
// with zero external dependencies while preserving contextbundle's
// Tokenizer and Renderer contracts.
package lxrender

import (
	"fmt"
	"unicode"
	"unicode/utf8"
)

// Tokenizer implements contextbundle.Tokenizer using a deterministic
// character-class estimator (~3-4 bytes/token for source/prose and denser
// token counts for punctuation-heavy inputs).
type Tokenizer struct{}

// Estimate implements contextbundle.Tokenizer.
func (Tokenizer) Estimate(size int64, content any) int64 {
	var text string
	switch v := content.(type) {
	case nil:
		if size <= 0 {
			return 0
		}
		return (size + 3) / 4
	case []byte:
		if len(v) == 0 {
			if size > 0 {
				return (size + 3) / 4
			}
			return 0
		}
		text = string(v)
	case string:
		if len(v) == 0 {
			if size > 0 {
				return (size + 3) / 4
			}
			return 0
		}
		text = v
	case fmt.Stringer:
		text = v.String()
	default:
		text = fmt.Sprint(v)
	}
	if len(text) == 0 {
		return 0
	}
	return estimateStringTokens(text)
}

func estimateStringTokens(s string) int64 {
	var tokens int64
	i := 0
	for i < len(s) {
		r, w := utf8.DecodeRuneInString(s[i:])
		switch {
		case unicode.IsSpace(r):
			// Consume contiguous horizontal whitespace; count explicit newlines
			// as lightweight separators when not attached to trailing spaces.
			nl := 0
			for i < len(s) {
				cr, cw := utf8.DecodeRuneInString(s[i:])
				if !unicode.IsSpace(cr) {
					break
				}
				if cr == '\n' {
					nl++
				}
				i += cw
			}
			if nl > 0 {
				tokens += int64(nl)
			}
		case unicode.IsLetter(r) || r == '_':
			runes := 0
			for i < len(s) {
				cr, cw := utf8.DecodeRuneInString(s[i:])
				if !unicode.IsLetter(cr) && !unicode.IsDigit(cr) && cr != '_' {
					break
				}
				runes++
				i += cw
			}
			tokens += int64((runes + 5) / 6)
		case unicode.IsDigit(r):
			runes := 0
			for i < len(s) {
				cr, cw := utf8.DecodeRuneInString(s[i:])
				if !unicode.IsDigit(cr) {
					break
				}
				runes++
				i += cw
			}
			tokens += int64((runes + 2) / 3)
		default:
			// Group small punctuation runs of identical ASCII punctuation,
			// otherwise count 1 token per symbol/non-ASCII rune.
			i += w
			for i < len(s) {
				cr, cw := utf8.DecodeRuneInString(s[i:])
				if cr != r || cw != 1 {
					break
				}
				i += cw
			}
			tokens++
		}
	}
	if tokens == 0 {
		return 1
	}
	return tokens
}
