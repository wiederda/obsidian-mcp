package filesystem

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"
)

// List returns the direct children of a directory inside the vault.
// Entries are sorted by name. Symbolic links are reported as symlinks and
// are not followed.
func (v *Vault) List(rel string) ([]Entry, error) {
	t, err := v.resolve(rel)
	if err != nil {
		return nil, err
	}
	dir, err := v.directoryPath(t)
	if err != nil {
		return nil, err
	}
	dirents, err := os.ReadDir(dir)
	if err != nil {
		return nil, fmt.Errorf("cannot list %q: %w", displayPath(t.rel), err)
	}
	entries := make([]Entry, 0, len(dirents))
	for _, de := range dirents {
		childRel := joinRel(t.rel, de.Name())
		info, err := de.Info()
		if err != nil {
			return nil, fmt.Errorf("cannot inspect %q: %w", childRel, err)
		}
		entries = append(entries, v.entryFor(childRel, filepath.Join(dir, de.Name()), info, 0))
	}
	return entries, nil
}

// Tree returns the entries below a directory inside the vault, recursively.
// Depth is relative to the starting directory (1 = direct child). Symbolic
// links are listed but never descended into, so a link can neither cause a
// cycle nor lead outside the vault.
func (v *Vault) Tree(rel string, opts TreeOptions) ([]Entry, error) {
	t, err := v.resolve(rel)
	if err != nil {
		return nil, err
	}
	dir, err := v.directoryPath(t)
	if err != nil {
		return nil, err
	}

	maxDepth := opts.MaxDepth
	if maxDepth <= 0 {
		maxDepth = DefaultTreeDepth
	}
	maxEntries := opts.MaxEntries
	if maxEntries <= 0 {
		maxEntries = DefaultTreeMaxEntries
	}

	var entries []Entry
	err = filepath.WalkDir(dir, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return fmt.Errorf("cannot read %q: %w", v.relPath(p), walkErr)
		}
		if p == dir {
			return nil
		}
		fromStart, err := filepath.Rel(dir, p)
		if err != nil {
			return fmt.Errorf("cannot resolve %q: %w", v.relPath(p), err)
		}
		depth := strings.Count(filepath.ToSlash(fromStart), "/") + 1
		if depth > maxDepth {
			if d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return fmt.Errorf("cannot inspect %q: %w", v.relPath(p), err)
		}
		entries = append(entries, v.entryFor(v.relPath(p), p, info, depth))
		if len(entries) > maxEntries {
			return fmt.Errorf("%w: more than %d entries below %q", ErrTooManyEntries, maxEntries, displayPath(t.rel))
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return entries, nil
}

// Read returns the UTF-8 content of a text file inside the vault.
// Binary files, files that are not valid UTF-8 and files larger than the
// limit are rejected instead of being loaded.
func (v *Vault) Read(rel string, opts ReadOptions) (ReadResult, error) {
	t, err := v.resolve(rel)
	if err != nil {
		return ReadResult{}, err
	}
	path, err := v.existingPath(t)
	if err != nil {
		return ReadResult{}, err
	}
	info, err := os.Stat(path)
	if err != nil {
		return ReadResult{}, fmt.Errorf("cannot inspect %q: %w", displayPath(t.rel), err)
	}
	if err := requireRegular(info); err != nil {
		return ReadResult{}, fmt.Errorf("%s: %w", displayPath(t.rel), err)
	}

	limit := opts.MaxBytes
	if limit <= 0 {
		limit = DefaultMaxReadBytes
	}
	if info.Size() > limit {
		return ReadResult{}, fmt.Errorf("%w: %s has %d bytes, the limit is %d",
			ErrTooLarge, displayPath(t.rel), info.Size(), limit)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return ReadResult{}, fmt.Errorf("cannot read %q: %w", displayPath(t.rel), err)
	}
	if err := checkText(data); err != nil {
		return ReadResult{}, fmt.Errorf("%s: %w", displayPath(t.rel), err)
	}
	return ReadResult{
		Entry:    v.entryFor(t.rel, path, info, 0),
		Content:  data,
		Revision: revisionOf(data),
	}, nil
}

// Create writes a new text file inside the vault. Existing files are only
// replaced when Overwrite is set. Missing parent directories are only created
// when CreateParents is set.
func (v *Vault) Create(rel string, content []byte, opts CreateOptions) (Entry, error) {
	if err := checkText(content); err != nil {
		return Entry{}, fmt.Errorf("content for %q: %w", rel, err)
	}

	v.writeMu.Lock()
	defer v.writeMu.Unlock()

	t, err := v.resolve(rel)
	if err != nil {
		return Entry{}, err
	}
	if t.rel == "" {
		return Entry{}, fmt.Errorf("%w: the vault root cannot be created as a file", ErrInvalidPath)
	}
	if t.isSymlink {
		return Entry{}, fmt.Errorf("%w: %s is a symbolic link", ErrSymlink, displayPath(t.rel))
	}

	if t.exists {
		if err := requireRegular(t.info); err != nil {
			return Entry{}, fmt.Errorf("%s: %w", displayPath(t.rel), err)
		}
		if !opts.Overwrite {
			return Entry{}, fmt.Errorf("%w: %s", ErrAlreadyExists, displayPath(t.rel))
		}
		if err := requireWritable(t.info, t.rel); err != nil {
			return Entry{}, err
		}
		if err := writeFileAtomic(t.linkPath, content, t.info.Mode().Perm()); err != nil {
			return Entry{}, fmt.Errorf("cannot write %q: %w", displayPath(t.rel), err)
		}
		return v.statEntry(t.rel)
	}

	parent := filepath.Dir(t.linkPath)
	if info, err := os.Stat(parent); err != nil || !info.IsDir() {
		if !opts.CreateParents {
			return Entry{}, fmt.Errorf("%w: parent directory of %s does not exist", ErrNotFound, displayPath(t.rel))
		}
		if err := os.MkdirAll(parent, 0o755); err != nil {
			return Entry{}, fmt.Errorf("cannot create parent directory for %q: %w", displayPath(t.rel), err)
		}
		if !isWithin(v.realRoot, parent) {
			return Entry{}, fmt.Errorf("%w: %s", ErrOutsideVault, displayPath(t.rel))
		}
	}

	f, err := os.OpenFile(t.linkPath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		if errors.Is(err, fs.ErrExist) {
			return Entry{}, fmt.Errorf("%w: %s", ErrAlreadyExists, displayPath(t.rel))
		}
		return Entry{}, fmt.Errorf("cannot create %q: %w", displayPath(t.rel), err)
	}
	if _, err := f.Write(content); err != nil {
		f.Close()
		os.Remove(t.linkPath)
		return Entry{}, fmt.Errorf("cannot write %q: %w", displayPath(t.rel), err)
	}
	if err := f.Sync(); err != nil {
		f.Close()
		os.Remove(t.linkPath)
		return Entry{}, fmt.Errorf("cannot write %q: %w", displayPath(t.rel), err)
	}
	if err := f.Close(); err != nil {
		os.Remove(t.linkPath)
		return Entry{}, fmt.Errorf("cannot write %q: %w", displayPath(t.rel), err)
	}
	return v.statEntry(t.rel)
}

// Update replaces the complete content of an existing text file. The write is
// atomic where the file system supports it: content is written to a temporary
// file in the same directory and then renamed over the target.
func (v *Vault) Update(rel string, content []byte, opts UpdateOptions) (Entry, error) {
	if err := checkText(content); err != nil {
		return Entry{}, fmt.Errorf("content for %q: %w", rel, err)
	}

	v.writeMu.Lock()
	defer v.writeMu.Unlock()

	t, err := v.resolve(rel)
	if err != nil {
		return Entry{}, err
	}
	path, err := v.existingPath(t)
	if err != nil {
		return Entry{}, err
	}
	info, err := os.Stat(path)
	if err != nil {
		return Entry{}, fmt.Errorf("cannot inspect %q: %w", displayPath(t.rel), err)
	}
	if err := requireRegular(info); err != nil {
		return Entry{}, fmt.Errorf("%s: %w", displayPath(t.rel), err)
	}
	if err := requireWritable(info, t.rel); err != nil {
		return Entry{}, err
	}

	current, err := readTextFile(path, info, DefaultMaxReadBytes)
	if err != nil {
		return Entry{}, fmt.Errorf("%s: %w", displayPath(t.rel), err)
	}
	if opts.ExpectRevision != "" && revisionOf(current) != opts.ExpectRevision {
		return Entry{}, fmt.Errorf("%w: %s", ErrConflict, displayPath(t.rel))
	}
	if err := writeFileAtomic(path, content, info.Mode().Perm()); err != nil {
		return Entry{}, fmt.Errorf("cannot write %q: %w", displayPath(t.rel), err)
	}
	return v.statEntry(t.rel)
}

// Append adds text to an existing text file. The existing content is
// preserved byte for byte; no newline is inserted unless EnsureNewline is set.
func (v *Vault) Append(rel string, content []byte, opts AppendOptions) (Entry, error) {
	if err := checkText(content); err != nil {
		return Entry{}, fmt.Errorf("content for %q: %w", rel, err)
	}

	v.writeMu.Lock()
	defer v.writeMu.Unlock()

	t, err := v.resolve(rel)
	if err != nil {
		return Entry{}, err
	}
	path, err := v.existingPath(t)
	if err != nil {
		return Entry{}, err
	}
	info, err := os.Stat(path)
	if err != nil {
		return Entry{}, fmt.Errorf("cannot inspect %q: %w", displayPath(t.rel), err)
	}
	if err := requireRegular(info); err != nil {
		return Entry{}, fmt.Errorf("%s: %w", displayPath(t.rel), err)
	}
	if err := requireWritable(info, t.rel); err != nil {
		return Entry{}, err
	}

	current, err := readTextFile(path, info, DefaultMaxReadBytes)
	if err != nil {
		return Entry{}, fmt.Errorf("%s: %w", displayPath(t.rel), err)
	}
	if opts.ExpectRevision != "" && revisionOf(current) != opts.ExpectRevision {
		return Entry{}, fmt.Errorf("%w: %s", ErrConflict, displayPath(t.rel))
	}

	merged := make([]byte, 0, len(current)+len(content)+1)
	merged = append(merged, current...)
	if opts.EnsureNewline && len(current) > 0 && current[len(current)-1] != '\n' {
		merged = append(merged, '\n')
	}
	merged = append(merged, content...)

	if err := writeFileAtomic(path, merged, info.Mode().Perm()); err != nil {
		return Entry{}, fmt.Errorf("cannot write %q: %w", displayPath(t.rel), err)
	}
	return v.statEntry(t.rel)
}

// Move renames or moves a file, directory or symbolic link inside the vault.
// Existing destinations are only replaced when Overwrite is set. A directory
// cannot be moved into itself or into one of its own subdirectories.
func (v *Vault) Move(from, to string, opts MoveOptions) (Entry, error) {
	v.writeMu.Lock()
	defer v.writeMu.Unlock()

	src, err := v.resolve(from)
	if err != nil {
		return Entry{}, err
	}
	if src.rel == "" {
		return Entry{}, fmt.Errorf("%w: the vault root cannot be moved", ErrInvalidPath)
	}
	if !src.exists {
		return Entry{}, fmt.Errorf("%w: %s", ErrNotFound, displayPath(src.rel))
	}

	dst, err := v.resolve(to)
	if err != nil {
		return Entry{}, err
	}
	if dst.rel == "" {
		return Entry{}, fmt.Errorf("%w: the vault root cannot be replaced", ErrInvalidPath)
	}
	if src.rel == dst.rel {
		return Entry{}, fmt.Errorf("%w: source and destination are identical", ErrInvalidPath)
	}

	if dst.exists {
		if !os.SameFile(src.info, dst.info) {
			if !opts.Overwrite {
				return Entry{}, fmt.Errorf("%w: %s", ErrAlreadyExists, displayPath(dst.rel))
			}
			if dst.info.IsDir() {
				return Entry{}, fmt.Errorf("%w: %s", ErrIsDirectory, displayPath(dst.rel))
			}
			if dst.isSymlink {
				return Entry{}, fmt.Errorf("%w: %s", ErrSymlink, displayPath(dst.rel))
			}
		}
	}

	if src.info.IsDir() {
		if isWithin(src.linkPath, dst.linkPath) {
			return Entry{}, fmt.Errorf("%w: cannot move directory %q into itself", ErrInvalidPath, displayPath(src.rel))
		}
	}

	if info, err := os.Stat(filepath.Dir(dst.linkPath)); err != nil || !info.IsDir() {
		return Entry{}, fmt.Errorf("%w: destination directory of %q does not exist", ErrNotFound, displayPath(dst.rel))
	}

	if err := os.Rename(src.linkPath, dst.linkPath); err != nil {
		return Entry{}, fmt.Errorf("cannot move %q to %q: %w", displayPath(src.rel), displayPath(dst.rel), err)
	}
	return v.statEntry(dst.rel)
}

// Delete removes a file, symbolic link or directory inside the vault.
// Deleting a directory requires Recursive. The vault root can never be deleted.
// A symbolic link is removed itself; its target is never touched.
func (v *Vault) Delete(rel string, opts DeleteOptions) error {
	v.writeMu.Lock()
	defer v.writeMu.Unlock()

	t, err := v.resolve(rel)
	if err != nil {
		return err
	}
	if t.rel == "" {
		return fmt.Errorf("%w: the vault root cannot be deleted", ErrInvalidPath)
	}
	if !t.exists {
		return fmt.Errorf("%w: %s", ErrNotFound, displayPath(t.rel))
	}

	if t.info.IsDir() && !t.isSymlink {
		if !opts.Recursive {
			return fmt.Errorf("%w: %s (Recursive is required for directories)", ErrIsDirectory, displayPath(t.rel))
		}
		if err := os.RemoveAll(t.linkPath); err != nil {
			return fmt.Errorf("cannot delete %q: %w", displayPath(t.rel), err)
		}
		return nil
	}
	if err := os.Remove(t.linkPath); err != nil {
		return fmt.Errorf("cannot delete %q: %w", displayPath(t.rel), err)
	}
	return nil
}

// Exists reports whether a path exists inside the vault. Invalid paths and
// paths outside the vault are errors, not a false result.
func (v *Vault) Exists(rel string) (bool, error) {
	t, err := v.resolve(rel)
	if err != nil {
		return false, err
	}
	return t.exists, nil
}

// existingPath returns the path whose content operations must use: the
// resolved target for symlinks inside the vault, the entry itself otherwise.
func (v *Vault) existingPath(t target) (string, error) {
	if !t.exists {
		return "", fmt.Errorf("%w: %s", ErrNotFound, displayPath(t.rel))
	}
	if t.isSymlink {
		if t.broken {
			return "", fmt.Errorf("%w: %s", ErrBrokenLink, displayPath(t.rel))
		}
		if t.external {
			return "", fmt.Errorf("%w: symbolic link %s points outside the vault", ErrOutsideVault, displayPath(t.rel))
		}
		return t.realPath, nil
	}
	return t.linkPath, nil
}

// directoryPath returns the real directory path for List and Tree.
func (v *Vault) directoryPath(t target) (string, error) {
	if !t.exists {
		return "", fmt.Errorf("%w: %s", ErrNotFound, displayPath(t.rel))
	}
	if t.isSymlink {
		if t.broken {
			return "", fmt.Errorf("%w: %s", ErrBrokenLink, displayPath(t.rel))
		}
		if t.external {
			return "", fmt.Errorf("%w: symbolic link %s points outside the vault", ErrOutsideVault, displayPath(t.rel))
		}
		info, err := os.Stat(t.realPath)
		if err != nil {
			return "", fmt.Errorf("cannot inspect %q: %w", displayPath(t.rel), err)
		}
		if !info.IsDir() {
			return "", fmt.Errorf("%w: %s", ErrNotDirectory, displayPath(t.rel))
		}
		return t.realPath, nil
	}
	if !t.info.IsDir() {
		return "", fmt.Errorf("%w: %s", ErrNotDirectory, displayPath(t.rel))
	}
	return t.linkPath, nil
}

func (v *Vault) statEntry(rel string) (Entry, error) {
	t, err := v.resolve(rel)
	if err != nil {
		return Entry{}, err
	}
	if !t.exists {
		return Entry{}, fmt.Errorf("%w: %s", ErrNotFound, displayPath(t.rel))
	}
	return v.entryFor(t.rel, t.linkPath, t.info, 0), nil
}

func (v *Vault) relPath(abs string) string {
	rel, err := filepath.Rel(v.realRoot, abs)
	if err != nil {
		return abs
	}
	return filepath.ToSlash(rel)
}

func joinRel(base, name string) string {
	if base == "" {
		return name
	}
	return base + "/" + name
}

func requireRegular(info fs.FileInfo) error {
	if info.IsDir() {
		return ErrIsDirectory
	}
	if !info.Mode().IsRegular() {
		return ErrNotRegularFile
	}
	return nil
}

// requireWritable rejects files without any write permission bit. This is
// needed because an atomic rename would otherwise replace a read-only file
// on POSIX systems without any error.
func requireWritable(info fs.FileInfo, rel string) error {
	if info.Mode().Perm()&0o222 == 0 {
		return fmt.Errorf("cannot write %q: %w", displayPath(rel), fs.ErrPermission)
	}
	return nil
}

// checkText rejects binary and non-UTF-8 content.
func checkText(data []byte) error {
	if bytes.IndexByte(data, 0) >= 0 {
		return fmt.Errorf("%w: contains NUL bytes", ErrBinaryFile)
	}
	if !utf8.Valid(data) {
		return fmt.Errorf("%w: invalid UTF-8", ErrNotText)
	}
	return nil
}

func readTextFile(path string, info fs.FileInfo, limit int64) ([]byte, error) {
	if info.Size() > limit {
		return nil, fmt.Errorf("%w: %d bytes, the limit is %d", ErrTooLarge, info.Size(), limit)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("cannot read file: %w", err)
	}
	if err := checkText(data); err != nil {
		return nil, err
	}
	return data, nil
}

// writeFileAtomic writes data to a temporary file in the target directory,
// flushes it and renames it over the target.
func writeFileAtomic(path string, data []byte, perm fs.FileMode) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), ".obsidian-mcp-*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()

	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		os.Remove(tmpName)
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		os.Remove(tmpName)
		return err
	}
	if err := tmp.Close(); err != nil {
		os.Remove(tmpName)
		return err
	}
	if err := os.Chmod(tmpName, perm); err != nil {
		os.Remove(tmpName)
		return err
	}
	if err := os.Rename(tmpName, path); err != nil {
		os.Remove(tmpName)
		return err
	}
	return nil
}

func hashFile(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", fmt.Errorf("cannot open file: %w", err)
	}
	defer f.Close()

	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", fmt.Errorf("cannot read file: %w", err)
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}
