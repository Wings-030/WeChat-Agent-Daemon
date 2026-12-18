package memory

import (
	"strings"
	"unicode"
)

// TokenizeForIndex produces space-delimited lowercase tokens for FTS5 indexing,
// emitting ASCII word tokens plus CJK unigrams and adjacent bigrams.
func TokenizeForIndex(text string) string {
	lower := strings.ToLower(text)
	var tokens []string
	var asciiBuf strings.Builder
	var cjkBuf []rune

	flushASCII := func() {
		if asciiBuf.Len() > 0 {
			tokens = append(tokens, asciiBuf.String())
			asciiBuf.Reset()
		}
	}
	flushCJK := func() {
		if len(cjkBuf) == 0 {
			return
		}
		for i, r := range cjkBuf {
			tokens = append(tokens, string(r))
			if i+1 < len(cjkBuf) {
				tokens = append(tokens, string([]rune{r, cjkBuf[i+1]}))
			}
		}
		cjkBuf = cjkBuf[:0]
	}

	for _, r := range lower {
		switch {
		case isASCIIWordRune(r):
			flushCJK()
			asciiBuf.WriteRune(r)
		case isCJKRune(r):
			flushASCII()
			cjkBuf = append(cjkBuf, r)
		default:
			flushASCII()
			flushCJK()
		}
	}
	flushASCII()
	flushCJK()

	return strings.Join(tokens, " ")
}

// BuildFTSQuery constructs a safe FTS5 MATCH expression from arbitrary input
// text. Every token is double-quoted and combined with OR so punctuation and
// reserved FTS5 keywords never cause syntax errors.
func BuildFTSQuery(query string) string {
	lower := strings.ToLower(query)
	var rawTokens []string
	var asciiBuf strings.Builder
	var cjkBuf []rune

	flushASCII := func() {
		if asciiBuf.Len() > 0 {
			rawTokens = append(rawTokens, asciiBuf.String())
			asciiBuf.Reset()
		}
	}
	flushCJK := func() {
		switch len(cjkBuf) {
		case 0:
			return
		case 1:
			rawTokens = append(rawTokens, string(cjkBuf[0]))
		default:
			for i := 0; i+1 < len(cjkBuf); i++ {
				rawTokens = append(rawTokens, string([]rune{cjkBuf[i], cjkBuf[i+1]}))
			}
		}
		cjkBuf = cjkBuf[:0]
	}

	for _, r := range lower {
		switch {
		case isASCIIWordRune(r):
			flushCJK()
			asciiBuf.WriteRune(r)
		case isCJKRune(r):
			flushASCII()
			cjkBuf = append(cjkBuf, r)
		default:
			flushASCII()
			flushCJK()
		}
	}
	flushASCII()
	flushCJK()

	if len(rawTokens) == 0 {
		return ""
	}

	seen := make(map[string]struct{}, len(rawTokens))
	quoted := make([]string, 0, len(rawTokens))
	for _, tok := range rawTokens {
		if _, ok := seen[tok]; ok {
			continue
		}
		seen[tok] = struct{}{}
		escaped := strings.ReplaceAll(tok, `"`, `""`)
		quoted = append(quoted, `"`+escaped+`"`)
	}
	return strings.Join(quoted, " OR ")
}

func isASCIIWordRune(r rune) bool {
	return (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '_'
}

func isCJKRune(r rune) bool {
	return unicode.Is(unicode.Han, r) || unicode.Is(unicode.Hiragana, r) || unicode.Is(unicode.Katakana, r)
}
