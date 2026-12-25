package mcp

import (
	"context"
	"errors"
	"fmt"
	"strings"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"obsidian-mcp/internal/search"
)

type searchInput struct {
	Query             string   `json:"query" jsonschema:"Search query: whitespace-separated literal terms (no regex, no wildcards); double quotes group a phrase; a term starting with '#' matches an Obsidian tag of exactly that name."`
	Mode              string   `json:"mode,omitempty" jsonschema:"How multiple terms are combined: AND (every term must match) or OR (at least one term must match). Default AND."`
	Folder            string   `json:"folder,omitempty" jsonschema:"Optional vault-relative folder that limits the search to Markdown files inside it (recursively)."`
	Limit             int      `json:"limit,omitempty" jsonschema:"Maximum number of documents returned. Omit or 0 for the default 20."`
	MatchTypes        []string `json:"match_types,omitempty" jsonschema:"Optional list of match types to include: filename, heading, tag, content. Omit for all match types."`
	MaxMatchesPerFile int      `json:"max_matches_per_file,omitempty" jsonschema:"Maximum number of matches returned per document. Omit or 0 for the default 10."`
	SnippetLength     int      `json:"snippet_length,omitempty" jsonschema:"Maximum snippet length in Unicode characters (including ellipsis markers). Omit or 0 for the default 160."`
	CaseSensitive     bool     `json:"case_sensitive,omitempty" jsonschema:"Match case exactly, including tag names. Default false (case-insensitive)."`
	MaxFileBytes      int64    `json:"max_file_bytes,omitempty" jsonschema:"Maximum size in bytes of a Markdown file that is read; larger files are skipped and reported. Omit or 0 for the default 8 MiB."`
}

// buildSearchOptions validates the tool arguments and maps them to the search
// API. Invalid parameters are rejected before search.Search is called.
func buildSearchOptions(in searchInput) (search.Options, *sdk.CallToolResult) {
	var mode search.Mode
	switch strings.ToUpper(strings.TrimSpace(in.Mode)) {
	case "", "AND":
		mode = search.ModeAND
	case "OR":
		mode = search.ModeOR
	default:
		return search.Options{}, errorResult(codeInvalidSearch,
			fmt.Sprintf("invalid search parameter: mode %q is not supported (use AND or OR)", in.Mode))
	}

	if in.Limit < 0 {
		return search.Options{}, errorResult(codeInvalidSearch, "invalid search parameter: limit must not be negative")
	}
	if in.MaxMatchesPerFile < 0 {
		return search.Options{}, errorResult(codeInvalidSearch, "invalid search parameter: max_matches_per_file must not be negative")
	}
	if in.SnippetLength < 0 {
		return search.Options{}, errorResult(codeInvalidSearch, "invalid search parameter: snippet_length must not be negative")
	}
	if in.MaxFileBytes < 0 {
		return search.Options{}, errorResult(codeInvalidSearch, "invalid search parameter: max_file_bytes must not be negative")
	}

	var types []search.MatchType
	for _, raw := range in.MatchTypes {
		t := search.MatchType(strings.ToLower(strings.TrimSpace(raw)))
		switch t {
		case search.MatchFilename, search.MatchHeading, search.MatchTag, search.MatchContent:
			types = append(types, t)
		default:
			return search.Options{}, errorResult(codeInvalidSearch,
				fmt.Sprintf("invalid search parameter: unknown match type %q (allowed: filename, heading, tag, content)", raw))
		}
	}

	return search.Options{
		Query:             in.Query,
		Mode:              mode,
		Folder:            in.Folder,
		MatchTypes:        types,
		MaxResults:        in.Limit,
		MaxMatchesPerFile: in.MaxMatchesPerFile,
		SnippetLength:     in.SnippetLength,
		CaseSensitive:     in.CaseSensitive,
		MaxFileBytes:      in.MaxFileBytes,
	}, nil
}

func (t *tools) search(_ context.Context, _ *sdk.CallToolRequest, in searchInput) (*sdk.CallToolResult, *search.Response, error) {
	opts, bad := buildSearchOptions(in)
	if bad != nil {
		return bad, nil, nil
	}

	// Feedback only adds a bonus to the text relevance and never changes
	// which documents match. If feedback storage is temporarily unavailable,
	// the normal search still runs.
	if t.feedback != nil {
		weights, werr := t.feedback.SearchWeights()
		if werr != nil {
			t.logger.Warn("feedback weights unavailable; searching without feedback", "error", werr)
			t.recordStorageFailure(werr)
		} else {
			opts.RelevanceAdjustment = weights.Bonus
		}
	}

	resp, err := search.Search(t.vault, opts)
	if err != nil {
		switch {
		case errors.Is(err, search.ErrEmptyQuery):
			return errorResult(codeInvalidSearch, "invalid search parameter: query must contain at least one term"), nil, nil
		case errors.Is(err, search.ErrInvalidQuery), errors.Is(err, search.ErrInvalidOption):
			// These messages only describe the query or option syntax.
			return errorResult(codeInvalidSearch, err.Error()), nil, nil
		default:
			// Remaining errors come from the vault API for the starting folder.
			return t.vaultError("vault_search", []string{in.Folder}, err), nil, nil
		}
	}

	// File-level problems never abort the search; they are reported in
	// Skipped. Strip the absolute vault root from their diagnostics so the
	// result only exposes vault-relative paths.
	root := t.vault.Root()
	for i := range resp.Skipped {
		resp.Skipped[i].Error = sanitizePaths(resp.Skipped[i].Error, root)
	}

	// Remember the search and its result identities so a later
	// vault_feedback call can be validated server-side. A recording failure
	// must not hide or fail the search results. Once the search is stored, a
	// later retention failure is only a diagnostic warning and does not make
	// the search or the storage appear failed.
	if t.feedback != nil {
		outcome, rerr := t.feedback.RecordSearch(resp)
		if rerr != nil {
			t.logger.Warn("cannot record search for feedback", "error", rerr)
			t.recordStorageFailure(rerr)
		} else if outcome.RetentionError != nil {
			t.logger.Warn("cannot prune search history", "error", outcome.RetentionError)
		}
	}
	return nil, resp, nil
}
