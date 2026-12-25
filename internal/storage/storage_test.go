package storage

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"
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
	if _, err := db.RecordSearch(rec, results); err != nil {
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
	if _, err := db.RecordSearch(SearchRecord{SearchID: ""}, nil); err == nil {
		t.Error("RecordSearch accepted an empty search ID")
	}
	if _, err := db.RecordSearch(SearchRecord{SearchID: "s1", Query: "alpha", Mode: "and"}, []SearchResultRecord{
		{SearchID: "s1", ResultID: "s1:d1", Path: "a.md", DocumentID: "d1", Revision: "r1"},
	}); err != nil {
		t.Fatalf("RecordSearch s1: %v", err)
	}
	if _, err := db.RecordSearch(SearchRecord{SearchID: "s2", Query: "beta", Mode: "or"}, []SearchResultRecord{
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
	_, err := db.RecordSearch(SearchRecord{SearchID: "s1", Query: "alpha", Mode: "and"}, []SearchResultRecord{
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
	if _, err := db.RecordSearch(SearchRecord{SearchID: "s1"}, []SearchResultRecord{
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
	// Feedback for an older revision of the same path from its own search.
	if _, err := db.RecordSearch(SearchRecord{SearchID: "s0"}, []SearchResultRecord{
		{SearchID: "s0", ResultID: "s0:d1", Path: "a.md", DocumentID: "d1", Revision: "r0"},
	}); err != nil {
		t.Fatalf("RecordSearch old revision: %v", err)
	}
	if _, err := db.InsertFeedback(FeedbackRecord{
		SearchID: "s0", ResultID: "s0:d1", Path: "a.md", DocumentID: "d1",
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
	if len(resultHistory) != 3 {
		t.Errorf("result history length = %d, want 3", len(resultHistory))
	}
	oldResultHistory, err := db.FeedbackForSearchResult("s0", "s0:d1")
	if err != nil {
		t.Fatalf("FeedbackForSearchResult old revision: %v", err)
	}
	if len(oldResultHistory) != 1 || oldResultHistory[0].ContentHash != "r0" {
		t.Errorf("old result history = %+v, want one event for r0", oldResultHistory)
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
	if _, err := db.RecordSearch(SearchRecord{SearchID: "s1"}, []SearchResultRecord{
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

func TestOpenRejectsTruncatedDatabaseWithoutOverwritingIt(t *testing.T) {
	db, path := openTestDB(t)
	if _, err := db.RecordSearch(SearchRecord{SearchID: "s1", Query: "alpha", Mode: "and"}, []SearchResultRecord{
		{SearchID: "s1", ResultID: "s1:d1", Path: "a.md", DocumentID: "d1", Revision: "r1"},
	}); err != nil {
		t.Fatalf("RecordSearch: %v", err)
	}
	if err := db.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read database: %v", err)
	}
	if len(data) < 4096 {
		t.Fatalf("database unexpectedly small: %d bytes", len(data))
	}
	truncated := append([]byte(nil), data[:len(data)/2]...)
	if err := os.WriteFile(path, truncated, 0o644); err != nil {
		t.Fatalf("truncate database: %v", err)
	}
	// Remove stale sidecar files so Open sees only the damaged database.
	_ = os.Remove(path + "-wal")
	_ = os.Remove(path + "-shm")
	if _, err := Open(path); err == nil {
		t.Fatal("Open accepted a truncated database")
	}
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read database after failed Open: %v", err)
	}
	if string(got) != string(truncated) {
		t.Errorf("failed Open modified the truncated database (got %d bytes, want %d)", len(got), len(truncated))
	}
}

func TestPruneSearchHistoryRetainsFeedbackAndBoundsGrowth(t *testing.T) {
	db, _ := openTestDB(t)
	base := time.Now().UTC()

	record := func(id string, created time.Time, withFeedback bool) {
		t.Helper()
		rec := SearchRecord{SearchID: id, Query: "alpha", Mode: "and", CreatedAt: created}
		results := []SearchResultRecord{{SearchID: id, ResultID: id + ":d", Path: id + ".md", DocumentID: "d", Revision: "r1"}}
		if _, err := db.RecordSearch(rec, results); err != nil {
			t.Fatalf("RecordSearch(%s): %v", id, err)
		}
		if withFeedback {
			if _, err := db.InsertFeedback(FeedbackRecord{
				SearchID: id, ResultID: id + ":d", Path: id + ".md", DocumentID: "d",
				ContentHash: "r1", Rating: "useful",
			}); err != nil {
				t.Fatalf("InsertFeedback(%s): %v", id, err)
			}
		}
	}

	record("old-rated", base.Add(-2*time.Hour), true)
	record("old-unrated", base.Add(-2*time.Hour), false)
	record("recent", base, false)

	if n, err := db.PruneSearchHistory(0, 0); err != nil || n != 0 {
		t.Errorf("PruneSearchHistory(0, 0) = %d, %v; want 0, nil", n, err)
	}
	if n, err := db.PruneSearchHistory(0, -1); err != nil || n != 0 {
		t.Errorf("PruneSearchHistory(0, -1) = %d, %v; want 0, nil", n, err)
	}

	deleted, err := db.PruneSearchHistory(time.Hour, 0)
	if err != nil {
		t.Fatalf("PruneSearchHistory by age: %v", err)
	}
	if deleted != 1 {
		t.Errorf("age prune deleted %d records, want 1 (old-unrated)", deleted)
	}
	if _, err := db.LookupSearchResult("old-unrated", "old-unrated:d"); !errors.Is(err, ErrSearchNotFound) {
		t.Errorf("old unrated search survived age prune: %v", err)
	}
	if _, err := db.LookupSearchResult("old-rated", "old-rated:d"); err != nil {
		t.Errorf("rated old search was removed by age prune: %v", err)
	}
	if _, err := db.LookupSearchResult("recent", "recent:d"); err != nil {
		t.Errorf("recent search was removed by age prune: %v", err)
	}

	for i := 0; i < 8; i++ {
		record(fmt.Sprintf("bulk-%02d", i), base.Add(time.Duration(i)*time.Second), false)
	}
	deleted, err = db.PruneSearchHistory(0, 3)
	if err != nil {
		t.Fatalf("PruneSearchHistory by count: %v", err)
	}
	// 9 unreferenced searches exist: recent + bulk-00..07. Keep the newest
	// three (bulk-05..07), delete the other six; old-rated is referenced.
	if deleted != 6 {
		t.Errorf("count prune deleted %d records, want 6", deleted)
	}
	for _, id := range []string{"bulk-05", "bulk-06", "bulk-07"} {
		if _, err := db.LookupSearchResult(id, id+":d"); err != nil {
			t.Errorf("newest search %s was pruned: %v", id, err)
		}
	}
	for _, id := range []string{"recent", "bulk-00", "bulk-04"} {
		if _, err := db.LookupSearchResult(id, id+":d"); !errors.Is(err, ErrSearchNotFound) {
			t.Errorf("old unreferenced search %s survived count prune: %v", id, err)
		}
	}
	if _, err := db.LookupSearchResult("old-rated", "old-rated:d"); err != nil {
		t.Errorf("feedback-referenced search was removed by count prune: %v", err)
	}
	history, err := db.FeedbackForDocument("old-rated.md")
	if err != nil || len(history) != 1 {
		t.Errorf("feedback history after prunes = %+v, %v; want 1 event", history, err)
	}
	if err := db.CheckIntegrity(); err != nil {
		t.Errorf("integrity after pruning: %v", err)
	}
}

const seedNewerSearchesSQL = `
WITH digits(v) AS (VALUES (0),(1),(2),(3),(4),(5),(6),(7),(8),(9)),
nums(n) AS (
	SELECT 1 + d0.v + 10*d1.v + 100*d2.v + 1000*d3.v
	FROM digits AS d0, digits AS d1, digits AS d2, digits AS d3
)
INSERT INTO searches (search_id, query, mode, folder, created_at)
SELECT printf('newer-%05d', n), 'seed', 'and', '', ?
FROM nums
WHERE n <= ?`

// seedSearchOutsideRetentionWindow inserts one search older than the retention
// period and the maximum number of newer searches, so a default retention pass
// deterministically tries to delete exactly the old search.
func seedSearchOutsideRetentionWindow(t *testing.T, db *DB, oldID string) {
	t.Helper()
	old := time.Now().UTC().Add(-DefaultSearchRetention - time.Hour).UnixNano()
	if _, err := db.db.Exec(
		`INSERT INTO searches (search_id, query, mode, folder, created_at) VALUES (?, 'old', 'and', '', ?)`,
		oldID, old,
	); err != nil {
		t.Fatalf("seed old search: %v", err)
	}
	if _, err := db.db.Exec(seedNewerSearchesSQL, time.Now().UTC().UnixNano(), DefaultSearchHistoryKeep); err != nil {
		t.Fatalf("seed newer searches: %v", err)
	}
}

func TestRecordSearchSeparatesStorageFromRetention(t *testing.T) {
	t.Run("retention failure keeps committed search and reports separately", func(t *testing.T) {
		db, _ := openTestDB(t)
		seedSearchOutsideRetentionWindow(t, db, "old-retention-target")
		if _, err := db.db.Exec(
			`CREATE TRIGGER reject_search_delete BEFORE DELETE ON searches BEGIN SELECT RAISE(ABORT, 'injected retention failure'); END`,
		); err != nil {
			t.Fatalf("create retention failure trigger: %v", err)
		}

		outcome, err := db.RecordSearch(SearchRecord{SearchID: "new-search", Query: "alpha", Mode: "and"}, []SearchResultRecord{
			{SearchID: "new-search", ResultID: "new-search:d1", Path: "a.md", DocumentID: "d1", Revision: "r1"},
			{SearchID: "new-search", ResultID: "new-search:d2", Path: "b.md", DocumentID: "d2", Revision: "r2"},
		})
		if err != nil {
			t.Fatalf("RecordSearch returned an error after the search was committed: %v", err)
		}
		if outcome.RetentionError == nil || !strings.Contains(outcome.RetentionError.Error(), "injected retention failure") {
			t.Fatalf("RetentionError = %v, want injected retention failure", outcome.RetentionError)
		}
		if outcome.Pruned != 0 {
			t.Errorf("Pruned = %d, want 0 after failed retention", outcome.Pruned)
		}
		wantResults := []SearchResultRecord{
			{ResultID: "new-search:d1", Path: "a.md", DocumentID: "d1", Revision: "r1"},
			{ResultID: "new-search:d2", Path: "b.md", DocumentID: "d2", Revision: "r2"},
		}
		for _, want := range wantResults {
			got, err := db.LookupSearchResult("new-search", want.ResultID)
			if err != nil {
				t.Errorf("LookupSearchResult(%s): %v", want.ResultID, err)
				continue
			}
			if got.Path != want.Path || got.DocumentID != want.DocumentID || got.Revision != want.Revision {
				t.Errorf("stored result %s = %+v, want %+v", want.ResultID, got, want)
			}
		}
		var searches, results int
		if err := db.db.QueryRow(`SELECT COUNT(*) FROM searches WHERE search_id = ?`, "new-search").Scan(&searches); err != nil {
			t.Fatalf("count stored searches: %v", err)
		}
		if err := db.db.QueryRow(`SELECT COUNT(*) FROM search_results WHERE search_id = ?`, "new-search").Scan(&results); err != nil {
			t.Fatalf("count stored results: %v", err)
		}
		if searches != 1 || results != 2 {
			t.Errorf("stored rows after retention failure = %d searches, %d results; want 1 and 2 (no duplicate or partial storage)", searches, results)
		}
	})

	t.Run("successful storage and retention report pruned count", func(t *testing.T) {
		db, _ := openTestDB(t)
		if DefaultSearchRetention != 30*24*time.Hour || DefaultSearchHistoryKeep != 5000 {
			t.Fatalf("retention defaults changed: retention=%v keep=%d", DefaultSearchRetention, DefaultSearchHistoryKeep)
		}
		seedSearchOutsideRetentionWindow(t, db, "old-pruned")
		outcome, err := db.RecordSearch(SearchRecord{SearchID: "new-search", Query: "alpha", Mode: "and"}, []SearchResultRecord{
			{SearchID: "new-search", ResultID: "new-search:d1", Path: "a.md", DocumentID: "d1", Revision: "r1"},
		})
		if err != nil {
			t.Fatalf("RecordSearch: %v", err)
		}
		if outcome.RetentionError != nil {
			t.Errorf("RetentionError = %v, want nil", outcome.RetentionError)
		}
		if outcome.Pruned != 1 {
			t.Errorf("Pruned = %d, want 1", outcome.Pruned)
		}
		if _, err := db.LookupSearchResult("old-pruned", "old-pruned:d"); !errors.Is(err, ErrSearchNotFound) {
			t.Errorf("old search error = %v, want ErrSearchNotFound", err)
		}
		if _, err := db.LookupSearchResult("new-search", "new-search:d1"); err != nil {
			t.Errorf("new search result after retention: %v", err)
		}
	})

	t.Run("storage failure skips retention", func(t *testing.T) {
		db, _ := openTestDB(t)
		seedSearchOutsideRetentionWindow(t, db, "old-untouched")
		outcome, err := db.RecordSearch(SearchRecord{SearchID: "new-fails", Query: "alpha", Mode: "and"}, []SearchResultRecord{
			{SearchID: "new-fails", ResultID: "new-fails:d1", Path: "a.md", DocumentID: "d1", Revision: "r1"},
			{SearchID: "new-fails", ResultID: "new-fails:d1", Path: "a.md", DocumentID: "d1", Revision: "r1"},
		})
		if err == nil {
			t.Fatal("RecordSearch with duplicate result ID succeeded, want storage error")
		}
		if outcome.Pruned != 0 || outcome.RetentionError != nil {
			t.Errorf("outcome after failed storage = %+v, want zero result", outcome)
		}
		var oldCount, searchCount, resultCount int
		if err := db.db.QueryRow(`SELECT COUNT(*) FROM searches WHERE search_id = ?`, "old-untouched").Scan(&oldCount); err != nil {
			t.Fatalf("count old search: %v", err)
		}
		if err := db.db.QueryRow(`SELECT COUNT(*) FROM searches WHERE search_id = ?`, "new-fails").Scan(&searchCount); err != nil {
			t.Fatalf("count failed search: %v", err)
		}
		if err := db.db.QueryRow(`SELECT COUNT(*) FROM search_results WHERE search_id = ?`, "new-fails").Scan(&resultCount); err != nil {
			t.Fatalf("count failed results: %v", err)
		}
		if oldCount != 1 {
			t.Errorf("old search count after failed storage = %d, want 1 (retention must not run)", oldCount)
		}
		if searchCount != 0 || resultCount != 0 {
			t.Errorf("failed storage left %d searches / %d results, want none", searchCount, resultCount)
		}
	})
}

func TestRecordSearchBoundsStoredQueryUTF8AndRejectsUnknownFeedback(t *testing.T) {
	db, _ := openTestDB(t)
	longQuery := strings.Repeat("ä", MaxStoredQueryBytes) // 2 bytes per rune
	if _, err := db.RecordSearch(SearchRecord{SearchID: "s1", Query: longQuery, Mode: "or", Folder: "notes"},
		[]SearchResultRecord{{SearchID: "s1", ResultID: "s1:d", Path: "notes/a.md", DocumentID: "d", Revision: "rev"}}); err != nil {
		t.Fatalf("RecordSearch: %v", err)
	}
	var stored string
	if err := db.db.QueryRow(`SELECT query FROM searches WHERE search_id = 's1'`).Scan(&stored); err != nil {
		t.Fatalf("read stored query: %v", err)
	}
	if len(stored) > MaxStoredQueryBytes {
		t.Errorf("stored query has %d bytes, want <= %d", len(stored), MaxStoredQueryBytes)
	}
	if !utf8.ValidString(stored) || !strings.HasPrefix(longQuery, stored) {
		t.Errorf("stored query is not a valid UTF-8 prefix: %q", stored)
	}

	// Feedback is accepted only for a recorded search/result pair whose
	// identity matches, even when the search exists but the result does not.
	if _, err := db.InsertFeedback(FeedbackRecord{
		SearchID: "s1", ResultID: "s1:missing", Path: "notes/a.md", DocumentID: "d",
		ContentHash: "rev", Rating: "useful",
	}); !errors.Is(err, ErrResultNotFound) {
		t.Errorf("InsertFeedback for an unknown result error = %v, want ErrResultNotFound", err)
	}
	if _, err := db.InsertFeedback(FeedbackRecord{
		SearchID: "missing", ResultID: "missing:d", Path: "notes/a.md", DocumentID: "d",
		ContentHash: "rev", Rating: "useful",
	}); !errors.Is(err, ErrSearchNotFound) {
		t.Errorf("InsertFeedback for an unknown search error = %v, want ErrSearchNotFound", err)
	}
	history, err := db.FeedbackForDocument("notes/a.md")
	if err != nil || len(history) != 0 {
		t.Errorf("rejected feedback left rows: %+v, %v", history, err)
	}
}

func TestStorageConcurrentWritesReadsAndRecordings(t *testing.T) {
	db, _ := openTestDB(t)
	if _, err := db.RecordSearch(SearchRecord{SearchID: "seed", Query: "alpha", Mode: "and"},
		[]SearchResultRecord{{SearchID: "seed", ResultID: "seed:d", Path: "a.md", DocumentID: "d", Revision: "r1"}}); err != nil {
		t.Fatalf("seed search: %v", err)
	}

	const writers = 8
	const writesPerWriter = 5
	const recorders = 2
	const recordingsPerRecorder = 8
	var wg sync.WaitGroup
	errCh := make(chan error, 64)

	for w := 0; w < writers; w++ {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			for i := 0; i < writesPerWriter; i++ {
				if _, err := db.InsertFeedback(FeedbackRecord{
					SearchID: "seed", ResultID: "seed:d", Path: "a.md", DocumentID: "d",
					ContentHash: "r1", Rating: "useful",
				}); err != nil {
					errCh <- fmt.Errorf("writer %d: %w", w, err)
					return
				}
				if _, err := db.RatingCountsForAllRevisions(); err != nil {
					errCh <- fmt.Errorf("writer %d counts: %w", w, err)
					return
				}
			}
		}(w)
	}
	for r := 0; r < 4; r++ {
		wg.Add(1)
		go func(r int) {
			defer wg.Done()
			for i := 0; i < 20; i++ {
				if _, err := db.FeedbackForDocument("a.md"); err != nil {
					errCh <- fmt.Errorf("reader %d history: %w", r, err)
					return
				}
				if _, err := db.LookupSearchResult("seed", "seed:d"); err != nil {
					errCh <- fmt.Errorf("reader %d lookup: %w", r, err)
					return
				}
			}
		}(r)
	}
	for rec := 0; rec < recorders; rec++ {
		wg.Add(1)
		go func(rec int) {
			defer wg.Done()
			for i := 0; i < recordingsPerRecorder; i++ {
				id := fmt.Sprintf("rec-%d-%d", rec, i)
				if _, err := db.RecordSearch(SearchRecord{SearchID: id, Query: "beta", Mode: "or"},
					[]SearchResultRecord{{SearchID: id, ResultID: id + ":d", Path: id + ".md", DocumentID: "d", Revision: "r1"}}); err != nil {
					errCh <- fmt.Errorf("recorder %d: %w", rec, err)
					return
				}
				if _, err := db.LookupSearchResult(id, id+":d"); err != nil {
					errCh <- fmt.Errorf("recorder %d lookup: %w", rec, err)
					return
				}
			}
		}(rec)
	}
	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Errorf("concurrent storage operation failed: %v", err)
	}

	history, err := db.FeedbackForDocument("a.md")
	if err != nil {
		t.Fatalf("FeedbackForDocument: %v", err)
	}
	if want := writers * writesPerWriter; len(history) != want {
		t.Errorf("stored feedback events = %d, want %d", len(history), want)
	}
	for rec := 0; rec < recorders; rec++ {
		for i := 0; i < recordingsPerRecorder; i++ {
			id := fmt.Sprintf("rec-%d-%d", rec, i)
			if _, err := db.LookupSearchResult(id, id+":d"); err != nil {
				t.Errorf("recorded search %s is missing after concurrency: %v", id, err)
			}
		}
	}
	if err := db.CheckIntegrity(); err != nil {
		t.Errorf("integrity after concurrent use: %v", err)
	}
}

func TestStorageTwoConnectionsShareDatabase(t *testing.T) {
	path := filepath.Join(t.TempDir(), "feedback.db")
	first, err := Open(path)
	if err != nil {
		t.Fatalf("Open first: %v", err)
	}
	defer first.Close()
	second, err := Open(path)
	if err != nil {
		t.Fatalf("Open second: %v", err)
	}
	defer second.Close()
	if _, err := first.RecordSearch(SearchRecord{SearchID: "s1", Query: "alpha", Mode: "and"},
		[]SearchResultRecord{{SearchID: "s1", ResultID: "s1:d", Path: "a.md", DocumentID: "d", Revision: "r1"}}); err != nil {
		t.Fatalf("RecordSearch: %v", err)
	}
	if _, err := second.LookupSearchResult("s1", "s1:d"); err != nil {
		t.Errorf("second connection cannot see committed search: %v", err)
	}

	// WAL + busy_timeout must serialize concurrent writers from two
	// connections without losing events or returning SQLITE_BUSY.
	const perConn = 10
	var wg sync.WaitGroup
	errCh := make(chan error, 2*perConn)
	for connIndex, conn := range []*DB{first, second} {
		wg.Add(1)
		go func(connIndex int, conn *DB) {
			defer wg.Done()
			for i := 0; i < perConn; i++ {
				if _, err := conn.InsertFeedback(FeedbackRecord{
					SearchID: "s1", ResultID: "s1:d", Path: "a.md", DocumentID: "d",
					ContentHash: "r1", Rating: "useful",
				}); err != nil {
					errCh <- fmt.Errorf("connection %d insert %d: %w", connIndex, i, err)
					return
				}
			}
		}(connIndex, conn)
	}
	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Errorf("cross-connection write failed: %v", err)
	}
	history, err := first.FeedbackForDocument("a.md")
	if err != nil {
		t.Fatalf("first history: %v", err)
	}
	if len(history) != 2*perConn {
		t.Errorf("events after two-connection writes = %d, want %d", len(history), 2*perConn)
	}
	seenIDs := map[int64]bool{}
	for _, fb := range history {
		if seenIDs[fb.ID] {
			t.Errorf("duplicate feedback ID %d across connections", fb.ID)
		}
		seenIDs[fb.ID] = true
	}
	if err := second.CheckIntegrity(); err != nil {
		t.Errorf("second integrity: %v", err)
	}
}

func TestInsertFeedbackBeforeRetentionKeepsSearchAcrossHandles(t *testing.T) {
	path := filepath.Join(t.TempDir(), "feedback.db")
	first, err := Open(path)
	if err != nil {
		t.Fatalf("Open first: %v", err)
	}
	defer first.Close()
	second, err := Open(path)
	if err != nil {
		t.Fatalf("Open second: %v", err)
	}
	defer second.Close()

	if _, err := first.RecordSearch(SearchRecord{
		SearchID:  "old",
		Query:     "alpha",
		Mode:      "and",
		CreatedAt: time.Now().UTC().Add(-48 * time.Hour),
	}, []SearchResultRecord{
		{SearchID: "old", ResultID: "old:d", Path: "a.md", DocumentID: "d", Revision: "r1"},
	}); err != nil {
		t.Fatalf("RecordSearch: %v", err)
	}

	fb, err := second.InsertFeedback(FeedbackRecord{
		SearchID: "old", ResultID: "old:d", Path: "a.md", DocumentID: "d",
		ContentHash: "r1", Rating: "useful",
	})
	if err != nil {
		t.Fatalf("InsertFeedback before retention: %v", err)
	}
	deleted, err := first.PruneSearchHistory(24*time.Hour, 0)
	if err != nil {
		t.Fatalf("PruneSearchHistory: %v", err)
	}
	if deleted != 0 {
		t.Errorf("retention deleted %d referenced searches, want 0", deleted)
	}
	if _, err := second.LookupSearchResult("old", "old:d"); err != nil {
		t.Errorf("feedback-referenced search was removed: %v", err)
	}
	history, err := first.FeedbackForDocument("a.md")
	if err != nil {
		t.Fatalf("FeedbackForDocument: %v", err)
	}
	if len(history) != 1 || history[0].ID != fb.ID {
		t.Errorf("stored feedback = %+v, want exactly one event with ID %d", history, fb.ID)
	}
}

func TestInsertFeedbackAfterRetentionReturnsMissingError(t *testing.T) {
	assertNotForeignKeyError := func(t *testing.T, err error) {
		t.Helper()
		if err == nil {
			t.Fatal("InsertFeedback succeeded for a missing search result")
		}
		if strings.Contains(strings.ToUpper(err.Error()), "FOREIGN KEY") {
			t.Errorf("InsertFeedback returned a generic foreign key error: %v", err)
		}
	}

	t.Run("search pruned", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "feedback.db")
		first, err := Open(path)
		if err != nil {
			t.Fatalf("Open first: %v", err)
		}
		defer first.Close()
		second, err := Open(path)
		if err != nil {
			t.Fatalf("Open second: %v", err)
		}
		defer second.Close()

		if _, err := first.RecordSearch(SearchRecord{
			SearchID:  "old",
			Query:     "alpha",
			Mode:      "and",
			CreatedAt: time.Now().UTC().Add(-48 * time.Hour),
		}, []SearchResultRecord{
			{SearchID: "old", ResultID: "old:d", Path: "a.md", DocumentID: "d", Revision: "r1"},
		}); err != nil {
			t.Fatalf("RecordSearch: %v", err)
		}
		deleted, err := second.PruneSearchHistory(24*time.Hour, 0)
		if err != nil || deleted != 1 {
			t.Fatalf("PruneSearchHistory = %d, %v; want 1 deleted search", deleted, err)
		}

		_, err = first.InsertFeedback(FeedbackRecord{
			SearchID: "old", ResultID: "old:d", Path: "a.md", DocumentID: "d",
			ContentHash: "r1", Rating: "useful",
		})
		if !errors.Is(err, ErrSearchNotFound) {
			t.Errorf("InsertFeedback error after prune = %v, want ErrSearchNotFound", err)
		}
		assertNotForeignKeyError(t, err)
		history, err := second.FeedbackForDocument("a.md")
		if err != nil || len(history) != 0 {
			t.Errorf("feedback after pruned search = %+v, %v; want none", history, err)
		}
	})

	t.Run("result removed", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "feedback.db")
		first, err := Open(path)
		if err != nil {
			t.Fatalf("Open first: %v", err)
		}
		defer first.Close()
		second, err := Open(path)
		if err != nil {
			t.Fatalf("Open second: %v", err)
		}
		defer second.Close()

		if _, err := first.RecordSearch(SearchRecord{SearchID: "s1", Query: "alpha", Mode: "and"},
			[]SearchResultRecord{{SearchID: "s1", ResultID: "s1:d", Path: "a.md", DocumentID: "d", Revision: "r1"}}); err != nil {
			t.Fatalf("RecordSearch: %v", err)
		}
		if _, err := second.db.Exec(`DELETE FROM search_results WHERE search_id = ? AND result_id = ?`, "s1", "s1:d"); err != nil {
			t.Fatalf("delete search result: %v", err)
		}

		_, err = first.InsertFeedback(FeedbackRecord{
			SearchID: "s1", ResultID: "s1:d", Path: "a.md", DocumentID: "d",
			ContentHash: "r1", Rating: "useful",
		})
		if !errors.Is(err, ErrResultNotFound) {
			t.Errorf("InsertFeedback error after result removal = %v, want ErrResultNotFound", err)
		}
		assertNotForeignKeyError(t, err)
		history, err := second.FeedbackForDocument("a.md")
		if err != nil || len(history) != 0 {
			t.Errorf("feedback after removed result = %+v, %v; want none", history, err)
		}
	})
}

func TestInsertFeedbackRejectsMismatchedIdentity(t *testing.T) {
	db, _ := openTestDB(t)
	if _, err := db.RecordSearch(SearchRecord{SearchID: "s1", Query: "alpha", Mode: "and"}, []SearchResultRecord{
		{SearchID: "s1", ResultID: "s1:d1", Path: "a.md", DocumentID: "d1", Revision: "r1"},
	}); err != nil {
		t.Fatalf("RecordSearch s1: %v", err)
	}
	if _, err := db.RecordSearch(SearchRecord{SearchID: "s2", Query: "beta", Mode: "or"}, []SearchResultRecord{
		{SearchID: "s2", ResultID: "s2:d2", Path: "b.md", DocumentID: "d2", Revision: "r2"},
	}); err != nil {
		t.Fatalf("RecordSearch s2: %v", err)
	}

	base := FeedbackRecord{
		SearchID: "s1", ResultID: "s1:d1", Path: "a.md", DocumentID: "d1",
		ContentHash: "r1", Rating: "useful",
	}
	cases := []struct {
		name   string
		mutate func(*FeedbackRecord)
		want   error
	}{
		{"other path", func(r *FeedbackRecord) { r.Path = "b.md" }, ErrResultIdentityMismatch},
		{"other document ID", func(r *FeedbackRecord) { r.DocumentID = "d2" }, ErrResultIdentityMismatch},
		{"other revision", func(r *FeedbackRecord) { r.ContentHash = "r2" }, ErrResultIdentityMismatch},
		{"unknown search", func(r *FeedbackRecord) { r.SearchID = "missing" }, ErrSearchNotFound},
		{"unknown result", func(r *FeedbackRecord) { r.ResultID = "s1:missing" }, ErrResultNotFound},
		{"result from other search", func(r *FeedbackRecord) { r.ResultID = "s2:d2" }, ErrResultMismatch},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec := base
			tc.mutate(&rec)
			got, err := db.InsertFeedback(rec)
			if !errors.Is(err, tc.want) {
				t.Errorf("InsertFeedback error = %v, want %v", err, tc.want)
			}
			if got.ID != 0 {
				t.Errorf("InsertFeedback returned stored record %+v on rejection", got)
			}
		})
	}
	for _, path := range []string{"a.md", "b.md"} {
		history, err := db.FeedbackForDocument(path)
		if err != nil || len(history) != 0 {
			t.Errorf("feedback for %s after rejected inserts = %+v, %v; want none", path, history, err)
		}
	}
	got, err := db.LookupSearchResult("s1", "s1:d1")
	if err != nil || got.Path != "a.md" || got.DocumentID != "d1" || got.Revision != "r1" {
		t.Errorf("stored search result changed after rejected inserts: %+v, %v", got, err)
	}
}

func TestInsertFeedbackDistinguishesDatabaseErrors(t *testing.T) {
	isMissingTarget := func(err error) bool {
		return errors.Is(err, ErrSearchNotFound) ||
			errors.Is(err, ErrResultNotFound) ||
			errors.Is(err, ErrResultMismatch) ||
			errors.Is(err, ErrResultIdentityMismatch)
	}

	t.Run("check constraint", func(t *testing.T) {
		db, _ := openTestDB(t)
		if _, err := db.RecordSearch(SearchRecord{SearchID: "s1", Query: "alpha", Mode: "and"},
			[]SearchResultRecord{{SearchID: "s1", ResultID: "s1:d", Path: "a.md", DocumentID: "d", Revision: "r1"}}); err != nil {
			t.Fatalf("RecordSearch: %v", err)
		}
		_, err := db.InsertFeedback(FeedbackRecord{
			SearchID: "s1", ResultID: "s1:d", Path: "a.md", DocumentID: "d",
			ContentHash: "r1", Rating: "bogus",
		})
		if err == nil {
			t.Fatal("InsertFeedback stored an invalid rating")
		}
		if isMissingTarget(err) {
			t.Errorf("CHECK constraint failure was misclassified as missing target: %v", err)
		}
		if !strings.Contains(err.Error(), "cannot insert feedback") {
			t.Errorf("database error lost insert context: %v", err)
		}
		history, err := db.FeedbackForDocument("a.md")
		if err != nil || len(history) != 0 {
			t.Errorf("feedback after failed insert = %+v, %v; want none", history, err)
		}
	})

	t.Run("closed database", func(t *testing.T) {
		db, _ := openTestDB(t)
		if _, err := db.RecordSearch(SearchRecord{SearchID: "s1", Query: "alpha", Mode: "and"},
			[]SearchResultRecord{{SearchID: "s1", ResultID: "s1:d", Path: "a.md", DocumentID: "d", Revision: "r1"}}); err != nil {
			t.Fatalf("RecordSearch: %v", err)
		}
		if err := db.Close(); err != nil {
			t.Fatalf("Close: %v", err)
		}
		_, err := db.InsertFeedback(FeedbackRecord{
			SearchID: "s1", ResultID: "s1:d", Path: "a.md", DocumentID: "d",
			ContentHash: "r1", Rating: "useful",
		})
		if err == nil {
			t.Fatal("InsertFeedback succeeded on a closed database")
		}
		if isMissingTarget(err) {
			t.Errorf("closed database error was misclassified as missing target: %v", err)
		}
	})
}
