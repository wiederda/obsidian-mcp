package mcp

import (
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"obsidian-mcp/internal/feedback"
	"obsidian-mcp/internal/search"
	"obsidian-mcp/internal/storage"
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

func structuredFieldMap(t *testing.T, res *sdk.CallToolResult) map[string]any {
	t.Helper()
	raw, err := json.Marshal(res.StructuredContent)
	if err != nil {
		t.Fatalf("marshal structured content: %v", err)
	}
	var fields map[string]any
	if err := json.Unmarshal(raw, &fields); err != nil {
		t.Fatalf("unmarshal structured content: %v (%s)", err, raw)
	}
	return fields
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
	if first.ScoreAfter == nil || *first.ScoreAfter != 1 {
		t.Errorf("ScoreAfter after one useful rating = %v, want 1", first.ScoreAfter)
	}
	if first.ScoreError != "" {
		t.Errorf("ScoreError after successful score lookup = %q, want empty", first.ScoreError)
	}
	firstFields := structuredFieldMap(t, res)
	if got, ok := firstFields["score_after"].(float64); !ok || got != 1 {
		t.Errorf("structured score_after after one useful rating = %v, want 1", firstFields["score_after"])
	}
	if _, ok := firstFields["score_error"]; ok {
		t.Errorf("structured score_error present on success: %v", firstFields["score_error"])
	}

	res = f.callOK("vault_feedback", feedbackArgs(found.SearchID, resultB, "not_useful", ""))
	second := decodeStructured[feedbackOutput](t, res)
	if second.FeedbackID <= first.FeedbackID || second.Path != "notes/b.md" || second.Rating != "not_useful" {
		t.Errorf("second feedback output = %+v", second)
	}
	if second.ScoreAfter == nil || *second.ScoreAfter != 0 {
		t.Errorf("ScoreAfter after useful+not_useful = %v, want valid 0", second.ScoreAfter)
	}
	if second.ScoreError != "" {
		t.Errorf("ScoreError for valid score 0 = %q, want empty", second.ScoreError)
	}
	secondFields := structuredFieldMap(t, res)
	if got, ok := secondFields["score_after"].(float64); !ok || got != 0 {
		t.Errorf("structured score_after after useful+not_useful = %v, want valid 0", secondFields["score_after"])
	}
	if _, ok := secondFields["score_error"]; ok {
		t.Errorf("structured score_error present for valid score 0: %v", secondFields["score_error"])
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

func TestVaultFeedbackScoreFailureKeepsStoredFeedback(t *testing.T) {
	scoreErr := errors.New("injected score lookup failure")
	scoreCalls := 0
	f := newFixtureWithSetup(t, 0, func(tl *tools) {
		tl.scoreForRevision = func(path, contentHash string) (feedback.Score, error) {
			scoreCalls++
			return feedback.Score{}, scoreErr
		}
	})
	f.write("notes/a.md", "# A\n\nGemeinsamer Begriff\n")

	found := decodeStructured[search.Response](t, f.callOK("vault_search", map[string]any{"query": "Gemeinsamer"}))
	resultA := resultByPath(t, found, "notes/a.md")

	res := f.callOK("vault_feedback", feedbackArgs(found.SearchID, resultA, "useful", "hilfreich"))
	out := decodeStructured[feedbackOutput](t, res)
	if out.FeedbackID <= 0 || out.SearchID != found.SearchID || out.ResultID != resultA.ID ||
		out.Path != "notes/a.md" || out.Rating != "useful" || out.Reason != "hilfreich" {
		t.Errorf("feedback output after score failure = %+v", out)
	}
	if out.ScoreAfter != nil {
		t.Errorf("ScoreAfter after score failure = %v, want nil", *out.ScoreAfter)
	}
	if out.ScoreError != codeFeedbackStorage {
		t.Errorf("ScoreError after score failure = %q, want %q", out.ScoreError, codeFeedbackStorage)
	}
	if scoreCalls != 1 {
		t.Errorf("score lookup calls = %d, want 1", scoreCalls)
	}
	fields := structuredFieldMap(t, res)
	if value, ok := fields["score_after"]; !ok || value != nil {
		t.Errorf("structured score_after after score failure = %v (present=%v), want explicit null", value, ok)
	}
	if fields["score_error"] != codeFeedbackStorage {
		t.Errorf("structured score_error after score failure = %v, want %q", fields["score_error"], codeFeedbackStorage)
	}

	// The feedback event was stored exactly once and is still retrievable.
	stored, err := feedback.New(f.store).HistoryForDocument("notes/a.md")
	if err != nil {
		t.Fatalf("HistoryForDocument after score failure: %v", err)
	}
	if len(stored) != 1 || stored[0].ID != out.FeedbackID || stored[0].Rating != "useful" {
		t.Errorf("stored feedback after score failure = %+v, want exactly the reported event", stored)
	}
}

func TestVaultFeedbackReportsNoValidScoreWithoutCalculationError(t *testing.T) {
	f := newFixture(t)
	f.write("notes/a.md", "# A\n\nGemeinsamer Begriff\n")

	found := decodeStructured[search.Response](t, f.callOK("vault_search", map[string]any{"query": "Gemeinsamer"}))
	resultA := resultByPath(t, found, "notes/a.md")

	res := f.callOK("vault_feedback", feedbackArgs(found.SearchID, resultA, "neutral", ""))
	out := decodeStructured[feedbackOutput](t, res)
	if out.FeedbackID <= 0 || out.Rating != "neutral" {
		t.Errorf("feedback output for neutral rating = %+v", out)
	}
	if out.ScoreAfter != nil {
		t.Errorf("ScoreAfter for neutral-only ratings = %v, want nil", *out.ScoreAfter)
	}
	if out.ScoreError != "" {
		t.Errorf("ScoreError for neutral-only ratings = %q, want empty", out.ScoreError)
	}
	fields := structuredFieldMap(t, res)
	if value, ok := fields["score_after"]; !ok || value != nil {
		t.Errorf("structured score_after for neutral-only ratings = %v (present=%v), want explicit null", value, ok)
	}
	if _, ok := fields["score_error"]; ok {
		t.Errorf("structured score_error for neutral-only ratings = %v, want absent", fields["score_error"])
	}

	stored, err := f.feedback.HistoryForDocument("notes/a.md")
	if err != nil {
		t.Fatalf("HistoryForDocument for neutral rating: %v", err)
	}
	if len(stored) != 1 || stored[0].ID != out.FeedbackID {
		t.Errorf("stored neutral feedback = %+v, want exactly one event", stored)
	}
}

func TestVaultFeedbackStorageFailureDoesNotStoreEvent(t *testing.T) {
	f := newFixture(t)
	f.write("notes/a.md", "# A\n\nGemeinsamer Begriff\n")

	found := decodeStructured[search.Response](t, f.callOK("vault_search", map[string]any{"query": "Gemeinsamer"}))
	resultA := resultByPath(t, found, "notes/a.md")
	dbPath := f.store.Path()
	if err := f.store.Close(); err != nil {
		t.Fatalf("store.Close: %v", err)
	}

	res := f.callTool("vault_feedback", feedbackArgs(found.SearchID, resultA, "useful", ""))
	if !res.IsError {
		t.Fatalf("vault_feedback with closed SQLite succeeded: %s", toolResultText(res))
	}
	var env toolErrorEnvelope
	if err := json.Unmarshal([]byte(toolResultText(res)), &env); err != nil {
		t.Fatalf("vault_feedback storage error is not structured JSON: %v", err)
	}
	if env.Error.Code != codeFeedbackStorage || !env.Error.Retryable {
		t.Errorf("vault_feedback storage error = %+v, want retryable %s", env.Error, codeFeedbackStorage)
	}

	reopened, err := storage.Open(dbPath)
	if err != nil {
		t.Fatalf("storage.Open after failure: %v", err)
	}
	defer reopened.Close()
	stored, err := feedback.New(reopened).HistoryForDocument("notes/a.md")
	if err != nil {
		t.Fatalf("HistoryForDocument after storage failure: %v", err)
	}
	if len(stored) != 0 {
		t.Errorf("feedback stored despite failed storage operation: %+v", stored)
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
