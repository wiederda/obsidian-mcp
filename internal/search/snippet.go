package search

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

// eqFold compares two strings, case-insensitively unless caseSensitive is set.
func eqFold(a, b string, caseSensitive bool) bool {
	if caseSensitive {
		return a == b
	}
	return strings.EqualFold(a, b)
}

// indexFold returns the byte index of the first occurrence of sub in s, or -1.
// With caseSensitive == false the comparison folds runes with unicode.ToLower
// so that umlauts and other non-ASCII letters are handled as well.
func indexFold(s, sub string, caseSensitive bool) int {
	return indexFoldFrom(s, sub, 0, caseSensitive)
}

func indexFoldFrom(s, sub string, from int, caseSensitive bool) int {
	if sub == "" || from > len(s) {
		return -1
	}
	if caseSensitive {
		idx := strings.Index(s[from:], sub)
		if idx < 0 {
			return -1
		}
		return from + idx
	}
	folded := foldRunes(sub)
	for i := from; i < len(s); {
		if _, ok := matchFoldedAt(s, i, folded); ok {
			return i
		}
		_, size := utf8.DecodeRuneInString(s[i:])
		i += size
	}
	return -1
}

// findAllFold returns the byte indexes of all non-overlapping occurrences of
// sub in s.
func findAllFold(s, sub string, caseSensitive bool) []int {
	if sub == "" {
		return nil
	}
	if caseSensitive {
		var out []int
		for from := 0; from <= len(s)-len(sub); {
			idx := strings.Index(s[from:], sub)
			if idx < 0 {
				break
			}
			at := from + idx
			out = append(out, at)
			from = at + len(sub)
		}
		return out
	}
	folded := foldRunes(sub)
	var out []int
	for i := 0; i < len(s); {
		end, ok := matchFoldedAt(s, i, folded)
		if ok {
			out = append(out, i)
			i = end
			continue
		}
		_, size := utf8.DecodeRuneInString(s[i:])
		i += size
	}
	return out
}

func foldRunes(s string) []rune {
	out := make([]rune, 0, utf8.RuneCountInString(s))
	for _, r := range s {
		out = append(out, unicode.ToLower(r))
	}
	return out
}

// matchFoldedAt tries to match folded at byte offset at in s. It returns the
// byte offset just after the match on success.
func matchFoldedAt(s string, at int, folded []rune) (int, bool) {
	i := at
	for _, want := range folded {
		if i >= len(s) {
			return 0, false
		}
		r, size := utf8.DecodeRuneInString(s[i:])
		if unicode.ToLower(r) != want {
			return 0, false
		}
		i += size
	}
	return i, true
}

// makeSnippet returns the line shortened to at most maxLen runes around the
// match [matchStart, matchEnd) (byte offsets in line). Truncated sides are
// marked with "…". The original spelling of the content is preserved. A match
// that is itself as long as maxLen is returned in full without context so the
// search term always stays visible.
func makeSnippet(line string, matchStart, matchEnd, maxLen int) string {
	if maxLen <= 0 {
		maxLen = DefaultSnippetLength
	}
	runes := []rune(line)
	if len(runes) <= maxLen {
		return line
	}

	if matchStart < 0 {
		matchStart = 0
	}
	if matchStart > len(line) {
		matchStart = len(line)
	}
	if matchEnd < matchStart {
		matchEnd = matchStart
	}
	if matchEnd > len(line) {
		matchEnd = len(line)
	}
	ms := utf8.RuneCountInString(line[:matchStart])
	me := utf8.RuneCountInString(line[:matchEnd])
	if me > len(runes) {
		me = len(runes)
	}
	matchLen := me - ms
	if matchLen >= maxLen-2 {
		return string(runes[ms:me])
	}

	// Initial window centered on the match.
	start := ms - (maxLen-matchLen)/2
	end := start + maxLen
	if start < 0 {
		start = 0
		end = min(len(runes), maxLen)
	}
	if end > len(runes) {
		end = len(runes)
		start = max(0, end-maxLen)
	}

	prefixEllipsis := start > 0
	suffixEllipsis := end < len(runes)
	overhead := 0
	if prefixEllipsis {
		overhead++
	}
	if suffixEllipsis {
		overhead++
	}
	if overhead > 0 {
		contentLen := maxLen - overhead
		if contentLen <= matchLen {
			return string(runes[ms:me])
		}
		start = ms - (contentLen-matchLen)/2
		end = start + contentLen
		if start < 0 {
			start = 0
			end = min(len(runes), contentLen)
		}
		if end > len(runes) {
			end = len(runes)
			start = max(0, end-contentLen)
		}
		prefixEllipsis = start > 0
		suffixEllipsis = end < len(runes)
	}

	var b strings.Builder
	if prefixEllipsis {
		b.WriteString("…")
	}
	b.WriteString(string(runes[start:end]))
	if suffixEllipsis {
		b.WriteString("…")
	}
	return b.String()
}
