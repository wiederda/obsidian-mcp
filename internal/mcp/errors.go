package mcp

import (
	"encoding/json"
	"errors"
	"io/fs"
	"path/filepath"
	"strings"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"obsidian-mcp/internal/filesystem"
)

// Stable error codes returned in the structured error payload of failed tool
// calls. They let agents distinguish the failure classes without parsing
// human-readable messages.
const (
	codeInvalidInput    = "invalid_input"
	codeInvalidSearch   = "invalid_search"
	codeNotFound        = "not_found"
	codeAccessDenied    = "access_denied"
	codeInvalidPath     = "invalid_path"
	codeAlreadyExists   = "already_exists"
	codeConflict        = "conflict"
	codeIsDirectory     = "is_directory"
	codeNotDirectory    = "not_directory"
	codeNotRegularFile  = "not_regular_file"
	codeBinaryFile      = "binary_file"
	codeNotText         = "not_text"
	codeTooLarge        = "too_large"
	codeTooManyEntries  = "too_many_entries"
	codeOperationFailed = "operation_failed"
	codeInternal        = "internal_error"

	// codeVaultUnavailable marks operations that could not be executed
	// because the configured vault itself is currently unavailable. It is
	// deliberately distinct from not_found and other file errors.
	codeVaultUnavailable = "VAULT_UNAVAILABLE"

	// Feedback-specific codes.
	codeInvalidFeedback = "invalid_feedback"
	codeUnknownSearch   = "unknown_search"
	codeUnknownResult   = "unknown_result"
	codeResultMismatch  = "result_mismatch"
	codeDocumentChanged = "document_changed"
	codeDocumentMissing = "document_missing"
	codeFeedbackStorage = "storage_error"
)

// vaultUnavailableMessage is the stable message for vault unavailability. It
// intentionally contains no absolute paths or raw operating system error text.
const vaultUnavailableMessage = "The configured vault is currently unavailable."

// toolError is the JSON document returned as the text content of a failed
// tool result (CallToolResult.IsError is true):
//
//	{"error":{"code":"not_found","message":"not found: notes/missing.md"}}
//
// Messages only mention vault-relative paths and never contain absolute paths
// or raw operating system errors.
type toolError struct {
	Code      string `json:"code"`
	Message   string `json:"message"`
	Retryable bool   `json:"retryable,omitempty"`
}

type toolErrorEnvelope struct {
	Error toolError `json:"error"`
}

// errorResult builds an MCP tool error result with a structured payload.
func errorResult(code, message string) *sdk.CallToolResult {
	return errorResultWithRetry(code, message, false)
}

func errorResultWithRetry(code, message string, retryable bool) *sdk.CallToolResult {
	payload, err := json.Marshal(toolErrorEnvelope{Error: toolError{Code: code, Message: message, Retryable: retryable}})
	if err != nil {
		payload = []byte(`{"error":{"code":"internal_error","message":"internal server error"}}`)
	}
	return &sdk.CallToolResult{
		IsError: true,
		Content: []sdk.Content{&sdk.TextContent{Text: string(payload)}},
	}
}

// errorClass describes how a vault error is reported to the client.
type errorClass struct {
	code      string
	reason    string
	retryable bool
}

// classifyVaultError maps the sentinel errors of internal/filesystem (and the
// standard file system errors wrapped by them) to stable error codes. The
// original error text is intentionally not used in tool results because
// operating system errors can contain absolute paths.
func classifyVaultError(err error) errorClass {
	switch {
	case errors.Is(err, filesystem.ErrUnavailable):
		return errorClass{codeVaultUnavailable, vaultUnavailableMessage, true}
	case errors.Is(err, filesystem.ErrInvalidPath):
		return errorClass{codeInvalidPath, "invalid path", false}
	case errors.Is(err, filesystem.ErrOutsideVault),
		errors.Is(err, filesystem.ErrSymlink),
		errors.Is(err, filesystem.ErrBrokenLink):
		return errorClass{codeInvalidPath, "path is not allowed", false}
	case errors.Is(err, filesystem.ErrNotFound), errors.Is(err, fs.ErrNotExist):
		return errorClass{codeNotFound, "not found", false}
	case errors.Is(err, fs.ErrPermission):
		return errorClass{codeAccessDenied, "access denied", false}
	case errors.Is(err, filesystem.ErrAlreadyExists):
		return errorClass{codeAlreadyExists, "already exists", false}
	case errors.Is(err, filesystem.ErrConflict):
		return errorClass{codeConflict, "file was modified concurrently since it was read; read it again and retry", true}
	case errors.Is(err, filesystem.ErrIsDirectory):
		return errorClass{codeIsDirectory, "is a directory", false}
	case errors.Is(err, filesystem.ErrNotDirectory):
		return errorClass{codeNotDirectory, "not a directory", false}
	case errors.Is(err, filesystem.ErrNotRegularFile):
		return errorClass{codeNotRegularFile, "not a regular file", false}
	case errors.Is(err, filesystem.ErrBinaryFile):
		return errorClass{codeBinaryFile, "binary file is not supported", false}
	case errors.Is(err, filesystem.ErrNotText):
		return errorClass{codeNotText, "file is not valid UTF-8 text", false}
	case errors.Is(err, filesystem.ErrTooLarge):
		return errorClass{codeTooLarge, "file too large", false}
	case errors.Is(err, filesystem.ErrTooManyEntries):
		return errorClass{codeTooManyEntries, "too many entries", false}
	default:
		return errorClass{codeOperationFailed, "file operation failed", false}
	}
}

// vaultError logs the underlying error as a diagnostic and returns a tool
// error result that only exposes the code, a generic reason and the involved
// vault-relative paths.
func (t *tools) vaultError(op string, targets []string, err error) *sdk.CallToolResult {
	ec := classifyVaultError(err)
	if ec.code == codeVaultUnavailable {
		t.logger.Warn("vault unavailable; tool not executed", "tool", op, "targets", targets, "error", err)
		return errorResultWithRetry(ec.code, ec.reason, true)
	}
	message := ec.reason
	if target := formatTargets(targets); target != "" {
		message += ": " + target
	}
	if ec.code == codeOperationFailed || ec.code == codeInternal {
		t.logger.Warn("tool failed", "tool", op, "code", ec.code, "targets", targets, "error", err)
	} else {
		t.logger.Debug("tool rejected", "tool", op, "code", ec.code, "targets", targets, "error", err)
	}
	return errorResultWithRetry(ec.code, message, ec.retryable)
}

func formatTargets(targets []string) string {
	if len(targets) == 0 {
		return ""
	}
	parts := make([]string, 0, len(targets))
	for _, target := range targets {
		if target == "" {
			target = "."
		}
		parts = append(parts, target)
	}
	return strings.Join(parts, " -> ")
}

// sanitizePaths removes the absolute vault root from a diagnostic message so
// that skipped-file details in search results stay vault-relative.
func sanitizePaths(text, root string) string {
	if text == "" || root == "" {
		return text
	}
	variants := []string{root}
	if slash := filepath.ToSlash(root); slash != root {
		variants = append(variants, slash)
	}
	for _, v := range variants {
		text = strings.ReplaceAll(text, v, ".")
	}
	return text
}
