package mcp

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"obsidian-mcp/internal/filesystem"
)

// Input and output types of the vault tools. The JSON names and the
// jsonschema descriptions define the tool schemas; required fields are the
// ones without omitempty.

type listInput struct {
	Path string `json:"path,omitempty" jsonschema:"Vault-relative directory path (forward or backward slashes). Omit or use an empty string for the vault root."`
}

type listOutput struct {
	Path    string             `json:"path" jsonschema:"The listed directory relative to the vault root; '.' is the vault root."`
	Entries []filesystem.Entry `json:"entries" jsonschema:"Direct children of the directory, sorted by name. Symbolic links are reported as symlinks and are never followed."`
	Count   int                `json:"count" jsonschema:"Number of returned entries."`
}

type treeInput struct {
	Path       string `json:"path,omitempty" jsonschema:"Vault-relative directory path (forward or backward slashes). Omit or use an empty string for the vault root."`
	MaxDepth   int    `json:"max_depth,omitempty" jsonschema:"Maximum recursion depth relative to path (1 returns only direct children). Omit or 0 for the default 8."`
	MaxEntries int    `json:"max_entries,omitempty" jsonschema:"Maximum number of entries before the call fails with code too_many_entries. Omit or 0 for the default 10000."`
}

type treeOutput struct {
	Path    string             `json:"path" jsonschema:"The listed directory relative to the vault root; '.' is the vault root."`
	Entries []filesystem.Entry `json:"entries" jsonschema:"All entries below the directory, recursively; each entry carries its depth relative to path (1 = direct child)."`
	Count   int                `json:"count" jsonschema:"Number of returned entries."`
}

type readInput struct {
	Path     string `json:"path" jsonschema:"Vault-relative path of the file to read."`
	MaxBytes int64  `json:"max_bytes,omitempty" jsonschema:"Maximum file size in bytes. Omit or 0 for the default 8 MiB (8388608)."`
}

type readOutput struct {
	Path     string    `json:"path" jsonschema:"Vault-relative path of the file."`
	Name     string    `json:"name" jsonschema:"File name without directory."`
	Content  string    `json:"content" jsonschema:"Complete UTF-8 text content of the file with original line endings."`
	Revision string    `json:"revision" jsonschema:"SHA-256 revision (hex) of the content. Pass it as expect_revision to vault_update or vault_append."`
	Size     int64     `json:"size" jsonschema:"File size in bytes."`
	Modified time.Time `json:"modified" jsonschema:"Last modification time of the file."`
}

type createInput struct {
	Path          string `json:"path" jsonschema:"Vault-relative target path of the new file."`
	Content       string `json:"content" jsonschema:"Complete UTF-8 text content of the new file (may be empty)."`
	CreateParents bool   `json:"create_parents,omitempty" jsonschema:"Create missing parent directories inside the vault. Default false."`
	Overwrite     bool   `json:"overwrite,omitempty" jsonschema:"Replace an existing file. Default false; without it an existing file is never overwritten."`
}

type updateInput struct {
	Path           string `json:"path" jsonschema:"Vault-relative path of the existing file to replace."`
	Content        string `json:"content" jsonschema:"New complete UTF-8 text content of the file (may be empty)."`
	ExpectRevision string `json:"expect_revision,omitempty" jsonschema:"Optional revision returned by vault_read or a previous write. When set, the update fails with code conflict if the file no longer has this revision."`
}

type appendInput struct {
	Path           string `json:"path" jsonschema:"Vault-relative path of the existing file to append to."`
	Content        string `json:"content" jsonschema:"UTF-8 text to append (may be empty)."`
	EnsureNewline  *bool  `json:"ensure_newline,omitempty" jsonschema:"Insert a single newline between existing and appended content if the file does not end with one. Default true."`
	ExpectRevision string `json:"expect_revision,omitempty" jsonschema:"Optional revision returned by vault_read or a previous write. When set, the append fails with code conflict if the file no longer has this revision."`
}

type moveInput struct {
	From      string `json:"from" jsonschema:"Vault-relative path of the existing file, directory or symlink to move."`
	To        string `json:"to" jsonschema:"Vault-relative destination path (new name or new location)."`
	Overwrite bool   `json:"overwrite,omitempty" jsonschema:"Replace an existing destination file. Default false; existing destinations are never overwritten and directories are never replaced."`
}

type deleteInput struct {
	Path      string `json:"path" jsonschema:"Vault-relative path of the file, symlink or directory to delete."`
	Recursive bool   `json:"recursive,omitempty" jsonschema:"Required to delete a directory (removes the directory and all of its contents). Default false."`
}

// writeOutput is returned by all modifying tools. Revision is only set by
// tools that know the complete content they wrote (vault_create, vault_update).
type writeOutput struct {
	Path     string           `json:"path" jsonschema:"Affected vault-relative path."`
	Entry    filesystem.Entry `json:"entry" jsonschema:"State of the affected entry after the operation."`
	Revision string           `json:"revision,omitempty" jsonschema:"SHA-256 revision of the written content, when known."`
}

type deleteOutput struct {
	Path    string `json:"path" jsonschema:"Vault-relative path that was deleted."`
	Deleted bool   `json:"deleted" jsonschema:"True when the entry was deleted."`
}

func displayDir(path string) string {
	if path == "" {
		return "."
	}
	return path
}

func (t *tools) list(_ context.Context, _ *sdk.CallToolRequest, in listInput) (*sdk.CallToolResult, listOutput, error) {
	entries, err := t.vault.List(in.Path)
	if err != nil {
		return t.vaultError("vault_list", []string{in.Path}, err), listOutput{}, nil
	}
	if entries == nil {
		entries = []filesystem.Entry{}
	}
	return nil, listOutput{Path: displayDir(in.Path), Entries: entries, Count: len(entries)}, nil
}

func (t *tools) tree(_ context.Context, _ *sdk.CallToolRequest, in treeInput) (*sdk.CallToolResult, treeOutput, error) {
	if in.MaxDepth < 0 {
		return errorResult(codeInvalidInput, "max_depth must not be negative"), treeOutput{}, nil
	}
	if in.MaxEntries < 0 {
		return errorResult(codeInvalidInput, "max_entries must not be negative"), treeOutput{}, nil
	}
	entries, err := t.vault.Tree(in.Path, filesystem.TreeOptions{
		MaxDepth:   in.MaxDepth,
		MaxEntries: in.MaxEntries,
	})
	if err != nil {
		return t.vaultError("vault_tree", []string{in.Path}, err), treeOutput{}, nil
	}
	if entries == nil {
		entries = []filesystem.Entry{}
	}
	return nil, treeOutput{Path: displayDir(in.Path), Entries: entries, Count: len(entries)}, nil
}

func (t *tools) read(_ context.Context, _ *sdk.CallToolRequest, in readInput) (*sdk.CallToolResult, readOutput, error) {
	if in.MaxBytes < 0 {
		return errorResult(codeInvalidInput, "max_bytes must not be negative"), readOutput{}, nil
	}
	res, err := t.vault.Read(in.Path, filesystem.ReadOptions{MaxBytes: in.MaxBytes})
	if err != nil {
		return t.vaultError("vault_read", []string{in.Path}, err), readOutput{}, nil
	}
	return nil, readOutput{
		Path:     res.Entry.Path,
		Name:     res.Entry.Name,
		Content:  string(res.Content),
		Revision: res.Revision,
		Size:     res.Entry.Size,
		Modified: res.Entry.Modified,
	}, nil
}

func (t *tools) create(_ context.Context, _ *sdk.CallToolRequest, in createInput) (*sdk.CallToolResult, writeOutput, error) {
	content := []byte(in.Content)
	entry, err := t.vault.Create(in.Path, content, filesystem.CreateOptions{
		Overwrite:     in.Overwrite,
		CreateParents: in.CreateParents,
	})
	if err != nil {
		return t.vaultError("vault_create", []string{in.Path}, err), writeOutput{}, nil
	}
	return nil, writeOutput{Path: entry.Path, Entry: entry, Revision: contentRevision(content)}, nil
}

func (t *tools) update(_ context.Context, _ *sdk.CallToolRequest, in updateInput) (*sdk.CallToolResult, writeOutput, error) {
	content := []byte(in.Content)
	entry, err := t.vault.Update(in.Path, content, filesystem.UpdateOptions{
		ExpectRevision: in.ExpectRevision,
	})
	if err != nil {
		return t.vaultError("vault_update", []string{in.Path}, err), writeOutput{}, nil
	}
	return nil, writeOutput{Path: entry.Path, Entry: entry, Revision: contentRevision(content)}, nil
}

func (t *tools) appendContent(_ context.Context, _ *sdk.CallToolRequest, in appendInput) (*sdk.CallToolResult, writeOutput, error) {
	ensureNewline := true
	if in.EnsureNewline != nil {
		ensureNewline = *in.EnsureNewline
	}
	entry, err := t.vault.Append(in.Path, []byte(in.Content), filesystem.AppendOptions{
		ExpectRevision: in.ExpectRevision,
		EnsureNewline:  ensureNewline,
	})
	if err != nil {
		return t.vaultError("vault_append", []string{in.Path}, err), writeOutput{}, nil
	}
	// The resulting content depends on the existing file, so no revision is
	// reported here; vault_read returns it.
	return nil, writeOutput{Path: entry.Path, Entry: entry}, nil
}

func (t *tools) move(_ context.Context, _ *sdk.CallToolRequest, in moveInput) (*sdk.CallToolResult, writeOutput, error) {
	entry, err := t.vault.Move(in.From, in.To, filesystem.MoveOptions{Overwrite: in.Overwrite})
	if err != nil {
		return t.vaultError("vault_move", []string{in.From, in.To}, err), writeOutput{}, nil
	}
	return nil, writeOutput{Path: entry.Path, Entry: entry}, nil
}

func (t *tools) delete(_ context.Context, _ *sdk.CallToolRequest, in deleteInput) (*sdk.CallToolResult, deleteOutput, error) {
	err := t.vault.Delete(in.Path, filesystem.DeleteOptions{Recursive: in.Recursive})
	if err != nil {
		return t.vaultError("vault_delete", []string{in.Path}, err), deleteOutput{}, nil
	}
	return nil, deleteOutput{Path: in.Path, Deleted: true}, nil
}

// contentRevision returns the SHA-256 of content in the same hex format as
// filesystem.ReadResult.Revision.
func contentRevision(content []byte) string {
	sum := sha256.Sum256(content)
	return hex.EncodeToString(sum[:])
}
