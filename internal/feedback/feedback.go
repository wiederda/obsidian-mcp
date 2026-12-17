// Package feedback implements the explicit feedback system for search results.
//
// Feedback events are stored as immutable rows through the central storage
// layer (internal/storage). The document score is derived dynamically from
// the stored events; no aggregate value is persisted. The package is
// independent of MCP, STDIO and HTTP; the MCP layer only adapts tool calls to
// this API.
package feedback

import (
	"errors"
	"math"
	"strings"
	"time"

	"obsidian-mcp/internal/search"
	"obsidian-mcp/internal/storage"
)

// Supported rating values.
const (
	RatingUseful    = "useful"
	RatingNotUseful = "not_useful"
	RatingNeutral   = "neutral"
)

// MaxReasonLength is the maximum length of an optional feedback reason in
// Unicode characters.
const MaxReasonLength = 2000

// Settled error values for invalid feedback requests.
var (
	ErrInvalidRating   = errors.New("invalid rating")
	ErrReasonTooLong   = errors.New("reason too long")
	ErrUnknownSearch   = errors.New("unknown search")
	ErrUnknownResult   = errors.New("unknown result")
	ErrResultMismatch  = errors.New("result does not belong to search")
	ErrDocumentChanged = errors.New("document changed since search")
	ErrDocumentMissing = errors.New("document no longer exists")
	ErrUnavailable     = errors.New("feedback storage is not available")
)

var validRatings = map[string]bool{
	RatingUseful:    true,
	RatingNotUseful: true,
	RatingNeutral:   true,
}

// Feedback is one immutable feedback event.
type Feedback struct {
	ID          int64     `json:"id"`
	SearchID    string    `json:"search_id"`
	ResultID    string    `json:"result_id"`
	Path        string    `json:"path"`
	DocumentID  string    `json:"document_id"`
	ContentHash string    `json:"content_hash"`
	Rating      string    `json:"rating"`
	Reason      string    `json:"reason,omitempty"`
	CreatedAt   time.Time `json:"created_at"`
}

// FeedbackRequest is the input for adding a feedback event.
type FeedbackRequest struct {
	SearchID string
	ResultID string
	Rating   string
	Reason   string
}

// Score is the dynamically computed feedback score of a document.
// Valid is false when there are no positive or negative ratings.
type Score struct {
	Valid    bool    `json:"valid"`
	Value    float64 `json:"value"`
	Positive int     `json:"positive"`
	Negative int     `json:"negative"`
	Neutral  int     `json:"neutral"`
}

// RevisionChecker returns the current content revision of a vault-relative
// path. exists is false when the document no longer exists.
type RevisionChecker func(path string) (revision string, exists bool, err error)

// Service is the internal feedback API. All persistence goes through the
// central storage layer; this package contains no SQL and opens no database
// connections of its own.
type Service struct {
	store *storage.DB
}

// New creates a feedback service backed by store.
func New(store *storage.DB) *Service {
	return &Service{store: store}
}

func (s *Service) available() bool {
	return s != nil && s.store != nil
}

// RecordSearch persists a search invocation and the identity of its results
// so that later feedback can be validated against it. Only paths, IDs and
// content revisions are stored, never Markdown content.
func (s *Service) RecordSearch(resp *search.Response) error {
	if !s.available() {
		return ErrUnavailable
	}
	if resp == nil {
		return errors.New("feedback: search response must not be nil")
	}
	if resp.SearchID == "" {
		return errors.New("feedback: search ID must not be empty")
	}
	results := make([]storage.SearchResultRecord, 0, len(resp.Results))
	for _, r := range resp.Results {
		if r.ID == "" || r.Path == "" {
			continue
		}
		results = append(results, storage.SearchResultRecord{
			SearchID:   resp.SearchID,
			ResultID:   r.ID,
			Path:       r.Path,
			DocumentID: r.DocumentID,
			Revision:   r.Revision,
		})
	}
	return s.store.RecordSearch(storage.SearchRecord{
		SearchID:  resp.SearchID,
		Query:     resp.Query,
		Mode:      string(resp.Mode),
		CreatedAt: time.Now().UTC(),
	}, results)
}

// AddFeedback validates and stores one feedback event. Every call creates a
// new immutable event; existing feedback is never overwritten.
//
// The search ID and result ID must belong together in a previously recorded
// search. If check is non-nil, the document must still exist and have the
// same content revision as when the search ran, otherwise the feedback is
// rejected. Nothing is stored when validation fails.
func (s *Service) AddFeedback(req FeedbackRequest, check RevisionChecker) (Feedback, error) {
	if !s.available() {
		return Feedback{}, ErrUnavailable
	}
	rating := strings.ToLower(strings.TrimSpace(req.Rating))
	if !validRatings[rating] {
		return Feedback{}, ErrInvalidRating
	}
	if len([]rune(req.Reason)) > MaxReasonLength {
		return Feedback{}, ErrReasonTooLong
	}
	searchID := strings.TrimSpace(req.SearchID)
	resultID := strings.TrimSpace(req.ResultID)
	if searchID == "" {
		return Feedback{}, ErrUnknownSearch
	}
	if resultID == "" {
		return Feedback{}, ErrUnknownResult
	}

	result, err := s.store.LookupSearchResult(searchID, resultID)
	if err != nil {
		switch {
		case errors.Is(err, storage.ErrSearchNotFound):
			return Feedback{}, ErrUnknownSearch
		case errors.Is(err, storage.ErrResultNotFound):
			return Feedback{}, ErrUnknownResult
		case errors.Is(err, storage.ErrResultMismatch):
			return Feedback{}, ErrResultMismatch
		default:
			return Feedback{}, err
		}
	}

	if check != nil {
		current, exists, err := check(result.Path)
		if err != nil {
			return Feedback{}, err
		}
		if !exists {
			return Feedback{}, ErrDocumentMissing
		}
		if current != result.Revision {
			return Feedback{}, ErrDocumentChanged
		}
	}

	rec, err := s.store.InsertFeedback(storage.FeedbackRecord{
		SearchID:    result.SearchID,
		ResultID:    result.ResultID,
		Path:        result.Path,
		DocumentID:  result.DocumentID,
		ContentHash: result.Revision,
		Rating:      rating,
		Reason:      req.Reason,
		CreatedAt:   time.Now().UTC(),
	})
	if err != nil {
		return Feedback{}, err
	}
	return feedbackFromStorage(rec), nil
}

// HistoryForDocument returns all feedback events for a vault-relative path in
// chronological order. Events for documents that no longer exist remain
// available.
func (s *Service) HistoryForDocument(path string) ([]Feedback, error) {
	if !s.available() {
		return nil, ErrUnavailable
	}
	records, err := s.store.FeedbackForDocument(path)
	if err != nil {
		return nil, err
	}
	return feedbackListFromStorage(records), nil
}

// HistoryForSearchResult returns all feedback events for one result of one
// search invocation in chronological order.
func (s *Service) HistoryForSearchResult(searchID, resultID string) ([]Feedback, error) {
	if !s.available() {
		return nil, ErrUnavailable
	}
	records, err := s.store.FeedbackForSearchResult(searchID, resultID)
	if err != nil {
		return nil, err
	}
	return feedbackListFromStorage(records), nil
}

// ScoreForDocument computes the feedback score of all ratings for a path,
// independent of the document content revision.
func (s *Service) ScoreForDocument(path string) (Score, error) {
	if !s.available() {
		return Score{}, ErrUnavailable
	}
	counts, err := s.store.RatingCountsForDocument(path)
	if err != nil {
		return Score{}, err
	}
	return scoreFromCounts(counts), nil
}

// ScoreForRevision computes the feedback score for one exact document version.
// Feedback for older revisions of the same path is not applied to new content.
func (s *Service) ScoreForRevision(path, contentHash string) (Score, error) {
	if !s.available() {
		return Score{}, ErrUnavailable
	}
	counts, err := s.store.RatingCountsForRevision(path, contentHash)
	if err != nil {
		return Score{}, err
	}
	return scoreFromCounts(counts), nil
}

// Weights carries the feedback relevance bonuses for search results, keyed by
// document path and content revision.
type Weights struct {
	bonuses map[string]float64
}

// Bonus returns the additive relevance bonus for path at the given content
// revision. Unrated documents and documents whose content changed since the
// feedback was given return 0.
func (w Weights) Bonus(path, revision string) float64 {
	if w.bonuses == nil {
		return 0
	}
	return w.bonuses[weightKey(path, revision)]
}

// SearchWeights loads the aggregated rating counts and computes the relevance
// bonus for every path and content revision. Feedback for an older revision
// never affects newer content because the lookup is revision-specific.
func (s *Service) SearchWeights() (Weights, error) {
	if !s.available() {
		return Weights{}, ErrUnavailable
	}
	counts, err := s.store.RatingCountsForAllRevisions()
	if err != nil {
		return Weights{}, err
	}
	type key struct {
		path string
		hash string
	}
	positive := map[key]int{}
	negative := map[key]int{}
	for _, c := range counts {
		k := key{c.Path, c.ContentHash}
		switch c.Rating {
		case RatingUseful:
			positive[k] += c.Count
		case RatingNotUseful:
			negative[k] += c.Count
		}
	}
	bonuses := make(map[string]float64, len(positive)+len(negative))
	seen := map[key]bool{}
	for k := range positive {
		seen[k] = true
	}
	for k := range negative {
		seen[k] = true
	}
	for k := range seen {
		bonus := RelevanceBonus(ComputeScore(positive[k], negative[k], 0))
		if bonus != 0 {
			bonuses[weightKey(k.path, k.hash)] = bonus
		}
	}
	return Weights{bonuses: bonuses}, nil
}

func weightKey(path, revision string) string {
	return path + "\x00" + revision
}

func feedbackFromStorage(rec storage.FeedbackRecord) Feedback {
	return Feedback{
		ID:          rec.ID,
		SearchID:    rec.SearchID,
		ResultID:    rec.ResultID,
		Path:        rec.Path,
		DocumentID:  rec.DocumentID,
		ContentHash: rec.ContentHash,
		Rating:      rec.Rating,
		Reason:      rec.Reason,
		CreatedAt:   rec.CreatedAt,
	}
}

func feedbackListFromStorage(records []storage.FeedbackRecord) []Feedback {
	out := make([]Feedback, 0, len(records))
	for _, rec := range records {
		out = append(out, feedbackFromStorage(rec))
	}
	return out
}

func scoreFromCounts(counts []storage.RatingCount) Score {
	var positive, negative, neutral int
	for _, c := range counts {
		switch c.Rating {
		case RatingUseful:
			positive += c.Count
		case RatingNotUseful:
			negative += c.Count
		case RatingNeutral:
			neutral += c.Count
		}
	}
	return ComputeScore(positive, negative, neutral)
}

// ComputeScore applies the documented score formula:
//
//	score = (positive - negative) / (positive + negative)
//
// Neutral ratings are ignored; without positive or negative ratings the score
// is not valid. The result is always in [-1, +1].
func ComputeScore(positive, negative, neutral int) Score {
	sc := Score{Positive: positive, Negative: negative, Neutral: neutral}
	if positive+negative == 0 {
		return sc
	}
	sc.Valid = true
	sc.Value = float64(positive-negative) / float64(positive+negative)
	return sc
}

// Weighting parameters for the search relevance integration. They are
// deliberately central and small: feedback must only be an additional factor
// and must neither replace text relevance nor exclude documents.
const (
	// MaxRelevanceBonus is the maximum absolute score adjustment.
	MaxRelevanceBonus = 2.0
	// FullConfidenceRatings is the number of useful/not_useful ratings at
	// which the cautious confidence scaling reaches 1.0.
	FullConfidenceRatings = 3.0
)

// RelevanceBonus returns the additional score for a document. Unrated
// documents and neutral-only documents get no bonus; a negative score reduces
// the relevance but never removes the document. The bonus scales linearly
// with the number of informative ratings up to FullConfidenceRatings, so a
// single rating cannot dominate:
//
//	bonus = MaxRelevanceBonus * score * min(1, informative / FullConfidenceRatings)
func RelevanceBonus(sc Score) float64 {
	if !sc.Valid || sc.Value == 0 {
		return 0
	}
	informative := float64(sc.Positive + sc.Negative)
	confidence := math.Min(1, informative/FullConfidenceRatings)
	return MaxRelevanceBonus * sc.Value * confidence
}
