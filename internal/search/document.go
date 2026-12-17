package search

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

// heading is an ATX Markdown heading (levels 1-6).
type heading struct {
	lineIndex  int    // 0-based line index
	line       int    // 1-based line number
	level      int    // 1-6
	title      string // heading text without the leading #s and closing #s
	titleStart int    // byte offset of title within the line
}

// tagOccurrence is one Obsidian tag found in the document.
type tagOccurrence struct {
	name      string // without the leading '#'
	line      int    // 1-based line number
	start     int    // byte offset of the tag in the line ('#' for inline tags, first character of the value/name in frontmatter)
	nameStart int    // byte offset of the first character of name in the line
	end       int    // byte offset after the tag name
}

// document is the parsed representation of one Markdown file.
type document struct {
	path       string
	name       string
	revision   string
	documentID string

	lines        []string // line texts without trailing \r and without BOM
	headings     []heading
	headingLines []bool // per line: true if the line is an ATX heading
	headingAt    []int  // per line: index into headings of the nearest preceding heading, -1 if none
	tags         []tagOccurrence
}

// analyzeDocument parses the Markdown structure needed for searching:
// headings, sections and Obsidian tags. The content itself is not modified.
func analyzeDocument(rel, name, revision, content string) *document {
	doc := &document{
		path:         rel,
		name:         name,
		revision:     revision,
		documentID:   sha256Hex(rel),
		lines:        splitLines(content),
		headingLines: make([]bool, 0),
	}

	lineCount := len(doc.lines)
	doc.headingLines = make([]bool, lineCount)
	doc.headingAt = make([]int, lineCount)
	for i := range doc.headingAt {
		doc.headingAt[i] = -1
	}

	fmEnd := frontmatterEnd(doc.lines)
	if fmEnd > 0 {
		parseFrontmatterTags(doc, fmEnd)
	}

	current := -1
	var fenceChar byte
	fenceLen := 0

	for i, line := range doc.lines {
		// YAML frontmatter: neither headings nor inline tags.
		if fmEnd > 0 && i <= fmEnd {
			continue
		}

		if fenceLen > 0 {
			if isClosingFence(line, fenceChar, fenceLen) {
				fenceLen = 0
				fenceChar = 0
			}
			doc.headingAt[i] = current
			continue
		}
		if ch, n, ok := openingFence(line); ok {
			fenceChar, fenceLen = ch, n
			doc.headingAt[i] = current
			continue
		}

		if hd, ok := parseATXHeading(line, i); ok {
			doc.headings = append(doc.headings, hd)
			current = len(doc.headings) - 1
			doc.headingAt[i] = current
			doc.headingLines[i] = true
			continue
		}

		doc.headingAt[i] = current
		doc.tags = append(doc.tags, scanInlineTags(line, i+1)...)
	}
	return doc
}

// splitLines splits content into lines, removes a trailing \r from CRLF
// lines and drops a leading UTF-8 BOM from the first line.
func splitLines(content string) []string {
	lines := strings.Split(content, "\n")
	for i := range lines {
		lines[i] = strings.TrimSuffix(lines[i], "\r")
	}
	if len(lines) > 0 {
		lines[0] = strings.TrimPrefix(lines[0], "\uFEFF")
	}
	return lines
}

// frontmatterEnd returns the index of the closing delimiter line of a YAML
// frontmatter block, or -1 if the document does not start with one.
func frontmatterEnd(lines []string) int {
	if len(lines) < 2 || strings.TrimSpace(lines[0]) != "---" {
		return -1
	}
	for i := 1; i < len(lines); i++ {
		t := strings.TrimSpace(lines[i])
		if t == "---" || t == "..." {
			return i
		}
	}
	return -1
}

// parseFrontmatterTags extracts Obsidian tags from the "tags"/"tag" key of
// the YAML frontmatter. Supported forms:
//
//	tags: [projekt, vbx]
//	tags: projekt, vbx
//	tags:
//	  - projekt
//	  - vbx
func parseFrontmatterTags(doc *document, fmEnd int) {
	inBlock := false
	blockIndent := 0

	for i := 1; i < fmEnd; i++ {
		line := doc.lines[i]
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			continue
		}
		indent := len(line) - len(strings.TrimLeft(line, " \t"))

		if inBlock {
			if strings.HasPrefix(trimmed, "- ") || trimmed == "-" {
				value := strings.TrimSpace(strings.TrimPrefix(trimmed, "-"))
				from := indent + strings.Index(line[indent:], "-") + 1
				addFrontmatterTag(doc, value, line, i+1, from)
				continue
			}
			if indent > blockIndent {
				// Other nested frontmatter content, not a list item.
				continue
			}
			inBlock = false
		}

		if strings.HasPrefix(trimmed, "#") {
			continue // YAML comment
		}
		colon := strings.IndexByte(trimmed, ':')
		if colon < 0 {
			continue
		}
		key := strings.ToLower(strings.TrimSpace(trimmed[:colon]))
		if key != "tags" && key != "tag" {
			continue
		}
		value := strings.TrimSpace(trimmed[colon+1:])
		if value == "" || strings.HasPrefix(value, "#") {
			// "#" after the colon starts a YAML comment: empty value.
			inBlock = true
			blockIndent = indent
			continue
		}
		from := strings.IndexByte(line, ':') + 1
		if strings.HasPrefix(value, "[") {
			if close := strings.IndexByte(value, ']'); close > 0 {
				value = strings.TrimSpace(value[1:close])
			}
		}
		for _, item := range strings.Split(value, ",") {
			addFrontmatterTag(doc, item, line, i+1, from)
		}
	}
}

// addFrontmatterTag records a tag from a frontmatter value. from is the byte
// offset in line from which the value is searched for the tag position.
func addFrontmatterTag(doc *document, raw, line string, lineNo, from int) {
	value := strings.TrimSpace(raw)
	value = strings.Trim(value, `"'`)
	value = strings.TrimSpace(value)
	value = strings.TrimPrefix(value, "#")
	if !isValidTagName(value) {
		return
	}
	if from < 0 || from > len(line) {
		from = 0
	}
	start := -1
	if idx := strings.Index(line[from:], value); idx >= 0 {
		start = from + idx
	} else if idx := strings.Index(line, value); idx >= 0 {
		start = idx
	}
	if start < 0 {
		return
	}
	doc.tags = append(doc.tags, tagOccurrence{
		name:      value,
		line:      lineNo,
		start:     start,
		nameStart: start,
		end:       start + len(value),
	})
}

// parseATXHeading recognises ATX headings ("# Title" to "###### Title")
// with up to three leading spaces. A space or tab is required after the
// opening # sequence, as in CommonMark. Setext headings are not supported.
func parseATXHeading(line string, lineIndex int) (heading, bool) {
	i := 0
	for i < len(line) && i < 3 && line[i] == ' ' {
		i++
	}
	if i >= len(line) || line[i] != '#' {
		return heading{}, false
	}
	start := i
	for i < len(line) && line[i] == '#' {
		i++
	}
	level := i - start
	if level < 1 || level > 6 {
		return heading{}, false
	}
	if i < len(line) && line[i] != ' ' && line[i] != '\t' {
		return heading{}, false
	}
	for i < len(line) && (line[i] == ' ' || line[i] == '\t') {
		i++
	}
	titleStart := i
	title := line[i:]

	// Optional closing sequence: spaces, one or more #, optional trailing spaces.
	trimmedRight := strings.TrimRight(title, " \t")
	if strings.HasSuffix(trimmedRight, "#") {
		j := len(trimmedRight)
		for j > 0 && trimmedRight[j-1] == '#' {
			j--
		}
		if j == 0 || trimmedRight[j-1] == ' ' || trimmedRight[j-1] == '\t' {
			trimmedRight = strings.TrimRight(trimmedRight[:j], " \t")
		}
	}

	return heading{
		lineIndex:  lineIndex,
		line:       lineIndex + 1,
		level:      level,
		title:      trimmedRight,
		titleStart: titleStart,
	}, true
}

// openingFence reports whether the line starts a fenced code block (``` or ~~~).
func openingFence(line string) (byte, int, bool) {
	i := 0
	for i < len(line) && i < 3 && line[i] == ' ' {
		i++
	}
	if i >= len(line) {
		return 0, 0, false
	}
	ch := line[i]
	if ch != '`' && ch != '~' {
		return 0, 0, false
	}
	n := 0
	for i+n < len(line) && line[i+n] == ch {
		n++
	}
	if n < 3 {
		return 0, 0, false
	}
	return ch, n, true
}

func isClosingFence(line string, ch byte, minLen int) bool {
	i := 0
	for i < len(line) && i < 3 && line[i] == ' ' {
		i++
	}
	n := 0
	for i+n < len(line) && line[i+n] == ch {
		n++
	}
	if n < minLen {
		return false
	}
	return strings.TrimSpace(line[i+n:]) == ""
}

// scanInlineTags finds Obsidian tags in a line of body text. A tag starts
// with '#' at the beginning of the line or after whitespace, consists only
// of letters, digits, '_', '-' and '/' and contains at least one non-digit.
// Inline code spans are ignored. Headings (containing a '#' followed by a
// space) and URL fragments ('#...' after non-whitespace) never match.
func scanInlineTags(line string, lineNo int) []tagOccurrence {
	var out []tagOccurrence
	var prev rune
	i := 0
	for i < len(line) {
		r, size := utf8.DecodeRuneInString(line[i:])

		if r == '`' {
			run := 0
			for i+run < len(line) && line[i+run] == '`' {
				run++
			}
			if closeIdx := findBacktickRun(line, i+run, run); closeIdx >= 0 {
				i = closeIdx + run
			} else {
				i += run
			}
			prev = '`'
			continue
		}

		if r == '#' && (i == 0 || unicode.IsSpace(prev)) {
			j := i + 1
			for j < len(line) {
				r2, s2 := utf8.DecodeRuneInString(line[j:])
				if !isTagRune(r2) {
					break
				}
				j += s2
			}
			name := line[i+1 : j]
			if isValidTagName(name) {
				out = append(out, tagOccurrence{name: name, line: lineNo, start: i, nameStart: i + 1, end: j})
			}
			if j > i+1 {
				prev, _ = utf8.DecodeLastRuneInString(line[:j])
				i = j
				continue
			}
		}

		prev = r
		i += size
	}
	return out
}

// findBacktickRun returns the byte index of the next run of exactly n
// backticks at or after from, or -1.
func findBacktickRun(line string, from, n int) int {
	for i := from; i < len(line); {
		if line[i] != '`' {
			i++
			continue
		}
		run := 0
		for i+run < len(line) && line[i+run] == '`' {
			run++
		}
		if run == n {
			return i
		}
		i += run
	}
	return -1
}

func isTagRune(r rune) bool {
	return unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_' || r == '-' || r == '/'
}

// isValidTagName reports whether name (without '#') is a valid Obsidian tag.
func isValidTagName(name string) bool {
	if name == "" {
		return false
	}
	if strings.HasPrefix(name, "/") || strings.HasSuffix(name, "/") || strings.Contains(name, "//") {
		return false
	}
	hasNonDigit := false
	for _, r := range name {
		if !isTagRune(r) {
			return false
		}
		if !unicode.IsDigit(r) {
			hasNonDigit = true
		}
	}
	return hasNonDigit
}
