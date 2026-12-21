// Package filesystem provides safe access to the files of a configured
// Obsidian vault.
//
// Every operation is restricted to the vault directory. Paths passed to the
// API are relative to the vault root, use forward or backward slashes and are
// validated before any file system call. Symbolic links are resolved and
// checked so that they can never leave the vault.
//
// The package has no dependency on MCP, HTTP, STDIO or operating system
// services. It is the shared foundation for all later transports.
package filesystem

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// Limits and defaults.
const (
	// DefaultMaxReadBytes is the largest file Read loads into memory (8 MiB).
	DefaultMaxReadBytes = 8 << 20
	// DefaultTreeDepth is the recursion depth used by Tree when MaxDepth is 0.
	DefaultTreeDepth = 8
	// DefaultTreeMaxEntries is the entry limit used by Tree when MaxEntries is 0.
	DefaultTreeMaxEntries = 10000
	// MaxPathBytes bounds vault-relative path strings.
	MaxPathBytes = 32 * 1024
	// MaxReadBytesLimit is the largest explicit Read max_bytes value.
	MaxReadBytesLimit = 64 << 20
	// MaxTreeDepth is the largest accepted Tree MaxDepth value.
	MaxTreeDepth = 64
	// MaxTreeEntriesLimit is the largest accepted Tree MaxEntries value.
	MaxTreeEntriesLimit = 100000
)

// Sentinel errors. Callers can inspect them with errors.Is.
var (
	// ErrInvalidPath marks syntactically invalid or forbidden paths, for
	// example paths containing NUL bytes, colons or Windows device names.
	ErrInvalidPath = errors.New("invalid path")
	// ErrOutsideVault marks paths or symbolic links that leave the vault.
	ErrOutsideVault = errors.New("path outside the vault")
	// ErrNotFound marks a path that does not exist inside the vault.
	ErrNotFound = errors.New("not found")
	// ErrAlreadyExists marks a creation or move target that already exists.
	ErrAlreadyExists = errors.New("already exists")
	// ErrNotDirectory marks an operation that expects a directory.
	ErrNotDirectory = errors.New("not a directory")
	// ErrIsDirectory marks an operation that expects a file.
	ErrIsDirectory = errors.New("is a directory")
	// ErrNotRegularFile marks special files (devices, sockets, pipes).
	ErrNotRegularFile = errors.New("not a regular file")
	// ErrSymlink marks operations that refuse to work through a symbolic link.
	ErrSymlink = errors.New("symbolic link not allowed")
	// ErrBrokenLink marks a symbolic link whose target cannot be resolved.
	ErrBrokenLink = errors.New("broken symbolic link")
	// ErrBinaryFile marks files that are detected as binary (NUL bytes).
	ErrBinaryFile = errors.New("binary file")
	// ErrNotText marks content that is not valid UTF-8.
	ErrNotText = errors.New("not UTF-8 text")
	// ErrTooLarge marks files that exceed the configured size limit.
	ErrTooLarge = errors.New("file too large")
	// ErrConflict marks an optimistic concurrency conflict: the file content
	// no longer matches the revision the caller based its change on.
	ErrConflict = errors.New("file was modified concurrently")
	// ErrTooManyEntries marks a Tree traversal that hit MaxEntries.
	ErrTooManyEntries = errors.New("too many entries")
	// ErrInvalidOption marks an option value outside its accepted range.
	ErrInvalidOption = errors.New("invalid option")
)

// Kind describes the type of a vault entry.
type Kind string

const (
	KindFile      Kind = "file"
	KindDirectory Kind = "directory"
	KindSymlink   Kind = "symlink"
)

// Entry describes a file, directory or symbolic link inside the vault.
type Entry struct {
	// Path is the vault-relative path with forward slashes.
	Path string `json:"path"`
	// Name is the last path element.
	Name string `json:"name"`
	// Kind is file, directory or symlink. Symlinks are reported as symlinks
	// and never followed implicitly in List or Tree.
	Kind Kind `json:"kind"`
	// IsDir is true only for real directories (not for symlinks to directories).
	IsDir bool `json:"is_dir"`
	// Extension is the file extension including the dot, empty for
	// directories and names without extension.
	Extension string `json:"extension,omitempty"`
	// Size is the file size in bytes (for symlinks: the link itself).
	Size int64 `json:"size"`
	// Modified is the modification time.
	Modified time.Time `json:"modified"`
	// Depth is the depth relative to the starting directory of Tree
	// (1 = direct child). It is 0 for List results.
	Depth int `json:"depth,omitempty"`
	// ExternalTarget is true for a symlink whose target lies outside the vault.
	ExternalTarget bool `json:"external_target,omitempty"`
	// BrokenLink is true for a symlink whose target cannot be resolved.
	BrokenLink bool `json:"broken_link,omitempty"`
}

// ReadOptions controls Read.
type ReadOptions struct {
	// MaxBytes limits the file size. Zero means DefaultMaxReadBytes.
	MaxBytes int64
}

// ReadResult is returned by Read.
type ReadResult struct {
	Entry    Entry  `json:"entry"`
	Content  []byte `json:"-"`
	Revision string `json:"revision"` // SHA-256 of Content, hex encoded
}

// CreateOptions controls Create.
type CreateOptions struct {
	// Overwrite allows replacing an existing regular file.
	Overwrite bool
	// CreateParents creates missing parent directories inside the vault.
	CreateParents bool
}

// UpdateOptions controls Update.
type UpdateOptions struct {
	// ExpectRevision makes the update fail with ErrConflict if the current
	// file content does not have this revision (see ReadResult.Revision).
	// Empty means no optimistic concurrency check.
	ExpectRevision string
}

// AppendOptions controls Append.
type AppendOptions struct {
	// ExpectRevision makes the append fail with ErrConflict if the current
	// file content does not have this revision.
	ExpectRevision string
	// EnsureNewline inserts a single "\n" between existing content and the
	// appended content if the existing content does not end with a newline.
	EnsureNewline bool
}

// MoveOptions controls Move.
type MoveOptions struct {
	// Overwrite allows replacing an existing destination file.
	Overwrite bool
}

// DeleteOptions controls Delete.
type DeleteOptions struct {
	// Recursive is required to delete a directory.
	Recursive bool
}

// TreeOptions controls Tree.
type TreeOptions struct {
	// MaxDepth limits the recursion depth relative to the starting
	// directory (1 = only direct children). Zero means DefaultTreeDepth.
	MaxDepth int
	// MaxEntries limits the number of returned entries. Zero means
	// DefaultTreeMaxEntries. Exceeding the limit returns ErrTooManyEntries.
	MaxEntries int
}

// Vault is a safe handle for the configured vault directory.
// It is safe for concurrent use; write operations are serialized.
//
// In addition to the resolved directory used for safe access, a Vault keeps
// the configured path and the identity of the directory that was reachable
// when it last became available. The identity prevents an unmounted NAS
// mountpoint (or a local placeholder directory left at the mountpoint) from
// being mistaken for the configured vault. See availability.go.
type Vault struct {
	configured string

	stateMu      sync.RWMutex
	probeMu      sync.Mutex
	realRoot     string
	identity     *rootIdentity
	availability Availability
	listener     func(Availability)

	writeMu sync.Mutex
}

// Open validates that path is an existing, readable directory and returns a
// strict Vault handle. It is kept for callers and tests that require a
// reachable vault immediately. Missing or inaccessible directories are
// reported as errors; there is no fallback to another directory.
//
// Server startup uses OpenConfigured instead, which accepts temporarily
// unavailable paths and represents them through Status.
func Open(path string) (*Vault, error) {
	v, err := OpenConfigured(path)
	if err != nil {
		return nil, err
	}
	if !v.Available() {
		return nil, fmt.Errorf("vault %q is not accessible: %s", path, v.Status().Cause)
	}
	return v, nil
}

// Root returns the normalized absolute path currently used for the vault.
// While the vault is unavailable this is the configured absolute path.
func (v *Vault) Root() string {
	return v.rootPath()
}

// ExistingRevision returns the revision (SHA-256 hex) of an existing text
// file without loading it into memory as a whole.
func (v *Vault) ExistingRevision(rel string) (string, error) {
	t, err := v.resolve(rel)
	if err != nil {
		return "", err
	}
	path, err := v.existingPath(t)
	if err != nil {
		return "", err
	}
	root, err := v.openRoot()
	if err != nil {
		return "", err
	}
	defer root.Close()
	anchored, err := v.relUnderRoot(path)
	if err != nil {
		return "", err
	}
	f, err := root.Open(anchored)
	if err != nil {
		return "", fmt.Errorf("cannot open %q: %w", displayPath(t.rel), wrapRootError(err))
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return "", fmt.Errorf("cannot inspect %q: %w", displayPath(t.rel), err)
	}
	if err := requireRegular(info); err != nil {
		return "", fmt.Errorf("%s: %w", displayPath(t.rel), err)
	}
	rev, err := hashReader(f)
	if err != nil {
		return "", fmt.Errorf("%s: %w", displayPath(t.rel), wrapRootError(err))
	}
	return rev, nil
}

// entryFor builds an Entry for an already resolved filesystem path.
func (v *Vault) entryFor(rel, abs string, info fs.FileInfo, depth int) Entry {
	kind := KindFile
	isDir := info.IsDir()
	switch {
	case info.Mode()&fs.ModeSymlink != 0:
		kind = KindSymlink
	case isDir:
		kind = KindDirectory
	}
	e := Entry{
		Path:     rel,
		Name:     pathBase(rel),
		Kind:     kind,
		IsDir:    isDir,
		Size:     info.Size(),
		Modified: info.ModTime(),
		Depth:    depth,
	}
	if kind == KindFile {
		e.Extension = filepath.Ext(e.Name)
	}
	if kind == KindSymlink {
		target, err := filepath.EvalSymlinks(abs)
		switch {
		case err != nil:
			e.BrokenLink = true
		case !isWithin(v.rootPath(), target):
			e.ExternalTarget = true
		}
	}
	return e
}

func revisionOf(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func displayPath(rel string) string {
	if rel == "" {
		return "."
	}
	return rel
}

func pathBase(rel string) string {
	if i := strings.LastIndexByte(rel, '/'); i >= 0 {
		return rel[i+1:]
	}
	return rel
}
