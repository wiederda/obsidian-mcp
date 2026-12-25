// Package storage is the central SQLite persistence layer of obsidian-mcp.
//
// It is the only package that opens SQLite connections or executes SQL. The
// database stores application data that supplements the Obsidian vault
// (currently search invocations, result identities and explicit feedback); it
// never stores complete Markdown files.
//
// The driver is modernc.org/sqlite, a pure Go implementation that works on
// Windows and Linux without CGO. The database uses WAL mode, a busy timeout
// and a single serialized connection per process, and is safe for concurrent
// use by multiple goroutines and processes sharing the local database file.
package storage

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"

	_ "modernc.org/sqlite" // pure Go SQLite driver (no CGO)
)

// BusyTimeoutMs is how long SQLite waits for a lock held by another
// connection before returning SQLITE_BUSY.
const BusyTimeoutMs = 5000

// SchemaVersion is the newest schema version known to this binary.
const SchemaVersion = 3

// Search history retention defaults. Recording a search prunes old search
// records that are not referenced by feedback, so a long-running server does
// not grow SQLite without bound. Feedback events and their search references
// are never deleted by retention.
const (
	DefaultSearchRetention   = 30 * 24 * time.Hour
	DefaultSearchHistoryKeep = 5000
	// MaxStoredQueryBytes bounds the query text persisted with a search. The
	// query is metadata; complete Markdown content is never stored.
	MaxStoredQueryBytes = 2048
)

// Sentinel errors for feedback lookups.
var (
	// ErrSearchNotFound means the search ID is not recorded.
	ErrSearchNotFound = errors.New("storage: search not found")
	// ErrResultNotFound means the result ID is not recorded for any search.
	ErrResultNotFound = errors.New("storage: result not found")
	// ErrResultMismatch means the result ID exists, but belongs to another
	// search than the given search ID.
	ErrResultMismatch = errors.New("storage: result does not belong to search")
	// ErrResultIdentityMismatch means the search result exists for the given
	// search, but its recorded path, document ID or revision does not match
	// the expected feedback identity.
	ErrResultIdentityMismatch = errors.New("storage: search result identity does not match")
)

// DB is a handle to the central SQLite database.
type DB struct {
	db   *sql.DB
	path string
}

// SearchRecord describes one recorded search invocation.
type SearchRecord struct {
	SearchID  string
	Query     string
	Mode      string
	Folder    string
	CreatedAt time.Time
}

// SearchResultRecord describes one result of a search invocation. Only the
// identity, path and content revision are stored, never the content itself.
type SearchResultRecord struct {
	SearchID   string
	ResultID   string
	Path       string
	DocumentID string
	Revision   string
}

// RecordSearchResult reports the outcome of the retention pass that follows a
// successfully stored search. It is only returned after the search and its
// results were committed. RetentionError is non-nil when the retention pass
// failed; the search itself remains stored, so callers must report this as a
// diagnostic rather than as a failure of RecordSearch.
type RecordSearchResult struct {
	Pruned         int64
	RetentionError error
}

// FeedbackRecord is one immutable feedback event.
type FeedbackRecord struct {
	ID          int64
	SearchID    string
	ResultID    string
	Path        string
	DocumentID  string
	ContentHash string
	Rating      string
	Reason      string
	CreatedAt   time.Time
}

// RatingCount is the number of feedback events with one rating value,
// optionally grouped by a document path and content hash.
type RatingCount struct {
	Path        string
	ContentHash string
	Rating      string
	Count       int
}

// migrations lists the schema migrations in order. Index i upgrades the
// schema from version i to version i+1. Migrations are applied transactionally
// and never re-applied; the current version is kept in PRAGMA user_version.
var migrations = []string{
	// Migration 1 (version 1): search history and the identity of the
	// results returned by each recorded search.
	`
CREATE TABLE searches (
	search_id      TEXT PRIMARY KEY,
	query          TEXT NOT NULL,
	mode           TEXT NOT NULL,
	folder         TEXT NOT NULL DEFAULT '',
	created_at     INTEGER NOT NULL
);

CREATE TABLE search_results (
	search_id   TEXT NOT NULL REFERENCES searches(search_id) ON DELETE CASCADE,
	result_id   TEXT NOT NULL,
	path        TEXT NOT NULL,
	document_id TEXT NOT NULL,
	revision    TEXT NOT NULL,
	PRIMARY KEY (search_id, result_id)
);

CREATE INDEX idx_search_results_result ON search_results(result_id);
`,
	// Migration 2 (version 2): feedback events. Events are append-only and
	// are associated with the concrete search result they rated.
	`
CREATE TABLE feedback (
	id           INTEGER PRIMARY KEY AUTOINCREMENT,
	search_id    TEXT NOT NULL,
	result_id    TEXT NOT NULL,
	path         TEXT NOT NULL,
	document_id  TEXT NOT NULL,
	content_hash TEXT NOT NULL,
	rating       TEXT NOT NULL CHECK (rating IN ('useful', 'not_useful', 'neutral')),
	reason       TEXT NOT NULL DEFAULT '',
	created_at   INTEGER NOT NULL,
	FOREIGN KEY (search_id, result_id) REFERENCES search_results(search_id, result_id)
);

CREATE INDEX idx_feedback_path ON feedback(path);
CREATE INDEX idx_feedback_path_hash ON feedback(path, content_hash);
CREATE INDEX idx_feedback_search_result ON feedback(search_id, result_id);
`,
	// Migration 3 (version 3): retention index for search history.
	`
CREATE INDEX idx_searches_created_at ON searches(created_at, search_id);
`,
}

// Open opens (creating it if necessary) the SQLite database at path, enables
// WAL mode, busy timeout and foreign keys, and applies pending migrations.
// An existing corrupt or inaccessible database file is reported as an error
// and is never overwritten or silently replaced.
func Open(path string) (*DB, error) {
	if strings.TrimSpace(path) == "" {
		return nil, errors.New("storage: database path must not be empty")
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, fmt.Errorf("storage: cannot resolve database path %q: %w", path, err)
	}
	if info, err := os.Stat(abs); err == nil {
		if info.IsDir() {
			return nil, fmt.Errorf("storage: database path %q is a directory", path)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("storage: cannot access database path %q: %w", path, err)
	}
	if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
		return nil, fmt.Errorf("storage: cannot create database directory: %w", err)
	}

	db, err := sql.Open("sqlite", abs)
	if err != nil {
		return nil, fmt.Errorf("storage: cannot open database %q: %w", path, err)
	}
	// One connection per process serializes writes deterministically inside
	// this process; WAL and busy_timeout coordinate across processes.
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)

	fail := func(err error) (*DB, error) {
		_ = db.Close()
		return nil, err
	}

	if err := db.Ping(); err != nil {
		return fail(fmt.Errorf("storage: cannot connect to database %q: %w", path, err))
	}
	for _, pragma := range []string{
		fmt.Sprintf("PRAGMA busy_timeout = %d", BusyTimeoutMs),
		"PRAGMA journal_mode = WAL",
		"PRAGMA synchronous = NORMAL",
		"PRAGMA foreign_keys = ON",
	} {
		if _, err := db.Exec(pragma); err != nil {
			return fail(fmt.Errorf("storage: cannot configure database %q: %w", path, err))
		}
	}
	// Reading the SQLite version forces SQLite to parse the database header,
	// so a corrupt file is detected here instead of on the first query. A
	// quick structural check adds detection of truncated or damaged pages
	// before any migration could touch the file.
	if _, err := sqliteVersion(db); err != nil {
		return fail(fmt.Errorf("storage: database %q is not usable: %w", path, err))
	}
	if err := quickCheck(db); err != nil {
		return fail(fmt.Errorf("storage: database %q is not usable: %w", path, err))
	}

	s := &DB{db: db, path: abs}
	if err := s.migrate(); err != nil {
		return fail(err)
	}
	return s, nil
}

// Close closes the database connection cleanly.
func (s *DB) Close() error {
	if s == nil || s.db == nil {
		return nil
	}
	return s.db.Close()
}

// Ping verifies that the database connection is still usable. It is used by
// the periodic availability monitor; it does not modify data.
func (s *DB) Ping(ctx context.Context) error {
	if s == nil || s.db == nil {
		return errors.New("storage: database is not open")
	}
	// A trivial query exercises the SQLite connection and statement execution
	// (not only the Go connection pool), so a closed, locked or broken database
	// is detected by the periodic availability monitor.
	var one int
	if err := s.db.QueryRowContext(ctx, "SELECT 1").Scan(&one); err != nil {
		return fmt.Errorf("storage: database is not available: %w", err)
	}
	return nil
}

// Path returns the absolute path of the database file.
func (s *DB) Path() string {
	if s == nil {
		return ""
	}
	return s.path
}

// SQLiteVersion returns the version of the embedded SQLite library.
func (s *DB) SQLiteVersion() (string, error) {
	return sqliteVersion(s.db)
}

func sqliteVersion(db *sql.DB) (string, error) {
	var version string
	if err := db.QueryRow(`SELECT sqlite_version()`).Scan(&version); err != nil {
		return "", err
	}
	return version, nil
}

func quickCheck(db *sql.DB) error {
	rows, err := db.Query(`PRAGMA quick_check`)
	if err != nil {
		return fmt.Errorf("storage: quick integrity check failed: %w", err)
	}
	defer rows.Close()
	var problems []string
	for rows.Next() {
		var line string
		if err := rows.Scan(&line); err != nil {
			return fmt.Errorf("storage: quick integrity check failed: %w", err)
		}
		if line != "ok" {
			problems = append(problems, line)
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("storage: quick integrity check failed: %w", err)
	}
	if len(problems) > 0 {
		return fmt.Errorf("storage: quick integrity check failed: %s", strings.Join(problems, "; "))
	}
	return nil
}

// SchemaVersion returns the schema version stored in the database.
func (s *DB) SchemaVersion() (int, error) {
	var version int
	if err := s.db.QueryRow(`PRAGMA user_version`).Scan(&version); err != nil {
		return 0, fmt.Errorf("storage: cannot read schema version: %w", err)
	}
	return version, nil
}

// CheckIntegrity runs SQLite's integrity_check and returns an error when the
// database is corrupted.
func (s *DB) CheckIntegrity() error {
	rows, err := s.db.Query(`PRAGMA integrity_check`)
	if err != nil {
		return fmt.Errorf("storage: integrity check failed: %w", err)
	}
	defer rows.Close()
	var problems []string
	for rows.Next() {
		var line string
		if err := rows.Scan(&line); err != nil {
			return fmt.Errorf("storage: integrity check failed: %w", err)
		}
		if line != "ok" {
			problems = append(problems, line)
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("storage: integrity check failed: %w", err)
	}
	if len(problems) > 0 {
		return fmt.Errorf("storage: integrity check failed: %s", strings.Join(problems, "; "))
	}
	return nil
}

func (s *DB) migrate() error {
	version, err := s.SchemaVersion()
	if err != nil {
		return err
	}
	if version > len(migrations) {
		return fmt.Errorf("storage: database schema version %d is newer than the supported version %d", version, len(migrations))
	}
	for next := version + 1; next <= len(migrations); next++ {
		tx, err := s.db.Begin()
		if err != nil {
			return fmt.Errorf("storage: cannot start migration %d: %w", next, err)
		}
		if _, err := tx.Exec(migrations[next-1]); err != nil {
			_ = tx.Rollback()
			return fmt.Errorf("storage: migration %d failed: %w", next, err)
		}
		if _, err := tx.Exec(fmt.Sprintf("PRAGMA user_version = %d", next)); err != nil {
			_ = tx.Rollback()
			return fmt.Errorf("storage: cannot set schema version %d: %w", next, err)
		}
		if err := tx.Commit(); err != nil {
			return fmt.Errorf("storage: cannot commit migration %d: %w", next, err)
		}
	}
	return nil
}

// RecordSearch stores one search invocation and the identities of its results
// in a single transaction and then applies search-history retention.
//
// Storing the search and running retention are reported separately. Any error
// before or during commit is returned as an error, nothing is stored and
// retention is not run. Once the transaction is committed, the search remains
// stored even if the subsequent retention fails: that failure is returned in
// RecordSearchResult.RetentionError instead of as an error of RecordSearch, and
// the search is never stored a second time.
func (s *DB) RecordSearch(rec SearchRecord, results []SearchResultRecord) (RecordSearchResult, error) {
	if strings.TrimSpace(rec.SearchID) == "" {
		return RecordSearchResult{}, errors.New("storage: search ID must not be empty")
	}
	createdAt := rec.CreatedAt
	if createdAt.IsZero() {
		createdAt = time.Now().UTC()
	}

	tx, err := s.db.Begin()
	if err != nil {
		return RecordSearchResult{}, fmt.Errorf("storage: cannot record search: %w", err)
	}
	defer tx.Rollback()

	if _, err := tx.Exec(
		`INSERT INTO searches (search_id, query, mode, folder, created_at) VALUES (?, ?, ?, ?, ?)`,
		rec.SearchID, truncateUTF8(rec.Query, MaxStoredQueryBytes), rec.Mode, rec.Folder, createdAt.UTC().UnixNano(),
	); err != nil {
		return RecordSearchResult{}, fmt.Errorf("storage: cannot record search: %w", err)
	}
	for _, r := range results {
		if r.ResultID == "" || r.Path == "" {
			continue
		}
		if _, err := tx.Exec(
			`INSERT INTO search_results (search_id, result_id, path, document_id, revision) VALUES (?, ?, ?, ?, ?)`,
			rec.SearchID, r.ResultID, r.Path, r.DocumentID, r.Revision,
		); err != nil {
			return RecordSearchResult{}, fmt.Errorf("storage: cannot record search result: %w", err)
		}
	}
	if err := tx.Commit(); err != nil {
		return RecordSearchResult{}, fmt.Errorf("storage: cannot record search: %w", err)
	}
	pruned, err := s.PruneSearchHistory(DefaultSearchRetention, DefaultSearchHistoryKeep)
	if err != nil {
		return RecordSearchResult{RetentionError: err}, nil
	}
	return RecordSearchResult{Pruned: pruned}, nil
}

// truncateUTF8 returns at most max bytes of s without splitting a UTF-8
// sequence.
func truncateUTF8(s string, max int) string {
	if len(s) <= max {
		return s
	}
	for max > 0 && !utf8.RuneStart(s[max]) {
		max--
	}
	return s[:max]
}

// PruneSearchHistory deletes search records older than retention unless they
// are referenced by feedback, and additionally keeps at most the newest
// `keep` unreferenced search records. A non-positive retention disables age
// based pruning; a non-positive keep disables the count based limit. When
// both are non-positive nothing is deleted. Search results cascade with their
// search. Feedback events and the searches they reference are never removed.
func (s *DB) PruneSearchHistory(retention time.Duration, keep int) (int64, error) {
	if retention <= 0 && keep <= 0 {
		return 0, nil
	}
	where := `NOT EXISTS (SELECT 1 FROM feedback f WHERE f.search_id = s.search_id)`
	var args []any
	if retention > 0 {
		cutoff := time.Now().UTC().Add(-retention).UnixNano()
		where += ` AND s.created_at < ?`
		args = append(args, cutoff)
	}
	if keep > 0 {
		where += ` AND s.search_id NOT IN (
			SELECT search_id FROM searches ORDER BY created_at DESC, search_id DESC LIMIT ?
		)`
		args = append(args, keep)
	}
	res, err := s.db.Exec(
		`DELETE FROM searches WHERE search_id IN (
			SELECT s.search_id FROM searches s WHERE `+where+`
		)`, args...)
	if err != nil {
		return 0, fmt.Errorf("storage: cannot prune search history: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("storage: cannot read pruned search count: %w", err)
	}
	return n, nil
}

// LookupSearchResult validates that searchID and resultID belong together and
// returns the stored result identity.
//
// All lookups run in one read transaction so a concurrent prune cannot remove
// the search between the existence check and the result lookup; the outcome
// therefore matches one consistent database snapshot.
func (s *DB) LookupSearchResult(searchID, resultID string) (SearchResultRecord, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return SearchResultRecord{}, fmt.Errorf("storage: cannot look up search result: %w", err)
	}
	defer tx.Rollback()

	var one int
	err = tx.QueryRow(`SELECT 1 FROM searches WHERE search_id = ?`, searchID).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return SearchResultRecord{}, ErrSearchNotFound
	}
	if err != nil {
		return SearchResultRecord{}, fmt.Errorf("storage: cannot look up search: %w", err)
	}

	var rec SearchResultRecord
	err = tx.QueryRow(
		`SELECT search_id, result_id, path, document_id, revision FROM search_results WHERE search_id = ? AND result_id = ?`,
		searchID, resultID,
	).Scan(&rec.SearchID, &rec.ResultID, &rec.Path, &rec.DocumentID, &rec.Revision)
	if err == nil {
		return rec, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return SearchResultRecord{}, fmt.Errorf("storage: cannot look up search result: %w", err)
	}

	// Distinguish a result from another search (mismatch) from an entirely
	// unknown result ID.
	var other string
	err = tx.QueryRow(`SELECT search_id FROM search_results WHERE result_id = ? LIMIT 1`, resultID).Scan(&other)
	if err == nil {
		return SearchResultRecord{}, ErrResultMismatch
	}
	if errors.Is(err, sql.ErrNoRows) {
		return SearchResultRecord{}, ErrResultNotFound
	}
	return SearchResultRecord{}, fmt.Errorf("storage: cannot look up search result: %w", err)
}

// InsertFeedback atomically appends one immutable feedback event and returns
// it with its assigned ID and creation time.
//
// The conditional INSERT ... SELECT ... RETURNING succeeds only when the
// referenced search result still exists and its search ID, result ID, path,
// document ID and revision match rec. SQLite executes this as one atomic
// statement, so concurrent search-history retention cannot remove the result
// between validation and insertion: either the feedback is stored first (and
// retention then keeps the referenced search), or retention removes the result
// first (and no feedback is inserted). Missing or changed targets are reported
// with the sentinel errors of this package; genuine database errors are
// returned as wrapped storage errors instead.
func (s *DB) InsertFeedback(rec FeedbackRecord) (FeedbackRecord, error) {
	createdAt := rec.CreatedAt
	if createdAt.IsZero() {
		createdAt = time.Now().UTC()
	}
	var id int64
	err := s.db.QueryRow(
		`INSERT INTO feedback (search_id, result_id, path, document_id, content_hash, rating, reason, created_at)
		 SELECT sr.search_id, sr.result_id, sr.path, sr.document_id, sr.revision, ?, ?, ?
		 FROM search_results AS sr
		 WHERE sr.search_id = ? AND sr.result_id = ? AND sr.path = ? AND sr.document_id = ? AND sr.revision = ?
		 RETURNING id`,
		rec.Rating, rec.Reason, createdAt.UTC().UnixNano(),
		rec.SearchID, rec.ResultID, rec.Path, rec.DocumentID, rec.ContentHash,
	).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return FeedbackRecord{}, s.missingFeedbackTargetError(rec)
	}
	if err != nil {
		return FeedbackRecord{}, fmt.Errorf("storage: cannot insert feedback: %w", err)
	}
	rec.ID = id
	rec.CreatedAt = createdAt.UTC()
	return rec, nil
}

// missingFeedbackTargetError determines why a conditional feedback insert
// selected no search result row. Existing missing-identity errors are reused;
// a row that exists with a different path, document ID or revision becomes
// ErrResultIdentityMismatch so callers never silently replace the checked
// document identity.
func (s *DB) missingFeedbackTargetError(rec FeedbackRecord) error {
	current, err := s.LookupSearchResult(rec.SearchID, rec.ResultID)
	if err != nil {
		return err
	}
	if current.Path != rec.Path || current.DocumentID != rec.DocumentID || current.Revision != rec.ContentHash {
		return ErrResultIdentityMismatch
	}
	// The conditional insert saw no matching row, but the same identity is
	// visible now (for example after a concurrent delete and recreate). Do not
	// retry silently or report a retention conflict.
	return fmt.Errorf("%w: search result changed during feedback insert", ErrResultIdentityMismatch)
}

const feedbackColumns = `id, search_id, result_id, path, document_id, content_hash, rating, reason, created_at`

// FeedbackForDocument returns all feedback events for a vault-relative path
// in chronological order.
func (s *DB) FeedbackForDocument(path string) ([]FeedbackRecord, error) {
	rows, err := s.db.Query(
		`SELECT `+feedbackColumns+` FROM feedback WHERE path = ? ORDER BY created_at ASC, id ASC`, path)
	if err != nil {
		return nil, fmt.Errorf("storage: cannot read feedback: %w", err)
	}
	defer rows.Close()
	return scanFeedback(rows)
}

// FeedbackForSearchResult returns all feedback events for one result of one
// search invocation in chronological order.
func (s *DB) FeedbackForSearchResult(searchID, resultID string) ([]FeedbackRecord, error) {
	rows, err := s.db.Query(
		`SELECT `+feedbackColumns+` FROM feedback WHERE search_id = ? AND result_id = ? ORDER BY created_at ASC, id ASC`,
		searchID, resultID)
	if err != nil {
		return nil, fmt.Errorf("storage: cannot read feedback: %w", err)
	}
	defer rows.Close()
	return scanFeedback(rows)
}

func scanFeedback(rows *sql.Rows) ([]FeedbackRecord, error) {
	out := []FeedbackRecord{}
	for rows.Next() {
		var rec FeedbackRecord
		var created int64
		if err := rows.Scan(&rec.ID, &rec.SearchID, &rec.ResultID, &rec.Path, &rec.DocumentID, &rec.ContentHash, &rec.Rating, &rec.Reason, &created); err != nil {
			return nil, fmt.Errorf("storage: cannot read feedback: %w", err)
		}
		rec.CreatedAt = time.Unix(0, created).UTC()
		out = append(out, rec)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("storage: cannot read feedback: %w", err)
	}
	return out, nil
}

// RatingCountsForDocument returns the number of feedback events per rating
// value for a path, across all content revisions.
func (s *DB) RatingCountsForDocument(path string) ([]RatingCount, error) {
	return s.ratingCounts(
		`SELECT rating, COUNT(*) FROM feedback WHERE path = ? GROUP BY rating`, path)
}

// RatingCountsForRevision returns the number of feedback events per rating
// value for one exact content revision of a path.
func (s *DB) RatingCountsForRevision(path, contentHash string) ([]RatingCount, error) {
	return s.ratingCounts(
		`SELECT rating, COUNT(*) FROM feedback WHERE path = ? AND content_hash = ? GROUP BY rating`,
		path, contentHash)
}

// RatingCountsForAllRevisions returns the counts per path, content hash and
// rating. It is used to build the search weighting in one query.
func (s *DB) RatingCountsForAllRevisions() ([]RatingCount, error) {
	rows, err := s.db.Query(
		`SELECT path, content_hash, rating, COUNT(*) FROM feedback GROUP BY path, content_hash, rating`)
	if err != nil {
		return nil, fmt.Errorf("storage: cannot read rating counts: %w", err)
	}
	defer rows.Close()
	out := []RatingCount{}
	for rows.Next() {
		var c RatingCount
		if err := rows.Scan(&c.Path, &c.ContentHash, &c.Rating, &c.Count); err != nil {
			return nil, fmt.Errorf("storage: cannot read rating counts: %w", err)
		}
		out = append(out, c)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("storage: cannot read rating counts: %w", err)
	}
	return out, nil
}

func (s *DB) ratingCounts(query string, args ...any) ([]RatingCount, error) {
	rows, err := s.db.Query(query, args...)
	if err != nil {
		return nil, fmt.Errorf("storage: cannot read rating counts: %w", err)
	}
	defer rows.Close()
	out := []RatingCount{}
	for rows.Next() {
		var c RatingCount
		if err := rows.Scan(&c.Rating, &c.Count); err != nil {
			return nil, fmt.Errorf("storage: cannot read rating counts: %w", err)
		}
		out = append(out, c)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("storage: cannot read rating counts: %w", err)
	}
	return out, nil
}
