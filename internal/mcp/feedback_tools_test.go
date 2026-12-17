package mcp

import (
	"os"
	"strings"
	"testing"

	"obsidian-mcp/internal/search"
)

func resultByPath(t *testing.T, resp search.Response, path string) search.DocumentResult {
	t.Helper()
	for _, r := range resp.Results {
		if r.Path == path {
			return r
		}
	}
	t.Fatalf("path %q not in search response (results: %v)", path, resultPaths(resp))
	return search.DocumentResult{}
}

func feedbackArgs(searchID string, result search.DocumentResult, rating, reason string) map[string]any {
	args := map[string]any{
		"search_id": searchID,
		"result_id": result.ID,
		"rating":    rating,
	}
	if reason != "" {
		args["reason"] = reason
	}
	return args
}

func TestVaultFeedbackStoresImmutableEvents(t *testing.T) {
	f := newFixture(t)
	f.write("notes/a.md", "# A\n\nGemeinsamer Begriff\n")
	f.write("notes/b.md", "# B\n\nGemeinsamer Begriff\n")

	found := decodeStructured[search.Response](t, f.callOK("vault_search", map[string]any{"query": "Gemeinsamer"}))
	resultB := resultByPath(t, found, "notes/b.md")

	res := f.callOK("vault_feedback", feedbackArgs(found.SearchID, resultB, "useful", "sehr hilfreich"))
	first := decodeStructured[feedbackOutput](t, res)
	if first.FeedbackID <= 0 || first.Path != "notes/b.md" || first.Rating != "useful" || first.Reason != "sehr hilfreich" {
		t.Errorf("first feedback output = %+v", first)
	}
	if first.SearchID != found.SearchID || first.ResultID != resultB.ID {
		t.Errorf("feedback output lost IDs: %+v", first)
	}
	if first.ScoreAfter != 1 {
		t.Errorf("ScoreAfter after one useful rating = %v, want 1", first.ScoreAfter)
	}

	res = f.callOK("vault_feedback", feedbackArgs(found.SearchID, resultB, "not_useful", ""))
	second := decodeStructured[feedbackOutput](t, res)
	if second.FeedbackID <= first.FeedbackID || second.Path != "notes/b.md" || second.Rating != "not_useful" {
		t.Errorf("second feedback output = %+v", second)
	}
	if second.ScoreAfter != 0 {
		t.Errorf("ScoreAfter after useful+not_useful = %v, want 0", second.ScoreAfter)
	}

	history, err := f.feedback.HistoryForDocument("notes/b.md")
	if err != nil {
		t.Fatalf("HistoryForDocument: %v", err)
	}
	if len(history) != 2 {
		t.Fatalf("history length = %d, want 2", len(history))
	}
	if history[0].ID != first.FeedbackID || history[0].Rating != "useful" || history[0].Reason != "sehr hilfreich" {
		t.Errorf("first event was not preserved: %+v", history[0])
	}
	if history[1].ID != second.FeedbackID || history[1].Rating != "not_useful" {
		t.Errorf("second event = %+v", history[1])
	}
}

func TestVaultFeedbackValidationErrors(t *testing.T) {
	f := newFixture(t)
	f.write("notes/a.md", "# A\n\nGemeinsamer Begriff\n")
	f.write("notes/b.md", "# B\n\nGemeinsamer Begriff\n")

	first := decodeStructured[search.Response](t, f.callOK("vault_search", map[string]any{"query": "Gemeinsamer"}))
	second := decodeStructured[search.Response](t, f.callOK("vault_search", map[string]any{"query": "Gemeinsamer"}))
	resultA := resultByPath(t, first, "notes/a.md")
	foreignA := resultByPath(t, second, "notes/a.md")

	f.callError("vault_feedback", feedbackArgs(first.SearchID, resultA, "great", ""), codeInvalidFeedback)
	f.callError("vault_feedback", feedbackArgs(first.SearchID, resultA, "", ""), codeInvalidFeedback)
	f.callError("vault_feedback", feedbackArgs(first.SearchID, resultA, "useful", strings.Repeat("x", 2001)), codeInvalidFeedback)
	f.callError("vault_feedback", map[string]any{
		"search_id": "does-not-exist", "result_id": resultA.ID, "rating": "useful",
	}, codeUnknownSearch)
	f.callError("vault_feedback", feedbackArgs(first.SearchID, search.DocumentResult{ID: first.SearchID + ":fake"}, "useful", ""), codeUnknownResult)
	f.callError("vault_feedback", feedbackArgs(first.SearchID, foreignA, "useful", ""), codeResultMismatch)

	// A client cannot supply its own path; the schema rejects additional
	// properties before the handler runs.
	injected := feedbackArgs(first.SearchID, resultA, "useful", "")
	injected["path"] = "../outside.md"
	res := f.callTool("vault_feedback", injected)
	if !res.IsError {
		t.Fatalf("vault_feedback accepted a client-supplied path: %s", toolResultText(res))
	}
	if !strings.Contains(toolResultText(res), "path") {
		t.Errorf("schema error for injected path does not mention the property: %s", toolResultText(res))
	}

	// No invalid or injected request stored an event.
	for _, path := range []string{"notes/a.md", "notes/b.md", "../outside.md"} {
		history, err := f.feedback.HistoryForDocument(path)
		if err != nil {
			t.Fatalf("HistoryForDocument(%q): %v", path, err)
		}
		if len(history) != 0 {
			t.Errorf("rejected requests stored feedback for %q: %+v", path, history)
		}
	}
}

func TestVaultFeedbackRejectsChangedOrMissingDocument(t *testing.T) {
	f := newFixture(t)
	f.write("notes/changed.md", "# Changed\n\nGemeinsamer Begriff\n")
	f.write("notes/gone.md", "# Gone\n\nGemeinsamer Begriff\n")

	found := decodeStructured[search.Response](t, f.callOK("vault_search", map[string]any{"query": "Gemeinsamer"}))
	changed := resultByPath(t, found, "notes/changed.md")
	gone := resultByPath(t, found, "notes/gone.md")

	f.write("notes/changed.md", "# Changed\n\nGemeinsamer Begriff, neu\n")
	f.callError("vault_feedback", feedbackArgs(found.SearchID, changed, "useful", ""), codeDocumentChanged)

	if err := os.Remove(f.abs("notes/gone.md")); err != nil {
		t.Fatalf("remove gone.md: %v", err)
	}
	f.callError("vault_feedback", feedbackArgs(found.SearchID, gone, "useful", ""), codeDocumentMissing)

	for _, path := range []string{"notes/changed.md", "notes/gone.md"} {
		history, err := f.feedback.HistoryForDocument(path)
		if err != nil {
			t.Fatalf("HistoryForDocument(%q): %v", path, err)
		}
		if len(history) != 0 {
			t.Errorf("feedback for changed/missing document was stored: %+v", history)
		}
	}
}

func TestVaultSearchUsesFeedbackAsAdditionalFactor(t *testing.T) {
	f := newFixture(t)
	const content = "# Titel\n\nGemeinsamer Begriff\n"
	for _, name := range []string{"a.md", "b.md", "c.md"} {
		f.write(name, content)
	}

	found := decodeStructured[search.Response](t, f.callOK("vault_search", map[string]any{"query": "Gemeinsamer"}))
	if got := strings.Join(resultPaths(found), ","); got != "a.md,b.md,c.md" {
		t.Fatalf("initial order = %s, want a.md,b.md,c.md", got)
	}
	resultC := resultByPath(t, found, "c.md")
	for i := 0; i < 3; i++ {
		f.callOK("vault_feedback", feedbackArgs(found.SearchID, resultC, "useful", ""))
	}

	found = decodeStructured[search.Response](t, f.callOK("vault_search", map[string]any{"query": "Gemeinsamer"}))
	if got := strings.Join(resultPaths(found), ","); got != "c.md,a.md,b.md" {
		t.Errorf("order after positive feedback = %s, want c.md,a.md,b.md", got)
	}
	if found.TotalDocuments != 3 || len(found.Results) != 3 {
		t.Errorf("positive feedback changed the matching set: total=%d results=%v", found.TotalDocuments, resultPaths(found))
	}

	// Negative feedback lowers a.md but keeps it in the results.
	resultA := resultByPath(t, found, "a.md")
	for i := 0; i < 3; i++ {
		f.callOK("vault_feedback", feedbackArgs(found.SearchID, resultA, "not_useful", ""))
	}
	found = decodeStructured[search.Response](t, f.callOK("vault_search", map[string]any{"query": "Gemeinsamer"}))
	if got := strings.Join(resultPaths(found), ","); got != "c.md,b.md,a.md" {
		t.Errorf("order after negative feedback = %s, want c.md,b.md,a.md", got)
	}
	if found.TotalDocuments != 3 || len(found.Results) != 3 {
		t.Errorf("negative feedback removed documents from results: total=%d results=%v", found.TotalDocuments, resultPaths(found))
	}
}
