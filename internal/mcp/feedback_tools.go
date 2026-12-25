package mcp

import (
	"context"
	"errors"
	"io/fs"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"obsidian-mcp/internal/feedback"
	"obsidian-mcp/internal/filesystem"
)

type feedbackInput struct {
	SearchID string `json:"search_id" jsonschema:"ID of the vault_search call the rated result came from (the search_id returned in the search response)."`
	ResultID string `json:"result_id" jsonschema:"ID of the rated result (results[].id returned by the same vault_search call)."`
	Rating   string `json:"rating" jsonschema:"Rating value: useful (the result was helpful), not_useful (the result was not helpful) or neutral (no clear judgement)."`
	Reason   string `json:"reason,omitempty" jsonschema:"Optional free-text reason for the rating. At most 2000 Unicode characters."`
}

type feedbackOutput struct {
	FeedbackID int64     `json:"feedback_id" jsonschema:"Unique ID of the stored feedback event."`
	SearchID   string    `json:"search_id" jsonschema:"ID of the search the rated result belongs to."`
	ResultID   string    `json:"result_id" jsonschema:"ID of the rated search result."`
	Path       string    `json:"path" jsonschema:"Vault-relative path of the rated document, as stored with the search result."`
	Rating     string    `json:"rating" jsonschema:"Stored rating value."`
	Reason     string    `json:"reason,omitempty" jsonschema:"Stored reason, if one was given."`
	CreatedAt  time.Time `json:"created_at" jsonschema:"UTC time at which the feedback event was stored."`
	ScoreAfter *float64  `json:"score_after" jsonschema:"Current feedback score of the rated document revision after this event, in the range -1 to +1. Null when no valid score exists (for example only neutral ratings) or when score calculation failed; inspect score_error for a calculation failure."`
	ScoreError string    `json:"score_error,omitempty" jsonschema:"Machine-readable error code set only when the feedback event was stored but the score could not be calculated; currently storage_error. The feedback remains stored."`
}

// recordFeedback implements vault_feedback. The client only passes IDs and
// the rating; path and document identity come from the server-side search
// record, so a client cannot rate an arbitrary path or foreign result.
func (t *tools) recordFeedback(_ context.Context, _ *sdk.CallToolRequest, in feedbackInput) (*sdk.CallToolResult, feedbackOutput, error) {
	if t.feedback == nil {
		return errorResult(codeFeedbackStorage, "feedback storage is not available"),
			feedbackOutput{}, nil
	}

	fb, err := t.feedback.AddFeedback(feedback.FeedbackRequest{
		SearchID: in.SearchID,
		ResultID: in.ResultID,
		Rating:   in.Rating,
		Reason:   in.Reason,
	}, t.checkFeedbackRevision)
	if err != nil {
		t.recordStorageFailure(err)
		if !t.storageStatus.snapshot().Available {
			return errorResultWithRetry(codeFeedbackStorage, "feedback storage is not available", true),
				feedbackOutput{}, nil
		}
		return t.feedbackError("vault_feedback", err), feedbackOutput{}, nil
	}

	// The score is informative and uses the same revision-specific identity
	// as the feedback event itself. A score lookup failure does not undo the
	// already stored feedback event or turn the tool result into an error:
	// score_after stays null and score_error identifies the failure, so the
	// client can distinguish it from a valid score of 0.
	var scoreAfter *float64
	scoreError := ""
	scoreLookup := t.scoreForRevision
	if scoreLookup == nil {
		scoreLookup = t.feedback.ScoreForRevision
	}
	if sc, serr := scoreLookup(fb.Path, fb.ContentHash); serr == nil {
		if sc.Valid {
			score := sc.Value
			scoreAfter = &score
		}
	} else {
		t.logger.Warn("cannot compute feedback score", "tool", "vault_feedback", "error", serr)
		t.recordStorageFailure(serr)
		scoreError = codeFeedbackStorage
	}

	return nil, feedbackOutput{
		FeedbackID: fb.ID,
		SearchID:   fb.SearchID,
		ResultID:   fb.ResultID,
		Path:       fb.Path,
		Rating:     fb.Rating,
		Reason:     fb.Reason,
		CreatedAt:  fb.CreatedAt,
		ScoreAfter: scoreAfter,
		ScoreError: scoreError,
	}, nil
}

// checkFeedbackRevision implements feedback.RevisionChecker with the vault
// API. Missing files are reported as non-existent; other file system errors
// are returned so the caller can report a generic tool error without leaking
// absolute paths.
func (t *tools) checkFeedbackRevision(path string) (string, bool, error) {
	rev, err := t.vault.ExistingRevision(path)
	if err != nil {
		if errors.Is(err, filesystem.ErrNotFound) || errors.Is(err, fs.ErrNotExist) {
			return "", false, nil
		}
		return "", false, err
	}
	return rev, true, nil
}

// feedbackError maps feedback errors to structured tool errors. Unexpected
// errors (file system problems, SQLite failures) are logged as diagnostics
// and reported with a generic message that never contains absolute paths.
func (t *tools) feedbackError(op string, err error) *sdk.CallToolResult {
	switch {
	case errors.Is(err, feedback.ErrInvalidRating):
		return errorResult(codeInvalidFeedback, "invalid feedback: rating must be useful, not_useful or neutral")
	case errors.Is(err, feedback.ErrReasonTooLong):
		return errorResult(codeInvalidFeedback, "invalid feedback: reason exceeds the maximum length of 2000 characters")
	case errors.Is(err, feedback.ErrInvalidReason):
		return errorResult(codeInvalidFeedback, "invalid feedback: reason must be valid UTF-8 text without NUL characters")
	case errors.Is(err, feedback.ErrUnknownSearch):
		return errorResult(codeUnknownSearch, "unknown search_id: run vault_search first and use its search_id")
	case errors.Is(err, feedback.ErrUnknownResult):
		return errorResult(codeUnknownResult, "unknown result_id: use a results[].id from the same vault_search response")
	case errors.Is(err, feedback.ErrResultMismatch):
		return errorResult(codeResultMismatch, "result_id does not belong to the given search_id")
	case errors.Is(err, feedback.ErrDocumentMissing):
		return errorResult(codeDocumentMissing, "document no longer exists; run vault_search again before rating")
	case errors.Is(err, feedback.ErrDocumentChanged):
		return errorResult(codeDocumentChanged, "document was modified since the search; run vault_search again before rating")
	case errors.Is(err, filesystem.ErrUnavailable):
		return errorResultWithRetry(codeVaultUnavailable, vaultUnavailableMessage, true)
	case errors.Is(err, feedback.ErrUnavailable):
		return errorResultWithRetry(codeFeedbackStorage, "feedback storage is not available", true)
	default:
		t.logger.Warn("tool failed", "tool", op, "code", codeFeedbackStorage, "error", err)
		return errorResult(codeFeedbackStorage, "feedback could not be stored; no feedback was saved")
	}
}
