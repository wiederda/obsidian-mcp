package feedback

import (
	"errors"
	"fmt"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"obsidian-mcp/internal/filesystem"
	"obsidian-mcp/internal/search"
	"obsidian-mcp/internal/storage"
)

type harness struct {
	t     *testing.T
	root  string
	vault *filesystem.Vault
	svc   *Service
}

func newHarness(t *testing.T) *harness {
	t.Helper()
	root := t.TempDir()
	vault, err := filesystem.Open(root)
	if err != nil {
		t.Fatalf("filesystem.Open: %v", err)
	}
	store, err := storage.Open(filepath.Join(t.TempDir(), "feedback.db"))
	if err != nil {
		t.Fatalf("storage.Open: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	return &harness{t: t, root: root, vault: vault, svc: New(store)}
}

func (h *harness) write(rel, content string) {
	h.t.Helper()
	abs := filepath.Join(h.root, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
		h.t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(abs, []byte(content), 0o644); err != nil {
		h.t.Fatalf("write %s: %v", rel, err)
	}
}

func (h *harness) remove(rel string) {
	h.t.Helper()
	if err := os.Remove(filepath.Join(h.root, filepath.FromSlash(rel))); err != nil {
		h.t.Fatalf("remove %s: %v", rel, err)
	}
}

func (h *harness) checker(path string) (string, bool, error) {
	rev, err := h.vault.ExistingRevision(path)
	if err != nil {
		if errors.Is(err, filesystem.ErrNotFound) || errors.Is(err, fs.ErrNotExist) {
			return "", false, nil
		}
		return "", false, err
	}
	return rev, true, nil
}

func (h *harness) searchAndRecord(query string) *search.Response {
	h.t.Helper()
	resp, err := search.Search(h.vault, search.Options{Query: query})
	if err != nil {
		h.t.Fatalf("search.Search: %v", err)
	}
	if err := h.svc.RecordSearch(resp); err != nil {
		h.t.Fatalf("RecordSearch: %v", err)
	}
	return resp
}

func (h *harness) rate(resp *search.Response, path, rating, reason string) (Feedback, error) {
	for _, r := range resp.Results {
		if r.Path == path {
			return h.svc.AddFeedback(FeedbackRequest{
				SearchID: resp.SearchID,
				ResultID: r.ID,
				Rating:   rating,
				Reason:   reason,
			}, h.checker)
		}
	}
	h.t.Fatalf("path %q not in search response", path)
	return Feedback{}, nil
}

func (h *harness) mustRate(resp *search.Response, path, rating, reason string) Feedback {
	h.t.Helper()
	fb, err := h.rate(resp, path, rating, reason)
	if err != nil {
		h.t.Fatalf("rate(%s, %s): %v", path, rating, err)
	}
	return fb
}

func (h *harness) searchWithWeights(query string) *search.Response {
	h.t.Helper()
	weights, err := h.svc.SearchWeights()
	if err != nil {
		h.t.Fatalf("SearchWeights: %v", err)
	}
	resp, err := search.Search(h.vault, search.Options{
		Query:               query,
		RelevanceAdjustment: weights.Bonus,
	})
	if err != nil {
		h.t.Fatalf("search.Search: %v", err)
	}
	return resp
}

func pathsOf(resp *search.Response) []string {
	out := make([]string, 0, len(resp.Results))
	for _, r := range resp.Results {
		out = append(out, r.Path)
	}
	return out
}

func TestComputeScore(t *testing.T) {
	cases := []struct {
		name                    string
		positive, negative, neu int
		valid                   bool
		value                   float64
	}{
		{"only positive", 3, 0, 0, true, 1},
		{"mixed", 2, 1, 0, true, 1.0 / 3.0},
		{"balanced", 1, 1, 0, true, 0},
		{"only negative", 0, 3, 0, true, -1},
		{"only neutral", 0, 0, 5, false, 0},
		{"no ratings", 0, 0, 0, false, 0},
		{"neutral ignored", 2, 1, 7, true, 1.0 / 3.0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			sc := ComputeScore(tc.positive, tc.negative, tc.neu)
			if sc.Valid != tc.valid {
				t.Errorf("Valid = %v, want %v", sc.Valid, tc.valid)
			}
			if math.Abs(sc.Value-tc.value) > 1e-9 {
				t.Errorf("Value = %v, want %v", sc.Value, tc.value)
			}
			if sc.Positive != tc.positive || sc.Negative != tc.negative || sc.Neutral != tc.neu {
				t.Errorf("counts = %+v, want pos=%d neg=%d neutral=%d", sc, tc.positive, tc.negative, tc.neu)
			}
			if sc.Value < -1 || sc.Value > 1 {
				t.Errorf("Value = %v is outside [-1, 1]", sc.Value)
			}
		})
	}
}

func TestRelevanceBonus(t *testing.T) {
	cases := []struct {
		name string
		sc   Score
		want float64
	}{
		{"invalid score", ComputeScore(0, 0, 2), 0},
		{"balanced", ComputeScore(1, 1, 0), 0},
		{"one useful", ComputeScore(1, 0, 0), 2.0 / 3.0},
		{"two useful", ComputeScore(2, 0, 0), 4.0 / 3.0},
		{"three useful full bonus", ComputeScore(3, 0, 0), 2.0},
		{"more than three useful capped", ComputeScore(10, 0, 0), 2.0},
		{"three not_useful full negative", ComputeScore(0, 3, 0), -2.0},
		{"two useful one not_useful", ComputeScore(2, 1, 0), 2.0 / 3.0},
		{"one not_useful", ComputeScore(0, 1, 0), -2.0 / 3.0},
		{"neutral only", ComputeScore(0, 0, 3), 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := RelevanceBonus(tc.sc); math.Abs(got-tc.want) > 1e-9 {
				t.Errorf("RelevanceBonus(%+v) = %v, want %v", tc.sc, got, tc.want)
			}
		})
	}

	// A single rating must stay below the full bonus of three ratings.
	if RelevanceBonus(ComputeScore(1, 0, 0)) >= RelevanceBonus(ComputeScore(3, 0, 0)) {
		t.Error("a single rating is not scaled down compared to three ratings")
	}
}

func TestFeedbackStorageAndHistory(t *testing.T) {
	h := newHarness(t)
	h.write("notes/a.md", "# A\n\nGemeinsamer Begriff\n")
	resp := h.searchAndRecord("Gemeinsamer")

	first := h.mustRate(resp, "notes/a.md", RatingUseful, "sehr hilfreich")
	second := h.mustRate(resp, "notes/a.md", RatingNotUseful, "")
	third := h.mustRate(resp, "notes/a.md", " Neutral ", "unklar")

	if first.ID <= 0 || second.ID <= first.ID || third.ID <= second.ID {
		t.Errorf("feedback IDs are not strictly increasing: %d, %d, %d", first.ID, second.ID, third.ID)
	}
	if first.Path != "notes/a.md" || first.ContentHash == "" || first.CreatedAt.IsZero() {
		t.Errorf("stored feedback is missing identity fields: %+v", first)
	}
	if first.Rating != RatingUseful || first.Reason != "sehr hilfreich" {
		t.Errorf("first feedback = %+v", first)
	}
	if second.Rating != RatingNotUseful || second.Reason != "" {
		t.Errorf("second feedback = %+v", second)
	}
	if third.Rating != RatingNeutral || third.Reason != "unklar" {
		t.Errorf("third feedback = %+v", third)
	}

	history, err := h.svc.HistoryForDocument("notes/a.md")
	if err != nil {
		t.Fatalf("HistoryForDocument: %v", err)
	}
	if len(history) != 3 {
		t.Fatalf("history length = %d, want 3", len(history))
	}
	for i, want := range []string{RatingUseful, RatingNotUseful, RatingNeutral} {
		if history[i].Rating != want || history[i].ID != []int64{first.ID, second.ID, third.ID}[i] {
			t.Errorf("history[%d] = %+v, want rating %q in original order", i, history[i], want)
		}
	}

	byResult, err := h.svc.HistoryForSearchResult(resp.SearchID, resp.Results[0].ID)
	if err != nil {
		t.Fatalf("HistoryForSearchResult: %v", err)
	}
	if len(byResult) != 3 {
		t.Errorf("history per search result length = %d, want 3", len(byResult))
	}

	sc, err := h.svc.ScoreForDocument("notes/a.md")
	if err != nil {
		t.Fatalf("ScoreForDocument: %v", err)
	}
	if !sc.Valid || sc.Value != 0 || sc.Positive != 1 || sc.Negative != 1 || sc.Neutral != 1 {
		t.Errorf("ScoreForDocument = %+v, want valid score 0 with 1/1/1", sc)
	}
	revScore, err := h.svc.ScoreForRevision("notes/a.md", first.ContentHash)
	if err != nil || revScore != sc {
		t.Errorf("ScoreForRevision = %+v, %v; want %+v", revScore, err, sc)
	}
}

func TestAddFeedbackValidationRejectsWithoutPartialPersistence(t *testing.T) {
	h := newHarness(t)
	h.write("notes/a.md", "# A\n\nGemeinsamer Begriff\n")
	h.write("notes/b.md", "# B\n\nGemeinsamer Begriff\n")
	resp1 := h.searchAndRecord("Gemeinsamer")
	resp2 := h.searchAndRecord("Gemeinsamer")
	resultA := resultIDByPath(resp1, "notes/a.md")
	foreignResult := resultIDByPath(resp2, "notes/a.md")

	cases := []struct {
		name string
		req  FeedbackRequest
		want error
	}{
		{"empty rating", FeedbackRequest{SearchID: resp1.SearchID, ResultID: resultA}, ErrInvalidRating},
		{"invalid rating", FeedbackRequest{SearchID: resp1.SearchID, ResultID: resultA, Rating: "great"}, ErrInvalidRating},
		{"reason too long", FeedbackRequest{SearchID: resp1.SearchID, ResultID: resultA, Rating: RatingUseful, Reason: strings.Repeat("ä", MaxReasonLength+1)}, ErrReasonTooLong},
		{"unknown search", FeedbackRequest{SearchID: "missing", ResultID: resultA, Rating: RatingUseful}, ErrUnknownSearch},
		{"empty search", FeedbackRequest{ResultID: resultA, Rating: RatingUseful}, ErrUnknownSearch},
		{"unknown result", FeedbackRequest{SearchID: resp1.SearchID, ResultID: resp1.SearchID + ":fake", Rating: RatingUseful}, ErrUnknownResult},
		{"empty result", FeedbackRequest{SearchID: resp1.SearchID, Rating: RatingUseful}, ErrUnknownResult},
		{"result from other search", FeedbackRequest{SearchID: resp1.SearchID, ResultID: foreignResult, Rating: RatingUseful}, ErrResultMismatch},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := h.svc.AddFeedback(tc.req, h.checker); !errors.Is(err, tc.want) {
				t.Errorf("AddFeedback error = %v, want %v", err, tc.want)
			}
		})
	}

	// Reason length is counted in Unicode characters, not bytes.
	h.write("notes/limit.md", "# Limit\n\nGemeinsamer Begriff\n")
	respLimit := h.searchAndRecord("Gemeinsamer")
	_, err := h.rate(respLimit, "notes/limit.md", RatingUseful, strings.Repeat("ä", MaxReasonLength))
	if err != nil {
		t.Errorf("reason of exactly %d Unicode characters was rejected: %v", MaxReasonLength, err)
	}

	// None of the rejected requests left an event behind.
	history, err := h.svc.HistoryForDocument("notes/a.md")
	if err != nil {
		t.Fatalf("HistoryForDocument: %v", err)
	}
	if len(history) != 0 {
		t.Errorf("invalid feedback was partially persisted: %+v", history)
	}

	// Invalid UTF-8 and NUL characters in reasons are rejected; oversized IDs
	// are rejected before reaching storage.
	extra := []struct {
		name string
		req  FeedbackRequest
		want error
	}{
		{
			"invalid utf8 reason",
			FeedbackRequest{SearchID: resp1.SearchID, ResultID: resultA, Rating: RatingUseful, Reason: string([]byte{'a', 0xff, 'b'})},
			ErrInvalidReason,
		},
		{
			"NUL reason",
			FeedbackRequest{SearchID: resp1.SearchID, ResultID: resultA, Rating: RatingUseful, Reason: "a\x00b"},
			ErrInvalidReason,
		},
		{
			"oversized search id",
			FeedbackRequest{SearchID: strings.Repeat("s", MaxIDLength+1), ResultID: resultA, Rating: RatingUseful},
			ErrUnknownSearch,
		},
		{
			"oversized result id",
			FeedbackRequest{SearchID: resp1.SearchID, ResultID: strings.Repeat("r", MaxIDLength+1), Rating: RatingUseful},
			ErrUnknownResult,
		},
	}
	for _, tc := range extra {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := h.svc.AddFeedback(tc.req, h.checker); !errors.Is(err, tc.want) {
				t.Errorf("AddFeedback error = %v, want %v", err, tc.want)
			}
		})
	}
	if history, err := h.svc.HistoryForDocument("notes/a.md"); err != nil || len(history) != 0 {
		t.Errorf("invalid input was partially persisted: %+v, %v", history, err)
	}
}

func resultIDByPath(resp *search.Response, path string) string {
	for _, r := range resp.Results {
		if r.Path == path {
			return r.ID
		}
	}
	return ""
}

func TestFeedbackRejectsMissingAndChangedDocuments(t *testing.T) {
	h := newHarness(t)
	h.write("notes/changed.md", "# Changed\n\nGemeinsamer Begriff\n")
	h.write("notes/gone.md", "# Gone\n\nGemeinsamer Begriff\n")
	resp := h.searchAndRecord("Gemeinsamer")

	// Changed content since the search: revision mismatch.
	h.write("notes/changed.md", "# Changed\n\nGemeinsamer Begriff, aber neu\n")
	if _, err := h.rate(resp, "notes/changed.md", RatingUseful, ""); !errors.Is(err, ErrDocumentChanged) {
		t.Errorf("changed document error = %v, want ErrDocumentChanged", err)
	}
	if history, _ := h.svc.HistoryForDocument("notes/changed.md"); len(history) != 0 {
		t.Errorf("feedback for changed document was stored: %+v", history)
	}

	// Deleted file since the search: missing document.
	h.remove("notes/gone.md")
	if _, err := h.rate(resp, "notes/gone.md", RatingUseful, ""); !errors.Is(err, ErrDocumentMissing) {
		t.Errorf("deleted document error = %v, want ErrDocumentMissing", err)
	}
	if history, _ := h.svc.HistoryForDocument("notes/gone.md"); len(history) != 0 {
		t.Errorf("feedback for deleted document was stored: %+v", history)
	}
}

func TestHistoricalFeedbackSurvivesDeletion(t *testing.T) {
	h := newHarness(t)
	h.write("notes/a.md", "# A\n\nGemeinsamer Begriff\n")
	resp := h.searchAndRecord("Gemeinsamer")
	fb := h.mustRate(resp, "notes/a.md", RatingUseful, "gespeichert")
	h.remove("notes/a.md")

	history, err := h.svc.HistoryForDocument("notes/a.md")
	if err != nil {
		t.Fatalf("HistoryForDocument after delete: %v", err)
	}
	if len(history) != 1 || history[0].ID != fb.ID || history[0].Path != "notes/a.md" {
		t.Errorf("history after delete = %+v, want the stored event", history)
	}
	sc, err := h.svc.ScoreForDocument("notes/a.md")
	if err != nil || !sc.Valid || sc.Value != 1 {
		t.Errorf("ScoreForDocument after delete = %+v, %v; want valid +1", sc, err)
	}
	sc, err = h.svc.ScoreForRevision("notes/a.md", fb.ContentHash)
	if err != nil || !sc.Valid || sc.Value != 1 {
		t.Errorf("ScoreForRevision after delete = %+v, %v; want valid +1", sc, err)
	}
	// A new rating is still rejected because the document is gone.
	if _, err := h.svc.AddFeedback(FeedbackRequest{SearchID: resp.SearchID, ResultID: fb.ResultID, Rating: RatingNotUseful}, h.checker); !errors.Is(err, ErrDocumentMissing) {
		t.Errorf("rating a deleted document error = %v, want ErrDocumentMissing", err)
	}
}

func TestSearchIntegrationFeedbackIsOnlyAnAdditionalFactor(t *testing.T) {
	h := newHarness(t)
	const content = "# Titel\n\nGemeinsamer Begriff\n"
	for _, name := range []string{"a.md", "b.md", "c.md"} {
		h.write(name, content)
	}
	resp := h.searchAndRecord("Gemeinsamer")

	got := strings.Join(pathsOf(resp), ",")
	if got != "a.md,b.md,c.md" {
		t.Fatalf("initial order = %s, want a.md,b.md,c.md", got)
	}

	// Without feedback the relevance adjustment changes neither order nor scores.
	plain, err := search.Search(h.vault, search.Options{Query: "Gemeinsamer"})
	if err != nil {
		t.Fatalf("plain search: %v", err)
	}
	weights, err := h.svc.SearchWeights()
	if err != nil {
		t.Fatalf("SearchWeights: %v", err)
	}
	adjusted, err := search.Search(h.vault, search.Options{Query: "Gemeinsamer", RelevanceAdjustment: weights.Bonus})
	if err != nil {
		t.Fatalf("adjusted search: %v", err)
	}
	for i := range plain.Results {
		if plain.Results[i].Path != adjusted.Results[i].Path || math.Abs(plain.Results[i].Score-adjusted.Results[i].Score) > 1e-9 {
			t.Errorf("empty feedback changed result %d: %+v vs %+v", i, plain.Results[i], adjusted.Results[i])
		}
	}

	// Three useful ratings give b.md the full positive bonus and lift it above
	// the equally relevant documents; all documents remain in the result set.
	for i := 0; i < 3; i++ {
		h.mustRate(resp, "b.md", RatingUseful, "")
	}
	resp = h.searchWithWeights("Gemeinsamer")
	if got := strings.Join(pathsOf(resp), ","); got != "b.md,a.md,c.md" {
		t.Errorf("order after positive feedback = %s, want b.md,a.md,c.md", got)
	}
	if resp.TotalDocuments != 3 || len(resp.Results) != 3 {
		t.Errorf("positive feedback changed the matching set: total=%d results=%v", resp.TotalDocuments, pathsOf(resp))
	}

	// Three negative ratings lower a.md's relevance but do not remove it.
	recordedA := h.searchAndRecord("Gemeinsamer")
	for i := 0; i < 3; i++ {
		h.mustRate(recordedA, "a.md", RatingNotUseful, "")
	}
	resp = h.searchWithWeights("Gemeinsamer")
	if got := strings.Join(pathsOf(resp), ","); got != "b.md,c.md,a.md" {
		t.Errorf("order after negative feedback = %s, want b.md,c.md,a.md", got)
	}
	if resp.TotalDocuments != 3 || len(resp.Results) != 3 {
		t.Errorf("negative feedback removed documents from the matching set: total=%d results=%v", resp.TotalDocuments, pathsOf(resp))
	}

	// A new, unrated document keeps the unchanged text relevance (fair chance)
	// and is not pushed behind the negatively rated document.
	h.write("d.md", content)
	resp = h.searchWithWeights("Gemeinsamer")
	if got := strings.Join(pathsOf(resp), ","); got != "b.md,c.md,d.md,a.md" {
		t.Errorf("order with new unrated document = %s, want b.md,c.md,d.md,a.md", got)
	}

	// Neutral ratings give neither a positive nor a negative bonus.
	recorded := h.searchAndRecord("Gemeinsamer")
	for i := 0; i < 3; i++ {
		if _, err := h.rate(recorded, "c.md", RatingNeutral, "neutral"); err != nil {
			t.Fatalf("neutral rating: %v", err)
		}
	}
	resp = h.searchWithWeights("Gemeinsamer")
	weights, err = h.svc.SearchWeights()
	if err != nil {
		t.Fatalf("SearchWeights: %v", err)
	}
	for _, r := range resp.Results {
		if r.Path == "c.md" && weights.Bonus(r.Path, r.Revision) != 0 {
			t.Errorf("neutral rating gave c.md bonus %v, want 0", weights.Bonus(r.Path, r.Revision))
		}
	}

	// The matching set with and without feedback is identical when all
	// results are returned.
	plainNow, err := search.Search(h.vault, search.Options{Query: "Gemeinsamer"})
	if err != nil {
		t.Fatalf("plain search after adding d.md: %v", err)
	}
	plainPaths := map[string]bool{}
	for _, r := range plainNow.Results {
		plainPaths[r.Path] = true
	}
	if len(plainPaths) != len(resp.Results) {
		t.Errorf("result count with feedback = %d, without feedback = %d", len(resp.Results), len(plainPaths))
	}
	for _, r := range resp.Results {
		if !plainPaths[r.Path] {
			t.Errorf("feedback introduced unexpected result %q", r.Path)
		}
		delete(plainPaths, r.Path)
	}
	if len(plainPaths) != 0 {
		t.Errorf("feedback removed matching results: %v", plainPaths)
	}

	// Feedback is tied to the content revision: after editing b.md, the old
	// ratings no longer give the new content a bonus, but stay in history.
	h.write("b.md", "# Titel\n\nGemeinsamer Begriff, überarbeitet\n")
	newResp := h.searchAndRecord("Gemeinsamer")
	weights, err = h.svc.SearchWeights()
	if err != nil {
		t.Fatalf("SearchWeights after edit: %v", err)
	}
	for _, r := range newResp.Results {
		if r.Path == "b.md" {
			if bonus := weights.Bonus(r.Path, r.Revision); bonus != 0 {
				t.Errorf("old feedback gave edited document bonus %v, want 0", bonus)
			}
		}
	}
	history, err := h.svc.HistoryForDocument("b.md")
	if err != nil {
		t.Fatalf("HistoryForDocument after edit: %v", err)
	}
	if len(history) != 3 {
		t.Errorf("history after edit length = %d, want 3 historical events", len(history))
	}
}

func TestConcurrentFeedbackAndReads(t *testing.T) {
	h := newHarness(t)
	h.write("notes/a.md", "# A\n\nGemeinsamer Begriff\n")
	resp := h.searchAndRecord("Gemeinsamer")
	resultID := resp.Results[0].ID

	const writers = 24
	var wg sync.WaitGroup
	errCh := make(chan error, writers*2)
	ids := make(chan int64, writers)

	for i := 0; i < writers; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			rating := RatingUseful
			if i%3 == 0 {
				rating = "invalid"
			}
			fb, err := h.svc.AddFeedback(FeedbackRequest{
				SearchID: resp.SearchID,
				ResultID: resultID,
				Rating:   rating,
			}, h.checker)
			if err != nil {
				if !errors.Is(err, ErrInvalidRating) {
					errCh <- fmt.Errorf("writer %d: %w", i, err)
				}
				return
			}
			ids <- fb.ID
		}(i)
	}

	for r := 0; r < 4; r++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 10; i++ {
				if _, err := h.svc.HistoryForDocument("notes/a.md"); err != nil {
					errCh <- fmt.Errorf("reader history: %w", err)
					return
				}
				if _, err := h.svc.ScoreForDocument("notes/a.md"); err != nil {
					errCh <- fmt.Errorf("reader score: %w", err)
					return
				}
				if _, err := h.svc.SearchWeights(); err != nil {
					errCh <- fmt.Errorf("reader weights: %w", err)
					return
				}
			}
		}()
	}
	wg.Wait()
	close(errCh)
	close(ids)
	for err := range errCh {
		t.Errorf("concurrent access failed: %v", err)
	}

	seen := map[int64]bool{}
	for id := range ids {
		if seen[id] {
			t.Errorf("duplicate feedback ID %d", id)
		}
		seen[id] = true
	}
	wantValid := 0
	for i := 0; i < writers; i++ {
		if i%3 != 0 {
			wantValid++
		}
	}
	history, err := h.svc.HistoryForDocument("notes/a.md")
	if err != nil {
		t.Fatalf("HistoryForDocument: %v", err)
	}
	if len(history) != wantValid {
		t.Errorf("stored events = %d, want %d valid events", len(history), wantValid)
	}
	sc, err := h.svc.ScoreForDocument("notes/a.md")
	if err != nil {
		t.Fatalf("ScoreForDocument: %v", err)
	}
	if !sc.Valid || sc.Value != 1 || sc.Positive != wantValid || sc.Negative != 0 {
		t.Errorf("score after concurrent writes = %+v, want valid +1 with %d positive", sc, wantValid)
	}
}

func TestServiceWithoutStorage(t *testing.T) {
	svc := New(nil)
	if _, err := svc.AddFeedback(FeedbackRequest{SearchID: "s", ResultID: "r", Rating: RatingUseful}, nil); !errors.Is(err, ErrUnavailable) {
		t.Errorf("AddFeedback error = %v, want ErrUnavailable", err)
	}
	if _, err := svc.HistoryForDocument("a.md"); !errors.Is(err, ErrUnavailable) {
		t.Errorf("HistoryForDocument error = %v, want ErrUnavailable", err)
	}
	if _, err := svc.ScoreForDocument("a.md"); !errors.Is(err, ErrUnavailable) {
		t.Errorf("ScoreForDocument error = %v, want ErrUnavailable", err)
	}
	if _, err := svc.SearchWeights(); !errors.Is(err, ErrUnavailable) {
		t.Errorf("SearchWeights error = %v, want ErrUnavailable", err)
	}
}
