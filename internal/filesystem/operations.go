package filesystem

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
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
	root, err := v.openRoot()
	if err != nil {
		return nil, err
	}
	defer root.Close()
	dirRel, err := v.relUnderRoot(dir)
	if err != nil {
		return nil, err
	}
	f, err := root.Open(dirRel)
	if err != nil {
		return nil, fmt.Errorf("cannot list %q: %w", displayPath(t.rel), wrapRootError(err))
	}
	dirents, err := f.ReadDir(-1)
	closeErr := f.Close()
	if err != nil {
		return nil, fmt.Errorf("cannot list %q: %w", displayPath(t.rel), wrapRootError(err))
	}
	if closeErr != nil {
		return nil, fmt.Errorf("cannot list %q: %w", displayPath(t.rel), closeErr)
	}
	sort.Slice(dirents, func(i, j int) bool { return dirents[i].Name() < dirents[j].Name() })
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
	if opts.MaxDepth > MaxTreeDepth {
		return nil, fmt.Errorf("%w: MaxDepth %d exceeds %d", ErrInvalidOption, opts.MaxDepth, MaxTreeDepth)
	}
	if opts.MaxEntries > MaxTreeEntriesLimit {
		return nil, fmt.Errorf("%w: MaxEntries %d exceeds %d", ErrInvalidOption, opts.MaxEntries, MaxTreeEntriesLimit)
	}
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

	rootPath := v.rootPath()
	root, err := v.openRoot()
	if err != nil {
		return nil, err
	}
	defer root.Close()
	baseRel, err := v.relUnderRoot(dir)
	if err != nil {
		return nil, err
	}
	// os.Root.FS requires slash-separated fs.FS paths on every platform;
	// filepath.Clean would convert them to backslashes on Windows, which the
	// root file system rejects with "invalid argument".
	baseFS := filepath.ToSlash(baseRel)
	basePath := path.Clean(baseFS)

	var entries []Entry
	err = fs.WalkDir(root.FS(), basePath, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return fmt.Errorf("cannot read %q: %w", v.relPath(filepath.Join(rootPath, filepath.FromSlash(p))), wrapRootError(walkErr))
		}
		if p == basePath {
			return nil
		}
		relFromStart := strings.TrimPrefix(p, basePath+"/")
		depth := strings.Count(relFromStart, "/") + 1
		if depth > maxDepth {
			if d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		childRel := filepath.ToSlash(p)
		childAbs := filepath.Join(rootPath, filepath.FromSlash(p))
		info, err := d.Info()
		if err != nil {
			return fmt.Errorf("cannot inspect %q: %w", childRel, err)
		}
		entries = append(entries, v.entryFor(childRel, childAbs, info, depth))
		if len(entries) > maxEntries {
			return fmt.Errorf("%w: more than %d entries below %q", ErrTooManyEntries, maxEntries, displayPath(t.rel))
		}
		if d.IsDir() && depth >= maxDepth {
			return fs.SkipDir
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
	limit := opts.MaxBytes
	if limit < 0 {
		return ReadResult{}, fmt.Errorf("%w: MaxBytes must not be negative", ErrInvalidOption)
	}
	if limit > MaxReadBytesLimit {
		return ReadResult{}, fmt.Errorf("%w: MaxBytes %d exceeds %d", ErrInvalidOption, limit, MaxReadBytesLimit)
	}
	if limit == 0 {
		limit = DefaultMaxReadBytes
	}

	t, err := v.resolve(rel)
	if err != nil {
		return ReadResult{}, err
	}
	path, err := v.existingPath(t)
	if err != nil {
		return ReadResult{}, err
	}
	root, err := v.openRoot()
	if err != nil {
		return ReadResult{}, err
	}
	defer root.Close()
	anchored, err := v.relUnderRoot(path)
	if err != nil {
		return ReadResult{}, err
	}

	f, err := root.Open(anchored)
	if err != nil {
		return ReadResult{}, fmt.Errorf("cannot open %q: %w", displayPath(t.rel), wrapRootError(err))
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return ReadResult{}, fmt.Errorf("cannot inspect %q: %w", displayPath(t.rel), err)
	}
	if err := requireRegular(info); err != nil {
		return ReadResult{}, fmt.Errorf("%s: %w", displayPath(t.rel), err)
	}
	if info.Size() > limit {
		return ReadResult{}, fmt.Errorf("%w: %s has %d bytes, the limit is %d",
			ErrTooLarge, displayPath(t.rel), info.Size(), limit)
	}
	data, err := readAllLimit(f, limit)
	if err != nil {
		if errors.Is(err, ErrTooLarge) {
			return ReadResult{}, fmt.Errorf("%w: %s exceeds the limit of %d bytes",
				ErrTooLarge, displayPath(t.rel), limit)
		}
		return ReadResult{}, fmt.Errorf("cannot read %q: %w", displayPath(t.rel), wrapRootError(err))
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

	root, err := v.openRoot()
	if err != nil {
		return Entry{}, err
	}
	defer root.Close()
	targetRel, err := v.relUnderRoot(t.linkPath)
	if err != nil {
		return Entry{}, err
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
		if err := writeFileAtomicAnchored(root, targetRel, content, t.info.Mode().Perm(), nil); err != nil {
			return Entry{}, fmt.Errorf("cannot write %q: %w", displayPath(t.rel), wrapRootError(err))
		}
		return v.statEntry(t.rel)
	}

	parentRel := filepath.Dir(targetRel)
	if parentRel == "." && targetRel != "." {
		parentRel = "."
	}
	parentInfo, parentErr := root.Stat(parentRel)
	needParents := parentErr != nil || !parentInfo.IsDir()
	if needParents {
		switch {
		case parentErr == nil:
			if !opts.CreateParents {
				return Entry{}, fmt.Errorf("%w: parent directory of %s does not exist or is not a directory", ErrNotFound, displayPath(t.rel))
			}
		case errors.Is(parentErr, fs.ErrNotExist):
			if !opts.CreateParents {
				return Entry{}, fmt.Errorf("%w: parent directory of %s does not exist", ErrNotFound, displayPath(t.rel))
			}
		default:
			return Entry{}, fmt.Errorf("cannot inspect parent directory for %q: %w", displayPath(t.rel), wrapRootError(parentErr))
		}
		if err := root.MkdirAll(parentRel, 0o755); err != nil {
			return Entry{}, fmt.Errorf("cannot create parent directory for %q: %w", displayPath(t.rel), wrapRootError(err))
		}
	}

	f, err := root.OpenFile(targetRel, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		if errors.Is(err, fs.ErrExist) {
			return Entry{}, fmt.Errorf("%w: %s", ErrAlreadyExists, displayPath(t.rel))
		}
		return Entry{}, fmt.Errorf("cannot create %q: %w", displayPath(t.rel), wrapRootError(err))
	}
	if _, err := f.Write(content); err != nil {
		f.Close()
		_ = root.Remove(targetRel)
		return Entry{}, fmt.Errorf("cannot write %q: %w", displayPath(t.rel), err)
	}
	if err := f.Sync(); err != nil {
		f.Close()
		_ = root.Remove(targetRel)
		return Entry{}, fmt.Errorf("cannot write %q: %w", displayPath(t.rel), err)
	}
	if err := f.Close(); err != nil {
		_ = root.Remove(targetRel)
		return Entry{}, fmt.Errorf("cannot write %q: %w", displayPath(t.rel), err)
	}
	return v.statEntry(t.rel)
}

// Update replaces the complete content of an existing text file. The write is
// atomic where the file system supports it: content is written to a temporary
// file in the same directory and then renamed over the target. With
// ExpectRevision the revision is additionally checked again immediately
// before the rename to narrow the window for external modifications.
func (v *Vault) Update(rel string, content []byte, opts UpdateOptions) (Entry, error) {
	return v.update(rel, content, opts, nil)
}

func (v *Vault) update(rel string, content []byte, opts UpdateOptions, afterTempWrite func() error) (Entry, error) {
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
	root, err := v.openRoot()
	if err != nil {
		return Entry{}, err
	}
	defer root.Close()
	anchored, err := v.relUnderRoot(path)
	if err != nil {
		return Entry{}, err
	}
	current, info, err := readTextFileAnchored(root, anchored, DefaultMaxReadBytes)
	if err != nil {
		return Entry{}, fmt.Errorf("%s: %w", displayPath(t.rel), err)
	}
	if err := requireWritable(info, t.rel); err != nil {
		return Entry{}, err
	}
	if opts.ExpectRevision != "" && revisionOf(current) != opts.ExpectRevision {
		return Entry{}, fmt.Errorf("%w: %s", ErrConflict, displayPath(t.rel))
	}
	beforeRename := revisionCheckCallback(root, anchored, opts.ExpectRevision, afterTempWrite)
	if err := writeFileAtomicAnchored(root, anchored, content, info.Mode().Perm(), beforeRename); err != nil {
		return Entry{}, writeOperationError(t.rel, err)
	}
	return v.statEntry(t.rel)
}

// Append adds text to an existing text file. The existing content is
// preserved byte for byte; no newline is inserted unless EnsureNewline is set.
func (v *Vault) Append(rel string, content []byte, opts AppendOptions) (Entry, error) {
	return v.appendContent(rel, content, opts, nil)
}

func (v *Vault) appendContent(rel string, content []byte, opts AppendOptions, afterTempWrite func() error) (Entry, error) {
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
	root, err := v.openRoot()
	if err != nil {
		return Entry{}, err
	}
	defer root.Close()
	anchored, err := v.relUnderRoot(path)
	if err != nil {
		return Entry{}, err
	}
	current, info, err := readTextFileAnchored(root, anchored, DefaultMaxReadBytes)
	if err != nil {
		return Entry{}, fmt.Errorf("%s: %w", displayPath(t.rel), err)
	}
	if err := requireWritable(info, t.rel); err != nil {
		return Entry{}, err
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

	beforeRename := revisionCheckCallback(root, anchored, opts.ExpectRevision, afterTempWrite)
	if err := writeFileAtomicAnchored(root, anchored, merged, info.Mode().Perm(), beforeRename); err != nil {
		return Entry{}, writeOperationError(t.rel, err)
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

	root, err := v.openRoot()
	if err != nil {
		return Entry{}, err
	}
	defer root.Close()
	srcRel, err := v.relUnderRoot(src.linkPath)
	if err != nil {
		return Entry{}, err
	}
	dstRel, err := v.relUnderRoot(dst.linkPath)
	if err != nil {
		return Entry{}, err
	}
	parentInfo, err := root.Stat(filepath.Dir(dstRel))
	if err != nil || !parentInfo.IsDir() {
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return Entry{}, fmt.Errorf("cannot inspect destination directory for %q: %w", displayPath(dst.rel), wrapRootError(err))
		}
		return Entry{}, fmt.Errorf("%w: destination directory of %q does not exist", ErrNotFound, displayPath(dst.rel))
	}

	if err := root.Rename(srcRel, dstRel); err != nil {
		return Entry{}, fmt.Errorf("cannot move %q to %q: %w", displayPath(src.rel), displayPath(dst.rel), wrapRootError(err))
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
	root, err := v.openRoot()
	if err != nil {
		return err
	}
	defer root.Close()
	anchored, err := v.relUnderRoot(t.linkPath)
	if err != nil {
		return err
	}

	if t.info.IsDir() && !t.isSymlink {
		if !opts.Recursive {
			return fmt.Errorf("%w: %s (Recursive is required for directories)", ErrIsDirectory, displayPath(t.rel))
		}
		if err := root.RemoveAll(anchored); err != nil {
			return fmt.Errorf("cannot delete %q: %w", displayPath(t.rel), wrapRootError(err))
		}
		return nil
	}
	if err := root.Remove(anchored); err != nil {
		return fmt.Errorf("cannot delete %q: %w", displayPath(t.rel), wrapRootError(err))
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
	rel, err := filepath.Rel(v.rootPath(), abs)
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

func readTextFileAnchored(root *os.Root, rel string, limit int64) ([]byte, fs.FileInfo, error) {
	f, err := root.Open(rel)
	if err != nil {
		return nil, nil, wrapRootError(err)
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, nil, fmt.Errorf("cannot inspect file: %w", err)
	}
	if err := requireRegular(info); err != nil {
		return nil, nil, err
	}
	if info.Size() > limit {
		return nil, nil, fmt.Errorf("%w: %d bytes, the limit is %d", ErrTooLarge, info.Size(), limit)
	}
	data, err := readAllLimit(f, limit)
	if err != nil {
		return nil, nil, err
	}
	if err := checkText(data); err != nil {
		return nil, nil, err
	}
	return data, info, nil
}

// readAllLimit reads r but never more than limit+1 bytes so a file growing
// after the size check cannot cause unbounded memory consumption.
func readAllLimit(r io.Reader, limit int64) ([]byte, error) {
	if limit < 0 {
		return nil, fmt.Errorf("%w: negative limit", ErrInvalidOption)
	}
	if limit == int64(^uint64(0)>>1) {
		return io.ReadAll(r)
	}
	data, err := io.ReadAll(io.LimitReader(r, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, fmt.Errorf("%w: exceeds limit %d", ErrTooLarge, limit)
	}
	return data, nil
}

// revisionCheckCallback builds the check that runs after the temporary file
// has been closed and before it is renamed over the target. afterTempWrite is
// an internal seam for deterministic tests; production callers pass nil. When
// ExpectRevision is set the current content revision is compared again to
// narrow the window in which an external modification could be overwritten.
func revisionCheckCallback(root *os.Root, anchored, expectRevision string, afterTempWrite func() error) func() error {
	if expectRevision == "" && afterTempWrite == nil {
		return nil
	}
	return func() error {
		if afterTempWrite != nil {
			if err := afterTempWrite(); err != nil {
				return err
			}
		}
		if expectRevision == "" {
			return nil
		}
		return checkRevisionAnchored(root, anchored, expectRevision)
	}
}

// checkRevisionAnchored re-reads the file at rel through root and compares its
// SHA-256 revision with expected. A missing file is reported as ErrNotFound, a
// deleted or replaced file therefore aborts the write instead of being
// recreated. Other read errors abort as well.
func checkRevisionAnchored(root *os.Root, rel, expected string) error {
	f, err := root.Open(rel)
	if err != nil {
		err = wrapRootError(err)
		if errors.Is(err, fs.ErrNotExist) {
			return ErrNotFound
		}
		return err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return ErrNotFound
		}
		return fmt.Errorf("cannot inspect file: %w", err)
	}
	if err := requireRegular(info); err != nil {
		return err
	}
	rev, err := hashReader(f)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return ErrNotFound
		}
		return err
	}
	if rev != expected {
		return ErrConflict
	}
	return nil
}

func writeOperationError(rel string, err error) error {
	if errors.Is(err, ErrConflict) {
		return fmt.Errorf("%w: %s", ErrConflict, displayPath(rel))
	}
	if errors.Is(err, ErrNotFound) {
		return fmt.Errorf("%w: %s", ErrNotFound, displayPath(rel))
	}
	return fmt.Errorf("cannot write %q: %w", displayPath(rel), wrapRootError(err))
}

// writeFileAtomicAnchored writes data to a temporary file below root, syncs
// it and renames it over the target. Every path is opened relative to the
// vault root handle, so a concurrently swapped symlink cannot redirect the
// operation outside the vault. If beforeRename is non-nil it is called after
// the temporary file has been closed and before the target is replaced; an
// error aborts the rename and removes the temporary file.
func writeFileAtomicAnchored(root *os.Root, targetRel string, data []byte, perm fs.FileMode, beforeRename func() error) error {
	dirRel := filepath.Dir(targetRel)
	var lastErr error
	for attempt := 0; attempt < 16; attempt++ {
		name, err := tempFileName()
		if err != nil {
			return err
		}
		tmpRel := filepath.Join(dirRel, name)
		f, err := root.OpenFile(tmpRel, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if err != nil {
			if errors.Is(err, fs.ErrExist) {
				lastErr = err
				continue
			}
			return wrapRootError(err)
		}
		cleanup := func() {
			_ = f.Close()
			_ = root.Remove(tmpRel)
		}
		if _, err := f.Write(data); err != nil {
			cleanup()
			return err
		}
		if err := f.Sync(); err != nil {
			cleanup()
			return err
		}
		if err := f.Chmod(perm); err != nil {
			cleanup()
			return err
		}
		if err := f.Close(); err != nil {
			_ = root.Remove(tmpRel)
			return err
		}
		if beforeRename != nil {
			if err := beforeRename(); err != nil {
				_ = root.Remove(tmpRel)
				return err
			}
		}
		if err := root.Rename(tmpRel, targetRel); err != nil {
			_ = root.Remove(tmpRel)
			return wrapRootError(err)
		}
		return nil
	}
	if lastErr != nil {
		return lastErr
	}
	return errors.New("cannot allocate a unique temporary file name")
}

func tempFileName() (string, error) {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", fmt.Errorf("cannot generate temporary file name: %w", err)
	}
	return ".obsidian-mcp-" + hex.EncodeToString(b[:]) + ".tmp", nil
}

func hashReader(r io.Reader) (string, error) {
	h := sha256.New()
	if _, err := io.Copy(h, r); err != nil {
		return "", fmt.Errorf("cannot read file: %w", err)
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}
