// Package search implements the local full-text search over a configured
// Obsidian vault.
//
// The search works directly on the Markdown files and uses the vault API from
// internal/filesystem for every file system access, so the security rules of
// the vault access apply unchanged. No persistent index, database or external
// service is involved. Search is stateless and safe for concurrent use.
package search

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"math"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"obsidian-mcp/internal/filesystem"
)

// Defaults and hard upper limits for Options. The upper bounds keep a single
// request from forcing unbounded parsing, memory or response work while
// leaving generous room above the defaults.
const (
	DefaultMaxResults        = 20
	DefaultMaxMatchesPerFile = 10
	DefaultSnippetLength     = 160
	DefaultMaxFileBytes      = filesystem.DefaultMaxReadBytes

	MaxResultsLimit        = 200
	MaxMatchesPerFileLimit = 100
	MaxSnippetLengthLimit  = 1000
	MaxQueryBytes          = 64 * 1024
	MaxQueryTerms          = 256
	MaxTermBytes           = 4096
	MaxFileBytesLimit      = filesystem.MaxReadBytesLimit
	// MaxSearchDepth bounds recursive folder traversal to protect the stack
	// and avoid runaway walks in pathological directory trees.
	MaxSearchDepth = 64
)

// Relevance weights. The score of a document is the sum of these
// contributions; see docs/search.md for the documented ranking model.
const (
	weightFilename   = 10.0 // per term found in the file name
	weightTag        = 8.0  // per term matching an Obsidian tag exactly
	weightHeading    = 6.0  // per term found in a Markdown heading
	weightContent    = 1.5  // multiplied with ln(1+occurrences) per term
	weightContentCap = 5.0  // maximum content contribution per term
	weightCoverage   = 4.0  // multiplied with matched terms / all terms
	weightAllTerms   = 2.0  // bonus when every term matches
)

// Reasons recorded in Response.Skipped.
const (
	SkipUnreadable  = "unreadable"
	SkipInvalidUTF8 = "invalid_utf8"
	SkipBinary      = "binary"
	SkipTooLarge    = "too_large"
	SkipVanished    = "vanished"
	SkipError       = "error"
)

// Sentinel errors for invalid search input.
var (
	// ErrEmptyQuery is returned when the query contains no search term.
	ErrEmptyQuery = errors.New("empty query")
	// ErrInvalidQuery is returned for malformed queries, for example an
	// unterminated quote or an invalid tag term.
	ErrInvalidQuery = errors.New("invalid query")
	// ErrInvalidOption is returned for invalid option values.
	ErrInvalidOption = errors.New("invalid search option")
)

// Mode selects how multiple query terms are combined.
type Mode string

const (
	// ModeAND requires every term to match the document.
	ModeAND Mode = "and"
	// ModeOR requires at least one term to match the document.
	ModeOR Mode = "or"
)

// MatchType describes where a term matched.
type MatchType string

const (
	MatchFilename MatchType = "filename"
	MatchContent  MatchType = "content"
	MatchHeading  MatchType = "heading"
	MatchTag      MatchType = "tag"
)

// Options controls a search invocation. Zero values select the defaults.
type Options struct {
	// Query contains one or more search terms separated by whitespace.
	// Double quotes keep spaces inside a phrase ("plugin system").
	// A term starting with '#' is a tag term and only matches an Obsidian
	// tag of exactly that name (case follows CaseSensitive).
	Query string
	// Mode is ModeAND (default) or ModeOR.
	Mode Mode
	// Folder optionally restricts the search to a vault subfolder
	// (relative to the vault root, like all vault paths).
	Folder string
	// MatchTypes optionally restricts which match types are considered.
	// Empty means all of filename, heading, tag and content.
	MatchTypes []MatchType
	// MaxResults limits the number of returned documents. Zero means
	// DefaultMaxResults.
	MaxResults int
	// MaxMatchesPerFile limits the number of matches returned per document.
	// Zero means DefaultMaxMatchesPerFile.
	MaxMatchesPerFile int
	// SnippetLength is the approximate maximum length of a snippet in
	// Unicode characters. Zero means DefaultSnippetLength.
	SnippetLength int
	// CaseSensitive disables the default case-insensitive matching.
	CaseSensitive bool
	// MaxFileBytes limits the size of Markdown files that are read. Zero
	// means DefaultMaxFileBytes. Larger files are skipped and reported.
	MaxFileBytes int64
	// RelevanceAdjustment optionally adds an application-specific bonus
	// (for example from search feedback) to the text relevance of a matched
	// document. It is called with the vault-relative path and content
	// revision. It never changes which documents match and never removes a
	// document; it only adjusts the relevance score used for ordering.
	RelevanceAdjustment func(path, revision string) float64
}

// Match is a single finding inside a document.
type Match struct {
	// ID is stable for the same document content and position:
	// DocumentID + ":" + SHA-256(type, term, line, column, revision).
	ID string `json:"id"`
	// Type is filename, heading, tag or content.
	Type MatchType `json:"type"`
	// Term is the query term that produced this match, as written in the query.
	Term string `json:"term"`
	// Heading is the nearest preceding Markdown heading (or the heading
	// itself for heading matches). Empty when the match is not inside a
	// section, for example in the frontmatter or in the file name.
	Heading string `json:"heading,omitempty"`
	// HeadingLevel is the level (1-6) of Heading.
	HeadingLevel int `json:"heading_level,omitempty"`
	// Line is the 1-based line number of the match. It is 0 for file name
	// matches.
	Line int `json:"line"`
	// Column is the 1-based Unicode character position of the match within
	// the line (or within the file name for file name matches).
	Column int `json:"column"`
	// Snippet shows the match in its line context with the original spelling.
	Snippet string `json:"snippet"`
}

// DocumentResult summarises all matches of one Markdown file.
type DocumentResult struct {
	// ID identifies this result within the search: SearchID + ":" + DocumentID.
	ID string `json:"id"`
	// DocumentID is the SHA-256 of the vault-relative path. It is stable
	// across searches for the same path.
	DocumentID string `json:"document_id"`
	// Path is the vault-relative path with forward slashes.
	Path string `json:"path"`
	// Name is the file name.
	Name string `json:"name"`
	// Score is the relevance score of the document.
	Score float64 `json:"score"`
	// MatchedTerms lists the query terms that matched this document.
	MatchedTerms []string `json:"matched_terms"`
	// Revision is the SHA-256 revision of the content the result is based on.
	Revision string `json:"revision"`
	// TotalMatches is the number of matches before MaxMatchesPerFile was applied.
	TotalMatches int `json:"total_matches"`
	// Matches are the returned matches (at most MaxMatchesPerFile), ordered
	// by line and column.
	Matches []Match `json:"matches"`
}

// SkippedFile records a file or directory that could not be searched. A
// problem with a single file never aborts the whole search.
type SkippedFile struct {
	Path   string `json:"path"`
	Reason string `json:"reason"`
	Error  string `json:"error"`
}

// Response is the structured result of a search.
type Response struct {
	SearchID       string           `json:"search_id"`
	Query          string           `json:"query"`
	Mode           Mode             `json:"mode"`
	Terms          []string         `json:"terms"`
	CaseSensitive  bool             `json:"case_sensitive"`
	Results        []DocumentResult `json:"results"`
	TotalDocuments int              `json:"total_documents"`
	Truncated      bool             `json:"truncated"`
	ScannedFiles   int              `json:"scanned_files"`
	Skipped        []SkippedFile    `json:"skipped,omitempty"`
	DurationMs     int64            `json:"duration_ms"`
}

type queryTerm struct {
	Text    string // as written in the query
	Tag     bool
	TagName string // without the leading '#'
}

type config struct {
	terms             []queryTerm
	mode              Mode
	folder            string
	types             map[MatchType]bool
	maxResults        int
	maxMatchesPerFile int
	snippetLength     int
	caseSensitive     bool
	maxFileBytes      int64
	adjust            func(path, revision string) float64
}

// Search runs a local search on the vault. It returns an error only for
// invalid queries, invalid options, a missing or inaccessible folder or a
// nil vault. Problems with single files are reported in Response.Skipped.
func Search(vault *filesystem.Vault, opts Options) (*Response, error) {
	if vault == nil {
		return nil, fmt.Errorf("%w: vault must not be nil", ErrInvalidOption)
	}
	cfg, err := normalize(opts)
	if err != nil {
		return nil, err
	}

	start := time.Now()
	searchID, err := newSearchID()
	if err != nil {
		return nil, err
	}

	resp := &Response{
		SearchID:      searchID,
		Query:         opts.Query,
		Mode:          cfg.mode,
		Terms:         make([]string, len(cfg.terms)),
		CaseSensitive: cfg.caseSensitive,
		Results:       []DocumentResult{},
	}
	for i, t := range cfg.terms {
		resp.Terms[i] = t.Text
	}

	s := &searcher{vault: vault, cfg: cfg, searchID: searchID}
	if err := s.walk(cfg.folder, true, resp); err != nil {
		return nil, err
	}

	// The collector retained only the best maxResults documents while
	// counting every matching document, so memory stays bounded even for
	// large vaults with many matches.
	sort.SliceStable(s.kept, func(i, j int) bool {
		return documentBetter(s.kept[i], s.kept[j])
	})
	resp.Results = append(resp.Results, s.kept...)
	if resp.Results == nil {
		resp.Results = []DocumentResult{}
	}
	resp.TotalDocuments = s.total
	resp.Truncated = s.total > len(resp.Results)
	resp.DurationMs = time.Since(start).Milliseconds()
	return resp, nil
}

// documentBetter reports whether a ranks before b in the documented result
// order: higher score, then more matched terms, then lexicographically
// smaller path.
func documentBetter(a, b DocumentResult) bool {
	if a.Score != b.Score {
		return a.Score > b.Score
	}
	if len(a.MatchedTerms) != len(b.MatchedTerms) {
		return len(a.MatchedTerms) > len(b.MatchedTerms)
	}
	return a.Path < b.Path
}

// normalize validates the options and applies defaults.
func normalize(opts Options) (*config, error) {
	cfg := &config{
		folder:            opts.Folder,
		maxResults:        opts.MaxResults,
		maxMatchesPerFile: opts.MaxMatchesPerFile,
		snippetLength:     opts.SnippetLength,
		caseSensitive:     opts.CaseSensitive,
		maxFileBytes:      opts.MaxFileBytes,
		adjust:            opts.RelevanceAdjustment,
	}

	mode := Mode(strings.ToLower(strings.TrimSpace(string(opts.Mode))))
	switch mode {
	case "", ModeAND:
		cfg.mode = ModeAND
	case ModeOR:
		cfg.mode = ModeOR
	default:
		return nil, fmt.Errorf("%w: unknown mode %q (use \"and\" or \"or\")", ErrInvalidOption, opts.Mode)
	}

	cfg.types = map[MatchType]bool{}
	if len(opts.MatchTypes) == 0 {
		for _, t := range []MatchType{MatchFilename, MatchHeading, MatchTag, MatchContent} {
			cfg.types[t] = true
		}
	} else {
		for _, t := range opts.MatchTypes {
			switch t {
			case MatchFilename, MatchHeading, MatchTag, MatchContent:
				cfg.types[t] = true
			default:
				return nil, fmt.Errorf("%w: unknown match type %q", ErrInvalidOption, t)
			}
		}
	}

	if cfg.maxResults < 0 {
		return nil, fmt.Errorf("%w: MaxResults must not be negative", ErrInvalidOption)
	}
	if cfg.maxResults == 0 {
		cfg.maxResults = DefaultMaxResults
	}
	if cfg.maxResults > MaxResultsLimit {
		return nil, fmt.Errorf("%w: MaxResults %d exceeds the limit of %d", ErrInvalidOption, cfg.maxResults, MaxResultsLimit)
	}
	if cfg.maxMatchesPerFile < 0 {
		return nil, fmt.Errorf("%w: MaxMatchesPerFile must not be negative", ErrInvalidOption)
	}
	if cfg.maxMatchesPerFile == 0 {
		cfg.maxMatchesPerFile = DefaultMaxMatchesPerFile
	}
	if cfg.maxMatchesPerFile > MaxMatchesPerFileLimit {
		return nil, fmt.Errorf("%w: MaxMatchesPerFile %d exceeds the limit of %d", ErrInvalidOption, cfg.maxMatchesPerFile, MaxMatchesPerFileLimit)
	}
	if cfg.snippetLength < 0 {
		return nil, fmt.Errorf("%w: SnippetLength must not be negative", ErrInvalidOption)
	}
	if cfg.snippetLength == 0 {
		cfg.snippetLength = DefaultSnippetLength
	}
	if cfg.snippetLength > MaxSnippetLengthLimit {
		return nil, fmt.Errorf("%w: SnippetLength %d exceeds the limit of %d", ErrInvalidOption, cfg.snippetLength, MaxSnippetLengthLimit)
	}
	if cfg.maxFileBytes < 0 {
		return nil, fmt.Errorf("%w: MaxFileBytes must not be negative", ErrInvalidOption)
	}
	if cfg.maxFileBytes == 0 {
		cfg.maxFileBytes = DefaultMaxFileBytes
	}
	if cfg.maxFileBytes > MaxFileBytesLimit {
		return nil, fmt.Errorf("%w: MaxFileBytes %d exceeds the limit of %d", ErrInvalidOption, cfg.maxFileBytes, MaxFileBytesLimit)
	}

	if len(opts.Query) > MaxQueryBytes {
		return nil, fmt.Errorf("%w: query exceeds %d bytes", ErrInvalidQuery, MaxQueryBytes)
	}
	if !utf8.ValidString(opts.Query) {
		return nil, fmt.Errorf("%w: query is not valid UTF-8", ErrInvalidQuery)
	}
	rawTerms, err := splitQuery(opts.Query)
	if err != nil {
		return nil, err
	}
	if len(rawTerms) > MaxQueryTerms {
		return nil, fmt.Errorf("%w: query contains more than %d terms", ErrInvalidQuery, MaxQueryTerms)
	}
	for _, raw := range rawTerms {
		if len(raw) > MaxTermBytes {
			return nil, fmt.Errorf("%w: query term exceeds %d bytes", ErrInvalidQuery, MaxTermBytes)
		}
	}
	seen := make(map[string]bool, len(rawTerms))
	for _, raw := range rawTerms {
		key := raw
		if !cfg.caseSensitive {
			key = strings.ToLower(raw)
		}
		if seen[key] {
			continue
		}
		seen[key] = true

		term := queryTerm{Text: raw}
		if strings.HasPrefix(raw, "#") {
			name := raw[1:]
			if !isValidTagName(name) {
				return nil, fmt.Errorf("%w: %q is not a valid tag term", ErrInvalidQuery, raw)
			}
			term.Tag = true
			term.TagName = name
		}
		cfg.terms = append(cfg.terms, term)
	}
	if len(cfg.terms) == 0 {
		return nil, ErrEmptyQuery
	}
	return cfg, nil
}

// splitQuery splits a query into terms. Whitespace separates terms; double
// quotes group words into one phrase term.
func splitQuery(query string) ([]string, error) {
	var terms []string
	var b strings.Builder
	inQuote := false
	flush := func() {
		if b.Len() > 0 {
			terms = append(terms, b.String())
			b.Reset()
		}
	}
	for _, r := range query {
		switch {
		case r == '"':
			inQuote = !inQuote
		case unicode.IsSpace(r) && !inQuote:
			flush()
		default:
			b.WriteRune(r)
		}
	}
	if inQuote {
		return nil, fmt.Errorf("%w: unterminated quote", ErrInvalidQuery)
	}
	flush()
	return terms, nil
}

type searcher struct {
	vault    *filesystem.Vault
	cfg      *config
	searchID string
	kept     []DocumentResult
	total    int
}

// addResult retains the best cfg.maxResults documents while counting every
// matching document. Insertion keeps the slice ordered best first.
func (s *searcher) addResult(r DocumentResult) {
	s.total++
	limit := s.cfg.maxResults
	if len(s.kept) >= limit && !documentBetter(r, s.kept[len(s.kept)-1]) {
		return
	}
	idx := sort.Search(len(s.kept), func(i int) bool {
		return documentBetter(r, s.kept[i])
	})
	if len(s.kept) < limit {
		// grow below by the single append below
	} else {
		s.kept = s.kept[:limit-1]
	}
	s.kept = append(s.kept, DocumentResult{})
	copy(s.kept[idx+1:], s.kept[idx:])
	s.kept[idx] = r
}

// walk traverses a vault folder using the vault API. Hidden entries (names
// starting with ".") and symbolic links are skipped; only Markdown files
// are searched. A failure of the starting folder aborts the search; a
// failure of a subfolder during the walk is recorded as skipped.
func (s *searcher) walk(dir string, root bool, resp *Response) error {
	return s.walkDepth(dir, root, 0, resp)
}

func (s *searcher) walkDepth(dir string, root bool, depth int, resp *Response) error {
	if depth > MaxSearchDepth {
		rel := dir
		if rel == "" {
			rel = "."
		}
		resp.Skipped = append(resp.Skipped, SkippedFile{
			Path:   rel,
			Reason: SkipError,
			Error:  fmt.Sprintf("search recursion exceeds %d levels", MaxSearchDepth),
		})
		return nil
	}
	entries, err := s.vault.List(dir)
	if err != nil {
		if root || errors.Is(err, filesystem.ErrUnavailable) {
			return fmt.Errorf("search folder %q: %w", displayDir(dir), err)
		}
		resp.Skipped = append(resp.Skipped, skippedFromError(displayDir(dir), err))
		return nil
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name, ".") {
			continue
		}
		switch entry.Kind {
		case filesystem.KindDirectory:
			if err := s.walkDepth(entry.Path, false, depth+1, resp); err != nil {
				return err
			}
		case filesystem.KindFile:
			if !isMarkdownName(entry.Name) {
				continue
			}
			if err := s.searchFile(entry.Path, resp); err != nil {
				return err
			}
		}
		// KindSymlink entries are neither followed nor searched.
	}
	return nil
}

func (s *searcher) searchFile(rel string, resp *Response) error {
	resp.ScannedFiles++
	res, err := s.vault.Read(rel, filesystem.ReadOptions{MaxBytes: s.cfg.maxFileBytes})
	if err != nil {
		// An unavailable vault aborts the search instead of looking like a
		// partial or empty result.
		if errors.Is(err, filesystem.ErrUnavailable) {
			return fmt.Errorf("search file %q: %w", rel, err)
		}
		resp.Skipped = append(resp.Skipped, skippedFromError(rel, err))
		return nil
	}
	doc := analyzeDocument(rel, res.Entry.Name, res.Revision, string(res.Content))
	if result, ok := s.evaluate(doc); ok {
		s.addResult(result)
	}
	return nil
}

func (s *searcher) evaluate(doc *document) (DocumentResult, bool) {
	cfg := s.cfg
	type termHit struct {
		filename bool
		tag      bool
		heading  bool
		content  int
	}
	hits := make([]termHit, len(cfg.terms))
	matches := matchCollector{limit: cfg.maxMatchesPerFile}

	for ti, term := range cfg.terms {
		hit := &hits[ti]

		if term.Tag {
			if cfg.types[MatchTag] {
				for _, occ := range doc.tags {
					if !eqFold(occ.name, term.TagName, cfg.caseSensitive) {
						continue
					}
					hit.tag = true
					line := doc.lines[occ.line-1]
					m := Match{
						Type:    MatchTag,
						Term:    term.Text,
						Line:    occ.line,
						Column:  utf8.RuneCountInString(line[:occ.start]) + 1,
						Snippet: makeSnippet(line, occ.start, occ.end, cfg.snippetLength),
					}
					if hd := doc.headingAt[occ.line-1]; hd >= 0 {
						m.Heading = doc.headings[hd].title
						m.HeadingLevel = doc.headings[hd].level
					}
					matches.add(m)
				}
			}
			continue
		}

		// Plain terms also match Obsidian tags (by substring of the tag
		// name) when the tag match type is enabled.
		if cfg.types[MatchTag] {
			for _, occ := range doc.tags {
				if idx := indexFold(occ.name, term.Text, cfg.caseSensitive); idx >= 0 {
					hit.tag = true
					line := doc.lines[occ.line-1]
					start := occ.nameStart + idx
					end := start + len(term.Text)
					if idx == 0 && len(term.Text) == len(occ.name) {
						start, end = occ.start, occ.end
					}
					m := Match{
						Type:    MatchTag,
						Term:    term.Text,
						Line:    occ.line,
						Column:  utf8.RuneCountInString(line[:start]) + 1,
						Snippet: makeSnippet(line, start, end, cfg.snippetLength),
					}
					if hd := doc.headingAt[occ.line-1]; hd >= 0 {
						m.Heading = doc.headings[hd].title
						m.HeadingLevel = doc.headings[hd].level
					}
					matches.add(m)
				}
			}
		}

		if cfg.types[MatchFilename] {
			if idx := indexFold(doc.name, term.Text, cfg.caseSensitive); idx >= 0 {
				hit.filename = true
				matches.add(Match{
					Type:    MatchFilename,
					Term:    term.Text,
					Line:    0,
					Column:  utf8.RuneCountInString(doc.name[:idx]) + 1,
					Snippet: makeSnippet(doc.name, idx, idx+len(term.Text), cfg.snippetLength),
				})
			}
		}

		if cfg.types[MatchHeading] {
			for _, hd := range doc.headings {
				if hd.title == "" {
					continue
				}
				for _, idx := range findAllFold(hd.title, term.Text, cfg.caseSensitive) {
					hit.heading = true
					line := doc.lines[hd.lineIndex]
					start := hd.titleStart + idx
					end := start + len(term.Text)
					matches.add(Match{
						Type:         MatchHeading,
						Term:         term.Text,
						Heading:      hd.title,
						HeadingLevel: hd.level,
						Line:         hd.line,
						Column:       utf8.RuneCountInString(line[:start]) + 1,
						Snippet:      makeSnippet(line, start, end, cfg.snippetLength),
					})
				}
			}
		}

		if cfg.types[MatchContent] {
			for i, line := range doc.lines {
				// Heading lines are reported as heading matches. When heading
				// matching is disabled, they are searched as ordinary content
				// so the content search still covers the full Markdown text.
				if line == "" || (doc.headingLines[i] && cfg.types[MatchHeading]) {
					continue
				}
				for _, idx := range findAllFold(line, term.Text, cfg.caseSensitive) {
					hit.content++
					m := Match{
						Type:    MatchContent,
						Term:    term.Text,
						Line:    i + 1,
						Column:  utf8.RuneCountInString(line[:idx]) + 1,
						Snippet: makeSnippet(line, idx, idx+len(term.Text), cfg.snippetLength),
					}
					if hd := doc.headingAt[i]; hd >= 0 {
						m.Heading = doc.headings[hd].title
						m.HeadingLevel = doc.headings[hd].level
					}
					matches.add(m)
				}
			}
		}
	}

	matched := 0
	matchedTerms := make([]string, 0, len(cfg.terms))
	score := 0.0
	for ti, hit := range hits {
		if !hit.filename && !hit.tag && !hit.heading && hit.content == 0 {
			continue
		}
		matched++
		matchedTerms = append(matchedTerms, cfg.terms[ti].Text)
		if hit.filename {
			score += weightFilename
		}
		if hit.tag {
			score += weightTag
		}
		if hit.heading {
			score += weightHeading
		}
		if hit.content > 0 {
			c := weightContent * math.Log(1+float64(hit.content))
			if c > weightContentCap {
				c = weightContentCap
			}
			score += c
		}
	}
	if matched == 0 {
		return DocumentResult{}, false
	}
	if cfg.mode == ModeAND && matched != len(cfg.terms) {
		return DocumentResult{}, false
	}
	score += weightCoverage * float64(matched) / float64(len(cfg.terms))
	if matched == len(cfg.terms) {
		score += weightAllTerms
	}
	if cfg.adjust != nil {
		if bonus := cfg.adjust(doc.path, doc.revision); !math.IsNaN(bonus) && !math.IsInf(bonus, 0) {
			score += bonus
		}
	}

	// The collector kept the most relevant matches up to the limit while
	// counting all of them. Return the kept matches in reading order.
	kept := matches.matches
	totalMatches := matches.total
	sort.SliceStable(kept, func(i, j int) bool {
		if kept[i].Line != kept[j].Line {
			return kept[i].Line < kept[j].Line
		}
		if kept[i].Column != kept[j].Column {
			return kept[i].Column < kept[j].Column
		}
		pi, pj := matchPriority(kept[i].Type), matchPriority(kept[j].Type)
		if pi != pj {
			return pi > pj
		}
		return kept[i].Term < kept[j].Term
	})
	for i := range kept {
		kept[i].ID = matchID(doc.documentID, doc.revision, kept[i])
	}

	return DocumentResult{
		ID:           s.searchID + ":" + doc.documentID,
		DocumentID:   doc.documentID,
		Path:         doc.path,
		Name:         doc.name,
		Score:        score,
		MatchedTerms: matchedTerms,
		Revision:     doc.revision,
		TotalMatches: totalMatches,
		Matches:      kept,
	}, true
}

// matchCollector keeps the best MaxMatchesPerFile matches in the same order
// as the documented priority (type priority, line, column, term) and counts
// every match without retaining the others. This bounds memory for files
// with very many hits while preserving exact TotalMatches counts and the
// stable selection of earlier matches on ties.
type matchCollector struct {
	limit   int
	total   int
	matches []Match
}

func (c *matchCollector) add(m Match) {
	c.total++
	if c.limit <= 0 {
		return
	}
	if len(c.matches) < c.limit {
		c.insert(m)
		return
	}
	// At capacity: only replace the worst kept match if the new one ranks
	// strictly earlier. Equal matches keep the earlier-collected entry,
	// matching the previous stable sort.
	if !matchBefore(m, c.matches[len(c.matches)-1]) {
		return
	}
	c.matches = c.matches[:len(c.matches)-1]
	c.insert(m)
}

func (c *matchCollector) insert(m Match) {
	idx := sort.Search(len(c.matches), func(i int) bool {
		return matchBefore(m, c.matches[i])
	})
	c.matches = append(c.matches, Match{})
	copy(c.matches[idx+1:], c.matches[idx:])
	c.matches[idx] = m
}

func matchBefore(a, b Match) bool {
	pa, pb := matchPriority(a.Type), matchPriority(b.Type)
	if pa != pb {
		return pa > pb
	}
	if a.Line != b.Line {
		return a.Line < b.Line
	}
	if a.Column != b.Column {
		return a.Column < b.Column
	}
	return a.Term < b.Term
}

func matchPriority(t MatchType) int {
	switch t {
	case MatchFilename:
		return 4
	case MatchTag:
		return 3
	case MatchHeading:
		return 2
	default:
		return 1
	}
}

func isMarkdownName(name string) bool {
	return len(name) >= 3 && strings.EqualFold(name[len(name)-3:], ".md")
}

func displayDir(dir string) string {
	if dir == "" {
		return "."
	}
	return dir
}

func skippedFromError(rel string, err error) SkippedFile {
	reason := SkipError
	switch {
	case errors.Is(err, fs.ErrPermission):
		reason = SkipUnreadable
	case errors.Is(err, filesystem.ErrNotText):
		reason = SkipInvalidUTF8
	case errors.Is(err, filesystem.ErrBinaryFile):
		reason = SkipBinary
	case errors.Is(err, filesystem.ErrTooLarge):
		reason = SkipTooLarge
	case errors.Is(err, filesystem.ErrNotFound),
		errors.Is(err, filesystem.ErrOutsideVault),
		errors.Is(err, filesystem.ErrBrokenLink),
		errors.Is(err, filesystem.ErrInvalidPath),
		errors.Is(err, filesystem.ErrIsDirectory),
		errors.Is(err, filesystem.ErrNotDirectory):
		reason = SkipVanished
	}
	return SkippedFile{Path: rel, Reason: reason, Error: err.Error()}
}

func newSearchID() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", fmt.Errorf("cannot generate search id: %w", err)
	}
	return hex.EncodeToString(b[:]), nil
}

func sha256Hex(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

// matchID returns the content-stable identity of a match.
func matchID(documentID, revision string, m Match) string {
	key := string(m.Type) + "\x00" + m.Term + "\x00" + strconv.Itoa(m.Line) + "\x00" + strconv.Itoa(m.Column) + "\x00" + revision
	return documentID + ":" + sha256Hex(key)
}
