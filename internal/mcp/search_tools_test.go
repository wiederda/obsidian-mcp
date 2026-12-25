package mcp

import (
	"bytes"
	"log/slog"
	"strings"
	"testing"

	"obsidian-mcp/internal/search"
)

func searchFixture(t *testing.T) *fixture {
	t.Helper()
	f := newFixture(t)
	f.write("notes/alpha.md", "# Alpha\n\nGemeinsamer Begriff alpha\n\n#projekt\n")
	f.write("notes/beta.md", "# Beta\n\nGemeinsamer Begriff beta\n")
	f.write("archive/gamma.md", "# Gamma\n\nGemeinsamer Begriff alpha\n")
	f.write("other.txt", "Gemeinsamer Begriff alpha\n")
	return f
}

func resultPaths(resp search.Response) []string {
	out := make([]string, 0, len(resp.Results))
	for _, r := range resp.Results {
		out = append(out, r.Path)
	}
	return out
}

func TestVaultSearchDefaultsAndModes(t *testing.T) {
	f := searchFixture(t)

	// Defaults: mode AND, case-insensitive, limit 20, only Markdown files.
	out := decodeStructured[search.Response](t, f.callOK("vault_search", map[string]any{
		"query": "Gemeinsamer Begriff",
	}))
	if out.Mode != search.ModeAND {
		t.Errorf("default mode = %q, want %q", out.Mode, search.ModeAND)
	}
	if out.TotalDocuments != 3 || len(out.Results) != 3 {
		t.Fatalf("AND result documents = %d (%v), want 3", out.TotalDocuments, resultPaths(out))
	}
	if out.Truncated {
		t.Error("AND result is marked truncated although all documents fit")
	}
	for _, r := range out.Results {
		if r.Path == "other.txt" {
			t.Error("search returned a non-Markdown file")
		}
		if len(r.Matches) == 0 {
			t.Errorf("document %s has no matches", r.Path)
		}
	}

	// AND: all terms must match; beta does not contain alpha.
	out = decodeStructured[search.Response](t, f.callOK("vault_search", map[string]any{
		"query": "Gemeinsamer alpha",
		"mode":  "AND",
	}))
	if got := strings.Join(resultPaths(out), ","); got != "notes/alpha.md,archive/gamma.md" {
		t.Errorf("AND results = %s, want notes/alpha.md,archive/gamma.md", got)
	}

	// OR: at least one term must match; beta matches "beta".
	out = decodeStructured[search.Response](t, f.callOK("vault_search", map[string]any{
		"query": "alpha beta",
		"mode":  "OR",
	}))
	if out.Mode != search.ModeOR {
		t.Errorf("OR mode = %q, want %q", out.Mode, search.ModeOR)
	}
	if out.TotalDocuments != 3 || len(out.Results) != 3 {
		t.Errorf("OR result documents = %d (%v), want 3", out.TotalDocuments, resultPaths(out))
	}

	// Mode is accepted case-insensitively.
	out = decodeStructured[search.Response](t, f.callOK("vault_search", map[string]any{
		"query": "Gemeinsamer",
		"mode":  "or",
	}))
	if out.Mode != search.ModeOR {
		t.Errorf("lowercase mode = %q, want %q", out.Mode, search.ModeOR)
	}
}

func TestVaultSearchFolderLimitAndOptions(t *testing.T) {
	f := searchFixture(t)

	// Folder restricts the search recursively to that folder.
	out := decodeStructured[search.Response](t, f.callOK("vault_search", map[string]any{
		"query":  "Gemeinsamer",
		"folder": "notes",
	}))
	if out.ScannedFiles != 2 {
		t.Errorf("scanned files in folder notes = %d, want 2", out.ScannedFiles)
	}
	if len(out.Results) != 2 {
		t.Fatalf("folder results = %v, want 2 documents", resultPaths(out))
	}
	for _, r := range out.Results {
		if !strings.HasPrefix(r.Path, "notes/") {
			t.Errorf("folder search returned %q outside notes", r.Path)
		}
	}

	// Limit restricts the number of returned documents and marks truncation.
	out = decodeStructured[search.Response](t, f.callOK("vault_search", map[string]any{
		"query": "Gemeinsamer",
		"limit": 1,
	}))
	if out.TotalDocuments != 3 {
		t.Errorf("total documents with limit 1 = %d, want 3", out.TotalDocuments)
	}
	if len(out.Results) != 1 {
		t.Errorf("returned documents with limit 1 = %d, want 1", len(out.Results))
	}
	if !out.Truncated {
		t.Error("result with limit 1 is not marked truncated")
	}

	// Case sensitivity.
	out = decodeStructured[search.Response](t, f.callOK("vault_search", map[string]any{
		"query":          "gemeinsamer",
		"case_sensitive": true,
	}))
	if len(out.Results) != 0 {
		t.Errorf("case-sensitive search for lowercase term returned %v", resultPaths(out))
	}
	if !out.CaseSensitive {
		t.Error("case_sensitive flag not reflected in response")
	}
	out = decodeStructured[search.Response](t, f.callOK("vault_search", map[string]any{
		"query":          "Gemeinsamer",
		"case_sensitive": true,
	}))
	if len(out.Results) != 3 {
		t.Errorf("case-sensitive search for exact term returned %d documents, want 3", len(out.Results))
	}

	// Match type restriction and tag search.
	out = decodeStructured[search.Response](t, f.callOK("vault_search", map[string]any{
		"query":       "#projekt",
		"match_types": []string{"tag"},
	}))
	if len(out.Results) != 1 || out.Results[0].Path != "notes/alpha.md" {
		t.Errorf("tag search results = %v, want [notes/alpha.md]", resultPaths(out))
	}
	if out.Results[0].Matches[0].Type != search.MatchTag {
		t.Errorf("match type = %q, want tag", out.Results[0].Matches[0].Type)
	}

	out = decodeStructured[search.Response](t, f.callOK("vault_search", map[string]any{
		"query":       "alpha",
		"match_types": []string{"filename"},
	}))
	for _, r := range out.Results {
		for _, m := range r.Matches {
			if m.Type != search.MatchFilename {
				t.Errorf("filename-only search returned match type %q in %s", m.Type, r.Path)
			}
		}
	}

	// Snippet length, matches per file and max file size are passed through.
	f.write("notes/many.md", strings.Repeat("alpha beta\n", 30))
	out = decodeStructured[search.Response](t, f.callOK("vault_search", map[string]any{
		"query":                "alpha",
		"folder":               "notes",
		"max_matches_per_file": 3,
		"snippet_length":       20,
	}))
	for _, r := range out.Results {
		if len(r.Matches) > 3 {
			t.Errorf("document %s has %d matches, want at most 3", r.Path, len(r.Matches))
		}
		for _, m := range r.Matches {
			if n := len([]rune(m.Snippet)); n > 20 {
				t.Errorf("snippet %q has %d characters, want at most 20", m.Snippet, n)
			}
		}
	}
	if len(out.Results) > 3 {
		t.Errorf("returned %d documents, want at most default limit", len(out.Results))
	}

	// Files above max_file_bytes are skipped, not an error.
	out = decodeStructured[search.Response](t, f.callOK("vault_search", map[string]any{
		"query":          "Gemeinsamer",
		"max_file_bytes": 5,
	}))
	if len(out.Results) != 0 {
		t.Errorf("search with max_file_bytes=5 returned %v, want none", resultPaths(out))
	}
	if len(out.Skipped) != 4 {
		t.Errorf("skipped files = %d, want 4", len(out.Skipped))
	}
}

func TestVaultSearchInvalidInput(t *testing.T) {
	f := searchFixture(t)

	cases := []struct {
		name string
		args map[string]any
		code string
	}{
		{"empty query", map[string]any{"query": "   "}, codeInvalidSearch},
		{"unterminated quote", map[string]any{"query": `"offen`}, codeInvalidSearch},
		{"invalid tag", map[string]any{"query": "#"}, codeInvalidSearch},
		{"invalid mode", map[string]any{"query": "alpha", "mode": "XOR"}, codeInvalidSearch},
		{"negative limit", map[string]any{"query": "alpha", "limit": -1}, codeInvalidSearch},
		{"negative max_matches_per_file", map[string]any{"query": "alpha", "max_matches_per_file": -1}, codeInvalidSearch},
		{"negative snippet_length", map[string]any{"query": "alpha", "snippet_length": -1}, codeInvalidSearch},
		{"negative max_file_bytes", map[string]any{"query": "alpha", "max_file_bytes": -1}, codeInvalidSearch},
		{"unknown match type", map[string]any{"query": "alpha", "match_types": []string{"regex"}}, codeInvalidSearch},
		{"missing folder", map[string]any{"query": "alpha", "folder": "missing"}, codeNotFound},
		{"file as folder", map[string]any{"query": "alpha", "folder": "notes/alpha.md"}, codeNotDirectory},
		{"folder traversal", map[string]any{"query": "alpha", "folder": "../outside"}, codeInvalidPath},
		{"absolute folder", map[string]any{"query": "alpha", "folder": "C:/Windows"}, codeInvalidPath},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f.callError("vault_search", tc.args, tc.code)
		})
	}

	// Invalid calls must not stop the server or affect subsequent calls.
	out := decodeStructured[search.Response](t, f.callOK("vault_search", map[string]any{"query": "Gemeinsamer"}))
	if len(out.Results) != 3 {
		t.Errorf("search after invalid calls returned %d results, want 3", len(out.Results))
	}
}

func TestVaultSearchRetentionFailureKeepsResultsAndStorageAvailable(t *testing.T) {
	var logs bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelWarn}))
	f := newFixtureWithSetupAndLogger(t, 0, nil, logger)
	f.write("notes/a.md", "# A\n\nGemeinsamer Begriff\n")
	f.write("notes/b.md", "# B\n\nGemeinsamer Begriff\n")
	installRetentionFailure(t, f.store.Path())

	out := decodeStructured[search.Response](t, f.callOK("vault_search", map[string]any{"query": "Gemeinsamer"}))
	if len(out.Results) != 2 || out.SearchID == "" {
		t.Fatalf("search after retention failure = %+v, want two results with search_id", out)
	}
	if got := logs.String(); !strings.Contains(got, "cannot prune search history") || !strings.Contains(got, "injected retention failure") {
		t.Errorf("retention failure was not logged as a warning: %q", got)
	}
	st := mustStatus(t, f.session)
	if st.Status != statusOK || st.Components.Storage != componentAvailable {
		t.Errorf("status after retention failure = %+v, want ok with storage available", st)
	}
	// The stored search remains usable for feedback after the retention warning.
	fb := decodeStructured[feedbackOutput](t, f.callOK("vault_feedback", feedbackArgs(out.SearchID, resultByPath(t, out, "notes/a.md"), "useful", "")))
	if fb.FeedbackID <= 0 {
		t.Errorf("feedback after retention failure = %+v, want stored event", fb)
	}
}

func TestSanitizePathsRemovesVaultRoot(t *testing.T) {
	root := `C:\Users\test\vault`
	got := sanitizePaths(`open C:\Users\test\vault\notes\a.md: permission denied`, root)
	if strings.Contains(got, root) {
		t.Errorf("sanitizePaths left the vault root in %q", got)
	}
	if !strings.Contains(got, `notes\a.md`) {
		t.Errorf("sanitizePaths lost the relative path: %q", got)
	}
	if got := sanitizePaths("", root); got != "" {
		t.Errorf("sanitizePaths of empty text = %q", got)
	}
}
