package storage

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func openTestDB(t *testing.T) (*DB, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "nested", "feedback.db")
	db, err := Open(path)
	if err != nil {
		t.Fatalf("Open(%q): %v", path, err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db, path
}

func TestOpenCreatesDatabaseAppliesMigrationsAndEnablesWAL(t *testing.T) {
	db, path := openTestDB(t)
	if db.Path() != path {
		if abs, err := filepath.Abs(path); err != nil || db.Path() != abs {
			t.Errorf("Path() = %q, want %q", db.Path(), path)
		}
	}
	version, err := db.SchemaVersion()
	if err != nil {
		t.Fatalf("SchemaVersion: %v", err)
	}
	if version != SchemaVersion {
		t.Errorf("schema version = %d, want %d", version, SchemaVersion)
	}
	sqliteVersion, err := db.SQLiteVersion()
	if err != nil || sqliteVersion == "" {
		t.Errorf("SQLiteVersion() = %q, %v; want non-empty version", sqliteVersion, err)
	}
	var mode string
	if err := db.db.QueryRow(`PRAGMA journal_mode`).Scan(&mode); err != nil {
		t.Fatalf("read journal_mode: %v", err)
	}
	if !strings.EqualFold(mode, "wal") {
		t.Errorf("journal_mode = %q, want wal", mode)
	}
	if err := db.CheckIntegrity(); err != nil {
		t.Errorf("CheckIntegrity: %v", err)
	}
	if _, err := os.Stat(path); err != nil {
		t.Errorf("database file missing: %v", err)
	}
}

func TestReopenKeepsDataAndDoesNotReapplyMigrations(t *testing.T) {
	db, path := openTestDB(t)
	rec := SearchRecord{SearchID: "s1", Query: "alpha", Mode: "and"}
	results := []SearchResultRecord{{SearchID: "s1", ResultID: "s1:d1", Path: "notes/a.md", DocumentID: "d1", Revision: "rev1"}}
	if err := db.RecordSearch(rec, results); err != nil {
		t.Fatalf("RecordSearch: %v", err)
	}
	fb, err := db.InsertFeedback(FeedbackRecord{
		SearchID: "s1", ResultID: "s1:d1", Path: "notes/a.md", DocumentID: "d1",
		ContentHash: "rev1", Rating: "useful", Reason: "good",
	})
	if err != nil {
		t.Fatalf("InsertFeedback: %v", err)
	}
	if err := db.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	again, err := Open(path)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	defer again.Close()
	if version, err := again.SchemaVersion(); err != nil || version != SchemaVersion {
		t.Errorf("schema version after reopen = %d, %v; want %d", version, err, SchemaVersion)
	}
	history, err := again.FeedbackForDocument("notes/a.md")
	if err != nil {
		t.Fatalf("FeedbackForDocument: %v", err)
	}
	if len(history) != 1 || history[0].ID != fb.ID || history[0].Reason != "good" {
		t.Errorf("history after reopen = %+v, want the stored event", history)
	}
	if _, err := again.LookupSearchResult("s1", "s1:d1"); err != nil {
		t.Errorf("recorded search lost after reopen: %v", err)
	}
}

func TestOpenRejectsInvalidLocations(t *testing.T) {
	if _, err := Open(""); err == nil {
		t.Error("Open accepted an empty path")
	}
	if _, err := Open(t.TempDir()); err == nil {
		t.Error("Open accepted a directory")
	}
}

func TestOpenRejectsCorruptDatabaseWithoutOverwritingIt(t *testing.T) {
	path := filepath.Join(t.TempDir(), "feedback.db")
	corrupt := []byte("this is not a sqlite database, it is garbage bytes")
	if err := os.WriteFile(path, corrupt, 0o644); err != nil {
		t.Fatalf("write corrupt file: %v", err)
	}
	if _, err := Open(path); err == nil {
		t.Fatal("Open accepted a corrupt database file")
	}
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read file after failed Open: %v", err)
	}
	if string(got) != string(corrupt) {
		t.Errorf("failed Open modified the corrupt file: got %q, want %q", got, corrupt)
	}
}

func TestOpenRejectsFutureSchemaVersion(t *testing.T) {
	db, path := openTestDB(t)
	if _, err := db.db.Exec(`PRAGMA user_version = 99`); err != nil {
		t.Fatalf("set future version: %v", err)
	}
	if err := db.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if _, err := Open(path); err == nil || !strings.Contains(err.Error(), "newer") {
		t.Errorf("Open with future schema version error = %v, want a newer-version error", err)
	}
}

func TestRecordSearchAndLookupValidation(t *testing.T) {
	db, _ := openTestDB(t)
	if err := db.RecordSearch(SearchRecord{SearchID: ""}, nil); err == nil {
		t.Error("RecordSearch accepted an empty search ID")
	}
	if err := db.RecordSearch(SearchRecord{SearchID: "s1", Query: "alpha", Mode: "and"}, []SearchResultRecord{
		{SearchID: "s1", ResultID: "s1:d1", Path: "a.md", DocumentID: "d1", Revision: "r1"},
	}); err != nil {
		t.Fatalf("RecordSearch s1: %v", err)
	}
	if err := db.RecordSearch(SearchRecord{SearchID: "s2", Query: "beta", Mode: "or"}, []SearchResultRecord{
		{SearchID: "s2", ResultID: "s2:d1", Path: "b.md", DocumentID: "d1", Revision: "r2"},
	}); err != nil {
		t.Fatalf("RecordSearch s2: %v", err)
	}

	got, err := db.LookupSearchResult("s1", "s1:d1")
	if err != nil {
		t.Fatalf("LookupSearchResult valid: %v", err)
	}
	if got.Path != "a.md" || got.DocumentID != "d1" || got.Revision != "r1" {
		t.Errorf("LookupSearchResult = %+v", got)
	}
	if _, err := db.LookupSearchResult("missing", "s1:d1"); !errors.Is(err, ErrSearchNotFound) {
		t.Errorf("unknown search error = %v, want ErrSearchNotFound", err)
	}
	if _, err := db.LookupSearchResult("s1", "s1:missing"); !errors.Is(err, ErrResultNotFound) {
		t.Errorf("unknown result error = %v, want ErrResultNotFound", err)
	}
	if _, err := db.LookupSearchResult("s1", "s2:d1"); !errors.Is(err, ErrResultMismatch) {
		t.Errorf("foreign result error = %v, want ErrResultMismatch", err)
	}
}

func TestRecordSearchRollsBackOnPartialFailure(t *testing.T) {
	db, _ := openTestDB(t)
	// The second result repeats the primary key, so the transaction must
	// roll back and leave neither the search nor its first result behind.
	err := db.RecordSearch(SearchRecord{SearchID: "s1", Query: "alpha", Mode: "and"}, []SearchResultRecord{
		{SearchID: "s1", ResultID: "s1:d1", Path: "a.md", DocumentID: "d1", Revision: "r1"},
		{SearchID: "s1", ResultID: "s1:d1", Path: "a.md", DocumentID: "d1", Revision: "r1"},
	})
	if err == nil {
		t.Fatal("RecordSearch with duplicate result ID succeeded, want error")
	}
	if _, err := db.LookupSearchResult("s1", "s1:d1"); !errors.Is(err, ErrSearchNotFound) {
		t.Errorf("partially recorded search survived rollback: %v", err)
	}
}

func TestFeedbackHistoryCountsAndOrder(t *testing.T) {
	db, _ := openTestDB(t)
	if err := db.RecordSearch(SearchRecord{SearchID: "s1"}, []SearchResultRecord{
		{SearchID: "s1", ResultID: "s1:d1", Path: "a.md", DocumentID: "d1", Revision: "r1"},
	}); err != nil {
		t.Fatalf("RecordSearch: %v", err)
	}
	ratings := []string{"useful", "not_useful", "useful"}
	for _, rating := range ratings {
		if _, err := db.InsertFeedback(FeedbackRecord{
			SearchID: "s1", ResultID: "s1:d1", Path: "a.md", DocumentID: "d1",
			ContentHash: "r1", Rating: rating,
		}); err != nil {
			t.Fatalf("InsertFeedback(%s): %v", rating, err)
		}
	}
	// Feedback for an older revision of the same path.
	if _, err := db.InsertFeedback(FeedbackRecord{
		SearchID: "s1", ResultID: "s1:d1", Path: "a.md", DocumentID: "d1",
		ContentHash: "r0", Rating: "not_useful",
	}); err != nil {
		t.Fatalf("InsertFeedback old revision: %v", err)
	}

	history, err := db.FeedbackForDocument("a.md")
	if err != nil {
		t.Fatalf("FeedbackForDocument: %v", err)
	}
	if len(history) != 4 {
		t.Fatalf("history length = %d, want 4", len(history))
	}
	for i, want := range []string{"useful", "not_useful", "useful", "not_useful"} {
		if history[i].Rating != want {
			t.Errorf("history[%d].Rating = %q, want %q", i, history[i].Rating, want)
		}
	}
	if !history[0].CreatedAt.Before(history[3].CreatedAt) && !history[0].CreatedAt.Equal(history[3].CreatedAt) {
		t.Errorf("history is not in chronological order: %+v", history)
	}
	resultHistory, err := db.FeedbackForSearchResult("s1", "s1:d1")
	if err != nil {
		t.Fatalf("FeedbackForSearchResult: %v", err)
	}
	if len(resultHistory) != 4 {
		t.Errorf("result history length = %d, want 4", len(resultHistory))
	}

	counts, err := db.RatingCountsForDocument("a.md")
	if err != nil {
		t.Fatalf("RatingCountsForDocument: %v", err)
	}
	got := map[string]int{}
	for _, c := range counts {
		got[c.Rating] = c.Count
	}
	if got["useful"] != 2 || got["not_useful"] != 2 {
		t.Errorf("counts for document = %v, want useful=2 not_useful=2", got)
	}
	revCounts, err := db.RatingCountsForRevision("a.md", "r1")
	if err != nil {
		t.Fatalf("RatingCountsForRevision: %v", err)
	}
	got = map[string]int{}
	for _, c := range revCounts {
		got[c.Rating] = c.Count
	}
	if got["useful"] != 2 || got["not_useful"] != 1 {
		t.Errorf("counts for revision = %v, want useful=2 not_useful=1", got)
	}
	all, err := db.RatingCountsForAllRevisions()
	if err != nil {
		t.Fatalf("RatingCountsForAllRevisions: %v", err)
	}
	if len(all) != 3 {
		t.Errorf("all revision counts = %+v, want 3 groups (r1 useful, r1 not_useful, r0 not_useful)", all)
	}
}

func TestFeedbackRatingConstraint(t *testing.T) {
	db, _ := openTestDB(t)
	if err := db.RecordSearch(SearchRecord{SearchID: "s1"}, []SearchResultRecord{
		{SearchID: "s1", ResultID: "s1:d1", Path: "a.md", DocumentID: "d1", Revision: "r1"},
	}); err != nil {
		t.Fatalf("RecordSearch: %v", err)
	}
	if _, err := db.InsertFeedback(FeedbackRecord{
		SearchID: "s1", ResultID: "s1:d1", Path: "a.md", DocumentID: "d1",
		ContentHash: "r1", Rating: "bogus",
	}); err == nil {
		t.Error("InsertFeedback stored an invalid rating; schema CHECK constraint not effective")
	}
	history, err := db.FeedbackForDocument("a.md")
	if err != nil {
		t.Fatalf("FeedbackForDocument: %v", err)
	}
	if len(history) != 0 {
		t.Errorf("invalid insert left feedback behind: %+v", history)
	}
}
