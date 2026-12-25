package filesystem

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
)

func TestOpen(t *testing.T) {
	if _, err := Open(""); !errors.Is(err, ErrInvalidPath) {
		t.Errorf("Open(\"\") = %v, want ErrInvalidPath", err)
	}
	if _, err := Open("   "); !errors.Is(err, ErrInvalidPath) {
		t.Errorf("Open(whitespace) = %v, want ErrInvalidPath", err)
	}
	if _, err := Open(filepath.Join(t.TempDir(), "missing")); err == nil {
		t.Error("Open accepted a missing directory")
	}

	file := filepath.Join(t.TempDir(), "file.md")
	if err := os.WriteFile(file, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(file); err == nil || !strings.Contains(err.Error(), "not a directory") {
		t.Errorf("Open(file) = %v, want not-a-directory error", err)
	}

	root := t.TempDir()
	v, err := Open(root)
	if err != nil {
		t.Fatalf("Open(root): %v", err)
	}
	if !filepath.IsAbs(v.Root()) {
		t.Errorf("Root() = %q, want an absolute path", v.Root())
	}
	if _, err := os.Stat(v.Root()); err != nil {
		t.Errorf("Root() is not accessible: %v", err)
	}
}

func TestOpenRootViaSymlink(t *testing.T) {
	real := t.TempDir()
	linkParent := t.TempDir()
	link := filepath.Join(linkParent, "vault-link")
	if err := os.Symlink(real, link); err != nil {
		t.Skipf("symbolic links are not available: %v", err)
	}
	v, err := Open(link)
	if err != nil {
		t.Fatalf("Open(symlink): %v", err)
	}
	if v.Root() == link {
		t.Errorf("Root() should be the resolved path, got the link path %q", v.Root())
	}
	if _, err := v.Create("note.md", []byte("content"), CreateOptions{}); err != nil {
		t.Errorf("Create through symlinked vault root: %v", err)
	}
	if _, err := os.Stat(filepath.Join(real, "note.md")); err != nil {
		t.Errorf("file was not created in the real vault: %v", err)
	}
}

func TestList(t *testing.T) {
	f := newFixture(t)
	f.write("welcome.md", "# Welcome\n")
	f.write("notes/a.md", "a")
	f.write("notes/sub/b.txt", "b")
	f.write("attachments/pic.png", "\x89PNG\r\n\x1a\n")

	entries, err := f.v.List("")
	if err != nil {
		t.Fatalf("List(\"\"): %v", err)
	}
	if got, want := pathsOf(entries), []string{"attachments", "notes", "welcome.md"}; !reflect.DeepEqual(got, want) {
		t.Errorf("List(\"\") paths = %v, want %v", got, want)
	}
	byPath := entriesByPath(entries)

	note := byPath["welcome.md"]
	if note.Kind != KindFile || note.IsDir || note.Extension != ".md" || note.Size != int64(len("# Welcome\n")) || note.Name != "welcome.md" {
		t.Errorf("unexpected file entry: %+v", note)
	}
	if note.Modified.IsZero() {
		t.Error("Modified is not set")
	}

	dir := byPath["notes"]
	if dir.Kind != KindDirectory || !dir.IsDir || dir.Name != "notes" {
		t.Errorf("unexpected directory entry: %+v", dir)
	}

	// "." is the same as the vault root.
	dotEntries, err := f.v.List(".")
	if err != nil {
		t.Fatalf("List(\".\"): %v", err)
	}
	if !reflect.DeepEqual(pathsOf(dotEntries), pathsOf(entries)) {
		t.Errorf("List(\".\") = %v, want %v", pathsOf(dotEntries), pathsOf(entries))
	}

	sub, err := f.v.List("notes")
	if err != nil {
		t.Fatalf("List(notes): %v", err)
	}
	if got, want := pathsOf(sub), []string{"notes/a.md", "notes/sub"}; !reflect.DeepEqual(got, want) {
		t.Errorf("List(notes) paths = %v, want %v", got, want)
	}

	if _, err := f.v.List("welcome.md"); !errors.Is(err, ErrNotDirectory) {
		t.Errorf("List(file) = %v, want ErrNotDirectory", err)
	}
	if _, err := f.v.List("missing"); !errors.Is(err, ErrNotFound) {
		t.Errorf("List(missing) = %v, want ErrNotFound", err)
	}
}

func TestTree(t *testing.T) {
	f := newFixture(t)
	f.write("a.md", "a")
	f.write("dir/b.md", "b")
	f.write("dir/sub/c.md", "c")
	f.write("dir/sub/deep/d.md", "d")

	depth1, err := f.v.Tree("", TreeOptions{MaxDepth: 1})
	if err != nil {
		t.Fatalf("Tree depth 1: %v", err)
	}
	if got, want := pathsOf(depth1), []string{"a.md", "dir"}; !reflect.DeepEqual(got, want) {
		t.Errorf("Tree depth 1 = %v, want %v", got, want)
	}
	for _, e := range depth1 {
		if e.Depth != 1 {
			t.Errorf("entry %q depth = %d, want 1", e.Path, e.Depth)
		}
	}

	depth2, err := f.v.Tree("", TreeOptions{MaxDepth: 2})
	if err != nil {
		t.Fatalf("Tree depth 2: %v", err)
	}
	if got, want := pathsOf(depth2), []string{"a.md", "dir", "dir/b.md", "dir/sub"}; !reflect.DeepEqual(got, want) {
		t.Errorf("Tree depth 2 = %v, want %v", got, want)
	}

	// Depth is relative to the starting directory, paths are relative to the vault.
	sub, err := f.v.Tree("dir", TreeOptions{MaxDepth: 2})
	if err != nil {
		t.Fatalf("Tree(dir): %v", err)
	}
	byPath := entriesByPath(sub)
	if got, want := pathsOf(sub), []string{"dir/b.md", "dir/sub", "dir/sub/c.md", "dir/sub/deep"}; !reflect.DeepEqual(got, want) {
		t.Errorf("Tree(dir) = %v, want %v", got, want)
	}
	if byPath["dir/b.md"].Depth != 1 || byPath["dir/sub/c.md"].Depth != 2 {
		t.Errorf("unexpected depths: %+v", sub)
	}

	// A nested starting directory must work on Windows too, where fs.FS
	// paths stay slash-separated even though OS paths use backslashes.
	nested, err := f.v.Tree("dir/sub", TreeOptions{})
	if err != nil {
		t.Fatalf("Tree(dir/sub): %v", err)
	}
	if got, want := pathsOf(nested), []string{"dir/sub/c.md", "dir/sub/deep", "dir/sub/deep/d.md"}; !reflect.DeepEqual(got, want) {
		t.Errorf("Tree(dir/sub) = %v, want %v", got, want)
	}

	// Default depth reaches all levels.
	all, err := f.v.Tree("", TreeOptions{})
	if err != nil {
		t.Fatalf("Tree default: %v", err)
	}
	if len(all) != 7 {
		t.Errorf("Tree default returned %d entries, want 7: %v", len(all), pathsOf(all))
	}

	if _, err := f.v.Tree("", TreeOptions{MaxEntries: 2}); !errors.Is(err, ErrTooManyEntries) {
		t.Errorf("Tree MaxEntries = %v, want ErrTooManyEntries", err)
	}
	if _, err := f.v.Tree("a.md", TreeOptions{}); !errors.Is(err, ErrNotDirectory) {
		t.Errorf("Tree(file) = %v, want ErrNotDirectory", err)
	}
	if _, err := f.v.Tree("missing", TreeOptions{}); !errors.Is(err, ErrNotFound) {
		t.Errorf("Tree(missing) = %v, want ErrNotFound", err)
	}
}

func TestRead(t *testing.T) {
	f := newFixture(t)
	content := "---\ntags: [test]\n---\n# Titel\r\n\r\nZeile mit Ümlauten und Emoji 📝\n"
	f.write("notes/note.md", content)
	f.write("empty.md", "")
	f.write("plain.txt", "text")

	res, err := f.v.Read("notes/note.md", ReadOptions{})
	if err != nil {
		t.Fatalf("Read: %v", err)
	}
	if string(res.Content) != content {
		t.Errorf("content changed:\n%q\nwant:\n%q", res.Content, content)
	}
	if res.Revision == "" {
		t.Error("Revision is empty")
	}
	if res.Entry.Path != "notes/note.md" || res.Entry.Kind != KindFile || res.Entry.Extension != ".md" ||
		res.Entry.Size != int64(len(content)) || res.Entry.Name != "note.md" {
		t.Errorf("unexpected entry: %+v", res.Entry)
	}

	again, err := f.v.Read("notes/note.md", ReadOptions{})
	if err != nil || again.Revision != res.Revision {
		t.Errorf("revision is not stable: %v / %q != %q", err, again.Revision, res.Revision)
	}

	empty, err := f.v.Read("empty.md", ReadOptions{})
	if err != nil || len(empty.Content) != 0 {
		t.Errorf("Read(empty) = %q, %v", empty.Content, err)
	}
	if _, err := f.v.Read("plain.txt", ReadOptions{}); err != nil {
		t.Errorf("Read(plain.txt): %v", err)
	}

	rev, err := f.v.ExistingRevision("notes/note.md")
	if err != nil || rev != res.Revision {
		t.Errorf("ExistingRevision = %q, %v; want %q", rev, err, res.Revision)
	}
}

func TestReadRejectsUnsupportedContent(t *testing.T) {
	f := newFixture(t)
	f.write("image.png", "\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR")
	f.write("latin1.txt", "caf\xe9")
	f.write("big.md", strings.Repeat("x", 100))
	f.write("dir/inside.md", "x")

	if _, err := f.v.Read("image.png", ReadOptions{}); !errors.Is(err, ErrBinaryFile) {
		t.Errorf("Read(binary) = %v, want ErrBinaryFile", err)
	}
	if _, err := f.v.Read("latin1.txt", ReadOptions{}); !errors.Is(err, ErrNotText) {
		t.Errorf("Read(non-UTF-8) = %v, want ErrNotText", err)
	}
	if _, err := f.v.Read("big.md", ReadOptions{MaxBytes: 10}); !errors.Is(err, ErrTooLarge) {
		t.Errorf("Read(too large) = %v, want ErrTooLarge", err)
	}
	if _, err := f.v.Read("dir", ReadOptions{}); !errors.Is(err, ErrIsDirectory) {
		t.Errorf("Read(directory) = %v, want ErrIsDirectory", err)
	}
	if _, err := f.v.Read("missing.md", ReadOptions{}); !errors.Is(err, ErrNotFound) {
		t.Errorf("Read(missing) = %v, want ErrNotFound", err)
	}
	if _, err := f.v.ExistingRevision("missing.md"); !errors.Is(err, ErrNotFound) {
		t.Errorf("ExistingRevision(missing) = %v, want ErrNotFound", err)
	}
}

func TestReadUnreadableFile(t *testing.T) {
	skipFileReadPermissions(t)

	f := newFixture(t)
	f.write("secret.md", "content")
	path := f.abs("secret.md")
	if err := os.Chmod(path, 0o000); err != nil {
		t.Fatalf("chmod: %v", err)
	}
	t.Cleanup(func() { os.Chmod(path, 0o644) })

	_, err := f.v.Read("secret.md", ReadOptions{})
	if err == nil {
		t.Fatal("Read succeeded on an unreadable file")
	}
	if !errors.Is(err, fs.ErrPermission) {
		t.Errorf("Read error = %v, want a permission error", err)
	}
	if !strings.Contains(err.Error(), "secret.md") {
		t.Errorf("error should name the file: %v", err)
	}
}

func TestCreate(t *testing.T) {
	f := newFixture(t)

	entry, err := f.v.Create("new.md", []byte("# Neu\n"), CreateOptions{})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if entry.Path != "new.md" || entry.Kind != KindFile || entry.Size != int64(len("# Neu\n")) {
		t.Errorf("unexpected entry: %+v", entry)
	}
	if got := f.read("new.md"); got != "# Neu\n" {
		t.Errorf("file content = %q", got)
	}

	// Existing files are not overwritten by default.
	_, err = f.v.Create("new.md", []byte("changed"), CreateOptions{})
	if !errors.Is(err, ErrAlreadyExists) {
		t.Errorf("Create existing = %v, want ErrAlreadyExists", err)
	}
	if got := f.read("new.md"); got != "# Neu\n" {
		t.Errorf("existing file was modified: %q", got)
	}

	// Overwrite must be requested explicitly.
	if _, err := f.v.Create("new.md", []byte("changed"), CreateOptions{Overwrite: true}); err != nil {
		t.Fatalf("Create overwrite: %v", err)
	}
	if got := f.read("new.md"); got != "changed" {
		t.Errorf("file content after overwrite = %q", got)
	}

	// Missing parent directories require explicit permission.
	_, err = f.v.Create("deep/nested/file.md", []byte("x"), CreateOptions{})
	if !errors.Is(err, ErrNotFound) {
		t.Errorf("Create without parents = %v, want ErrNotFound", err)
	}
	if f.exists("deep") {
		t.Error("Create without CreateParents created a directory")
	}
	if _, err := f.v.Create("deep/nested/file.md", []byte("x"), CreateOptions{CreateParents: true}); err != nil {
		t.Fatalf("Create with parents: %v", err)
	}
	if got := f.read("deep/nested/file.md"); got != "x" {
		t.Errorf("nested file content = %q", got)
	}

	// No partially created files or temp files after a rejected write.
	if _, err := f.v.Create("bad.md", []byte{0xff, 0xfe}, CreateOptions{}); !errors.Is(err, ErrNotText) {
		t.Errorf("Create invalid UTF-8 = %v, want ErrNotText", err)
	}
	if f.exists("bad.md") {
		t.Error("invalid content still created a file")
	}
	if _, err := f.v.Create("nul.md", []byte("a\x00b"), CreateOptions{}); !errors.Is(err, ErrBinaryFile) {
		t.Errorf("Create NUL content = %v, want ErrBinaryFile", err)
	}
	if f.exists("nul.md") {
		t.Error("NUL content still created a file")
	}

	// The vault root and directories cannot be created as files.
	if _, err := f.v.Create("", []byte("x"), CreateOptions{}); !errors.Is(err, ErrInvalidPath) {
		t.Errorf("Create(\"\") = %v, want ErrInvalidPath", err)
	}
	if _, err := f.v.Create(".", []byte("x"), CreateOptions{Overwrite: true}); !errors.Is(err, ErrInvalidPath) {
		t.Errorf("Create(\".\") = %v, want ErrInvalidPath", err)
	}
	if _, err := f.v.Create("dir/file.md", []byte("x"), CreateOptions{CreateParents: true}); err != nil {
		t.Fatalf("prepare dir: %v", err)
	}
	if _, err := f.v.Create("dir", []byte("x"), CreateOptions{Overwrite: true}); !errors.Is(err, ErrIsDirectory) {
		t.Errorf("Create(existing dir) = %v, want ErrIsDirectory", err)
	}

	// Backslash paths are normalized and stay inside the vault.
	if _, err := f.v.Create(`windows\style\file.md`, []byte("ok"), CreateOptions{CreateParents: true}); err != nil {
		t.Fatalf("Create with backslashes: %v", err)
	}
	if got := f.read("windows/style/file.md"); got != "ok" {
		t.Errorf("backslash file content = %q", got)
	}
}

func TestUpdate(t *testing.T) {
	f := newFixture(t)
	f.write("note.md", "old content\n")

	res, err := f.v.Read("note.md", ReadOptions{})
	if err != nil {
		t.Fatal(err)
	}

	entry, err := f.v.Update("note.md", []byte("new content\n"), UpdateOptions{ExpectRevision: res.Revision})
	if err != nil {
		t.Fatalf("Update: %v", err)
	}
	if got := f.read("note.md"); got != "new content\n" {
		t.Errorf("content = %q", got)
	}
	if entry.Size != int64(len("new content\n")) {
		t.Errorf("entry size = %d", entry.Size)
	}

	// Update requires an existing file.
	if _, err := f.v.Update("missing.md", []byte("x"), UpdateOptions{}); !errors.Is(err, ErrNotFound) {
		t.Errorf("Update(missing) = %v, want ErrNotFound", err)
	}

	// Revision conflicts are detected and leave the file untouched.
	_, err = f.v.Update("note.md", []byte("stale write"), UpdateOptions{ExpectRevision: res.Revision})
	if !errors.Is(err, ErrConflict) {
		t.Errorf("Update with stale revision = %v, want ErrConflict", err)
	}
	if got := f.read("note.md"); got != "new content\n" {
		t.Errorf("conflicting update changed the file: %q", got)
	}

	// A wrong revision is rejected; a fresh revision succeeds.
	if _, err := f.v.Update("note.md", []byte("third"), UpdateOptions{ExpectRevision: "not-the-current-revision"}); !errors.Is(err, ErrConflict) {
		t.Errorf("Update with wrong revision = %v, want ErrConflict", err)
	}
	current, err := f.v.Read("note.md", ReadOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.v.Update("note.md", []byte("third"), UpdateOptions{ExpectRevision: current.Revision}); err != nil {
		t.Errorf("Update with current revision: %v", err)
	}

	// Directories are not updated.
	f.write("dir/file.md", "x")
	if _, err := f.v.Update("dir", []byte("x"), UpdateOptions{}); !errors.Is(err, ErrIsDirectory) {
		t.Errorf("Update(directory) = %v, want ErrIsDirectory", err)
	}
}

func TestUpdateRejectsBinaryAndCleansUp(t *testing.T) {
	f := newFixture(t)
	f.write("image.png", "\x89PNG\x00\x01")
	f.write("note.md", "initial")

	if _, err := f.v.Update("image.png", []byte("text"), UpdateOptions{}); !errors.Is(err, ErrBinaryFile) {
		t.Errorf("Update(binary) = %v, want ErrBinaryFile", err)
	}
	if got := f.read("image.png"); got != "\x89PNG\x00\x01" {
		t.Errorf("binary file was modified: %q", got)
	}
	if _, err := f.v.Update("note.md", []byte("ok"), UpdateOptions{}); err != nil {
		t.Fatalf("Update: %v", err)
	}

	entries, err := f.v.List("")
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name, ".obsidian-mcp-") {
			t.Errorf("temporary file left behind: %s", e.Path)
		}
	}
}

func TestReadOnlyFileIsNotModified(t *testing.T) {
	f := newFixture(t)
	f.write("note.md", "original")
	path := f.abs("note.md")
	if err := os.Chmod(path, 0o444); err != nil {
		t.Fatalf("chmod: %v", err)
	}
	t.Cleanup(func() { os.Chmod(path, 0o644) })

	if _, err := f.v.Update("note.md", []byte("changed"), UpdateOptions{}); !errors.Is(err, fs.ErrPermission) {
		t.Errorf("Update(read-only) = %v, want a permission error", err)
	}
	if _, err := f.v.Append("note.md", []byte("changed"), AppendOptions{}); !errors.Is(err, fs.ErrPermission) {
		t.Errorf("Append(read-only) = %v, want a permission error", err)
	}
	if _, err := f.v.Create("note.md", []byte("changed"), CreateOptions{Overwrite: true}); !errors.Is(err, fs.ErrPermission) {
		t.Errorf("Create(overwrite read-only) = %v, want a permission error", err)
	}
	if got := f.read("note.md"); got != "original" {
		t.Errorf("read-only file was modified: %q", got)
	}
}

func TestAppend(t *testing.T) {
	f := newFixture(t)
	f.write("log.md", "line 1\n")

	entry, err := f.v.Append("log.md", []byte("line 2\n"), AppendOptions{})
	if err != nil {
		t.Fatalf("Append: %v", err)
	}
	if got := f.read("log.md"); got != "line 1\nline 2\n" {
		t.Errorf("content = %q", got)
	}
	if entry.Size != int64(len("line 1\nline 2\n")) {
		t.Errorf("entry size = %d", entry.Size)
	}

	// Without EnsureNewline the appended text is added byte for byte.
	if _, err := f.v.Append("log.md", []byte("line 3"), AppendOptions{}); err != nil {
		t.Fatalf("Append: %v", err)
	}
	if got := f.read("log.md"); got != "line 1\nline 2\nline 3" {
		t.Errorf("content = %q", got)
	}

	// EnsureNewline inserts exactly one newline if the file does not end with one.
	if _, err := f.v.Append("log.md", []byte("line 4"), AppendOptions{EnsureNewline: true}); err != nil {
		t.Fatalf("Append: %v", err)
	}
	if got := f.read("log.md"); got != "line 1\nline 2\nline 3\nline 4" {
		t.Errorf("content = %q", got)
	}

	// No extra newline if the file already ends with one.
	if _, err := f.v.Append("log.md", []byte("line 5\n"), AppendOptions{EnsureNewline: true}); err != nil {
		t.Fatalf("Append: %v", err)
	}
	if got := f.read("log.md"); got != "line 1\nline 2\nline 3\nline 4\nline 5\n" {
		t.Errorf("content = %q", got)
	}

	// Existing CRLF line endings are preserved.
	f.write("crlf.md", "a\r\n")
	if _, err := f.v.Append("crlf.md", []byte("b\r\n"), AppendOptions{EnsureNewline: true}); err != nil {
		t.Fatalf("Append CRLF: %v", err)
	}
	if got := f.read("crlf.md"); got != "a\r\nb\r\n" {
		t.Errorf("CRLF content = %q", got)
	}

	// Empty files get no leading newline.
	f.write("empty.md", "")
	if _, err := f.v.Append("empty.md", []byte("first"), AppendOptions{EnsureNewline: true}); err != nil {
		t.Fatalf("Append to empty file: %v", err)
	}
	if got := f.read("empty.md"); got != "first" {
		t.Errorf("empty file content = %q", got)
	}
}

func TestAppendErrorsAndRevision(t *testing.T) {
	f := newFixture(t)
	f.write("note.md", "base")
	f.write("dir/child.md", "child")

	res, err := f.v.Read("note.md", ReadOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.v.Append("note.md", []byte("+1"), AppendOptions{ExpectRevision: res.Revision}); err != nil {
		t.Fatalf("Append with revision: %v", err)
	}
	// The old revision is stale now.
	if _, err := f.v.Append("note.md", []byte("+2"), AppendOptions{ExpectRevision: res.Revision}); !errors.Is(err, ErrConflict) {
		t.Errorf("Append with stale revision = %v, want ErrConflict", err)
	}
	if got := f.read("note.md"); got != "base+1" {
		t.Errorf("content = %q", got)
	}

	if _, err := f.v.Append("missing.md", []byte("x"), AppendOptions{}); !errors.Is(err, ErrNotFound) {
		t.Errorf("Append(missing) = %v, want ErrNotFound", err)
	}
	if _, err := f.v.Append("dir", []byte("x"), AppendOptions{}); !errors.Is(err, ErrIsDirectory) {
		t.Errorf("Append(directory) = %v, want ErrIsDirectory", err)
	}
	if _, err := f.v.Append("note.md", []byte{0xff}, AppendOptions{}); !errors.Is(err, ErrNotText) {
		t.Errorf("Append(invalid UTF-8) = %v, want ErrNotText", err)
	}

	f.write("image.png", "text\x00binary")
	if _, err := f.v.Append("image.png", []byte("x"), AppendOptions{}); !errors.Is(err, ErrBinaryFile) {
		t.Errorf("Append(binary) = %v, want ErrBinaryFile", err)
	}
	if got := f.read("image.png"); got != "text\x00binary" {
		t.Errorf("binary file was modified: %q", got)
	}
}

func TestMove(t *testing.T) {
	f := newFixture(t)
	f.write("a.md", "A")
	f.write("b.md", "B")
	f.write("dir/child.md", "C")
	f.write("other/x.md", "X")

	entry, err := f.v.Move("a.md", "renamed.md", MoveOptions{})
	if err != nil {
		t.Fatalf("Move: %v", err)
	}
	if entry.Path != "renamed.md" || entry.Name != "renamed.md" {
		t.Errorf("unexpected entry: %+v", entry)
	}
	if f.exists("a.md") || f.read("renamed.md") != "A" {
		t.Error("file was not moved correctly")
	}

	// Moving into another directory.
	if _, err := f.v.Move("renamed.md", "other/moved.md", MoveOptions{}); err != nil {
		t.Fatalf("Move into directory: %v", err)
	}
	if f.exists("renamed.md") || f.read("other/moved.md") != "A" {
		t.Error("file was not moved into the directory")
	}

	// Existing destinations are protected by default.
	_, err = f.v.Move("other/moved.md", "b.md", MoveOptions{})
	if !errors.Is(err, ErrAlreadyExists) {
		t.Errorf("Move onto existing = %v, want ErrAlreadyExists", err)
	}
	if f.read("b.md") != "B" || f.read("other/moved.md") != "A" {
		t.Error("conflicting move changed files")
	}

	// Explicit overwrite replaces the destination.
	if _, err := f.v.Move("other/moved.md", "b.md", MoveOptions{Overwrite: true}); err != nil {
		t.Fatalf("Move overwrite: %v", err)
	}
	if f.read("b.md") != "A" || f.exists("other/moved.md") {
		t.Error("overwriting move failed")
	}

	// Directories can be moved, but not into themselves.
	if _, err := f.v.Move("dir", "dir-renamed", MoveOptions{}); err != nil {
		t.Fatalf("Move directory: %v", err)
	}
	if f.read("dir-renamed/child.md") != "C" {
		t.Error("directory content lost after move")
	}
	for _, target := range []string{"dir-renamed/sub", "dir-renamed/sub/deep", "dir-renamed"} {
		if _, err := f.v.Move("dir-renamed", target, MoveOptions{}); !errors.Is(err, ErrInvalidPath) {
			t.Errorf("Move(dir, %q) = %v, want ErrInvalidPath", target, err)
		}
	}
	if f.read("dir-renamed/child.md") != "C" {
		t.Error("directory was damaged by a rejected move")
	}

	// Moving onto an existing directory is rejected even with Overwrite.
	f.write("file.md", "F")
	if _, err := f.v.Move("file.md", "dir-renamed", MoveOptions{Overwrite: true}); !errors.Is(err, ErrIsDirectory) {
		t.Errorf("Move onto directory = %v, want ErrIsDirectory", err)
	}

	// Error cases.
	if _, err := f.v.Move("missing.md", "x.md", MoveOptions{}); !errors.Is(err, ErrNotFound) {
		t.Errorf("Move(missing source) = %v, want ErrNotFound", err)
	}
	if _, err := f.v.Move("file.md", "no-such-dir/x.md", MoveOptions{}); !errors.Is(err, ErrNotFound) {
		t.Errorf("Move to missing directory = %v, want ErrNotFound", err)
	}
	if _, err := f.v.Move("file.md", "file.md", MoveOptions{}); !errors.Is(err, ErrInvalidPath) {
		t.Errorf("Move onto itself = %v, want ErrInvalidPath", err)
	}
	if _, err := f.v.Move("", "x", MoveOptions{}); !errors.Is(err, ErrInvalidPath) {
		t.Errorf("Move(vault root) = %v, want ErrInvalidPath", err)
	}
	if _, err := f.v.Move("file.md", "", MoveOptions{}); !errors.Is(err, ErrInvalidPath) {
		t.Errorf("Move onto vault root = %v, want ErrInvalidPath", err)
	}
	if _, err := f.v.Move("file.md", "../outside.md", MoveOptions{}); !errors.Is(err, ErrOutsideVault) {
		t.Errorf("Move outside = %v, want ErrOutsideVault", err)
	}
	if !f.exists("file.md") {
		t.Error("rejected move removed the source")
	}
}

func TestDelete(t *testing.T) {
	f := newFixture(t)
	f.write("a.md", "A")
	f.write("dir/child.md", "C")
	f.write("dir/sub/deep.md", "D")

	if err := f.v.Delete("a.md", DeleteOptions{}); err != nil {
		t.Fatalf("Delete(file): %v", err)
	}
	if f.exists("a.md") {
		t.Error("file still exists")
	}

	if err := f.v.Delete("dir", DeleteOptions{}); !errors.Is(err, ErrIsDirectory) {
		t.Errorf("Delete(directory) = %v, want ErrIsDirectory", err)
	}
	if !f.exists("dir/child.md") {
		t.Error("non-recursive Delete removed directory content")
	}

	if err := f.v.Delete("dir", DeleteOptions{Recursive: true}); err != nil {
		t.Fatalf("Delete(recursive): %v", err)
	}
	if f.exists("dir") {
		t.Error("directory still exists")
	}

	if err := f.v.Delete("missing.md", DeleteOptions{}); !errors.Is(err, ErrNotFound) {
		t.Errorf("Delete(missing) = %v, want ErrNotFound", err)
	}
	for _, root := range []string{"", ".", "./"} {
		if err := f.v.Delete(root, DeleteOptions{Recursive: true}); !errors.Is(err, ErrInvalidPath) {
			t.Errorf("Delete(%q) = %v, want ErrInvalidPath", root, err)
		}
	}
	if _, err := os.Stat(f.root); err != nil {
		t.Fatalf("vault root was deleted: %v", err)
	}
	if err := f.v.Delete("../outside", DeleteOptions{Recursive: true}); !errors.Is(err, ErrOutsideVault) {
		t.Errorf("Delete(outside) = %v, want ErrOutsideVault", err)
	}
}

func TestExists(t *testing.T) {
	f := newFixture(t)
	f.write("note.md", "x")
	f.write("dir/child.md", "y")

	tests := []struct {
		rel  string
		want bool
	}{
		{"", true},
		{".", true},
		{"note.md", true},
		{"dir", true},
		{"dir/child.md", true},
		{"missing.md", false},
		{"missing/child.md", false},
	}
	for _, tc := range tests {
		got, err := f.v.Exists(tc.rel)
		if err != nil {
			t.Errorf("Exists(%q) returned error: %v", tc.rel, err)
			continue
		}
		if got != tc.want {
			t.Errorf("Exists(%q) = %v, want %v", tc.rel, got, tc.want)
		}
	}

	if _, err := f.v.Exists("../outside.md"); !errors.Is(err, ErrOutsideVault) {
		t.Errorf("Exists(../outside.md) = %v, want ErrOutsideVault", err)
	}
	if _, err := f.v.Exists("bad:name.md"); !errors.Is(err, ErrInvalidPath) {
		t.Errorf("Exists(bad:name.md) = %v, want ErrInvalidPath", err)
	}
}

func TestCreateInUnwritableDirectory(t *testing.T) {
	skipDirPermissions(t)

	f := newFixture(t)
	dir := f.abs("readonly")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(dir, 0o755) })

	if _, err := f.v.Create("readonly/new.md", []byte("x"), CreateOptions{}); err == nil {
		t.Error("Create succeeded in an unwritable directory")
	}
	if f.exists("readonly/new.md") {
		t.Error("file was created despite the error")
	}
}

func TestConcurrentAppendsDoNotLoseData(t *testing.T) {
	f := newFixture(t)
	f.write("log.md", "")

	const n = 25
	var wg sync.WaitGroup
	errs := make(chan error, n)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			_, err := f.v.Append("log.md", []byte(fmt.Sprintf("line-%02d", i)), AppendOptions{EnsureNewline: true})
			if err != nil {
				errs <- err
			}
		}(i)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Errorf("concurrent Append: %v", err)
	}

	content := f.read("log.md")
	lines := strings.Split(content, "\n")
	if len(lines) != n {
		t.Fatalf("expected %d lines, got %d:\n%s", n, len(lines), content)
	}
	seen := make(map[string]int)
	for _, line := range lines {
		seen[line]++
	}
	for i := 0; i < n; i++ {
		key := fmt.Sprintf("line-%02d", i)
		if seen[key] != 1 {
			t.Errorf("line %q appears %d times", key, seen[key])
		}
	}
}

func TestExternalModificationCausesConflict(t *testing.T) {
	f := newFixture(t)
	f.write("note.md", "version 1")

	res, err := f.v.Read("note.md", ReadOptions{})
	if err != nil {
		t.Fatal(err)
	}

	// Simulate another process changing the file directly on disk.
	if err := os.WriteFile(f.abs("note.md"), []byte("version 2"), 0o644); err != nil {
		t.Fatal(err)
	}

	if _, err := f.v.Update("note.md", []byte("version 1b"), UpdateOptions{ExpectRevision: res.Revision}); !errors.Is(err, ErrConflict) {
		t.Errorf("Update after external change = %v, want ErrConflict", err)
	}
	if got := f.read("note.md"); got != "version 2" {
		t.Errorf("external content was overwritten: %q", got)
	}

	// Working on the fresh revision succeeds.
	fresh, err := f.v.Read("note.md", ReadOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.v.Update("note.md", []byte("version 3"), UpdateOptions{ExpectRevision: fresh.Revision}); err != nil {
		t.Errorf("Update with fresh revision: %v", err)
	}
	if got := f.read("note.md"); got != "version 3" {
		t.Errorf("content = %q", got)
	}
}

type revisionWriteCase struct {
	name string
	run  func(f *fixture, rev string, afterTempWrite func() error) (Entry, error)
	want string
}

func revisionWriteCases() []revisionWriteCase {
	return []revisionWriteCase{
		{
			name: "update",
			run: func(f *fixture, rev string, afterTempWrite func() error) (Entry, error) {
				return f.v.update("note.md", []byte("version 1b"), UpdateOptions{ExpectRevision: rev}, afterTempWrite)
			},
			want: "version 1b",
		},
		{
			name: "append",
			run: func(f *fixture, rev string, afterTempWrite func() error) (Entry, error) {
				return f.v.appendContent("note.md", []byte("+1"), AppendOptions{ExpectRevision: rev}, afterTempWrite)
			},
			want: "version 1+1",
		},
	}
}

func assertNoTemporaryFiles(t *testing.T, f *fixture) {
	t.Helper()
	err := filepath.WalkDir(f.root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if strings.HasPrefix(d.Name(), ".obsidian-mcp-") && strings.HasSuffix(d.Name(), ".tmp") {
			t.Errorf("temporary file left behind: %s", path)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk vault: %v", err)
	}
}

func TestExpectRevisionAcceptsCurrentRevision(t *testing.T) {
	for _, op := range revisionWriteCases() {
		t.Run(op.name, func(t *testing.T) {
			f := newFixture(t)
			f.write("note.md", "version 1")
			res, err := f.v.Read("note.md", ReadOptions{})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := op.run(f, res.Revision, nil); err != nil {
				t.Fatalf("%s with current revision: %v", op.name, err)
			}
			if got := f.read("note.md"); got != op.want {
				t.Errorf("content = %q, want %q", got, op.want)
			}
			assertNoTemporaryFiles(t, f)
		})
	}
}

func TestExpectRevisionDetectsExternalChangeBeforeFirstCheck(t *testing.T) {
	for _, op := range revisionWriteCases() {
		t.Run(op.name, func(t *testing.T) {
			f := newFixture(t)
			f.write("note.md", "version 1")
			res, err := f.v.Read("note.md", ReadOptions{})
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(f.abs("note.md"), []byte("version 2"), 0o644); err != nil {
				t.Fatal(err)
			}
			if _, err := op.run(f, res.Revision, nil); !errors.Is(err, ErrConflict) {
				t.Errorf("%s after external change = %v, want ErrConflict", op.name, err)
			}
			if got := f.read("note.md"); got != "version 2" {
				t.Errorf("external content was overwritten: %q", got)
			}
			assertNoTemporaryFiles(t, f)
		})
	}
}

func TestExpectRevisionRechecksBeforeRename(t *testing.T) {
	for _, op := range revisionWriteCases() {
		t.Run(op.name, func(t *testing.T) {
			f := newFixture(t)
			f.write("note.md", "version 1")
			res, err := f.v.Read("note.md", ReadOptions{})
			if err != nil {
				t.Fatal(err)
			}
			called := false
			_, err = op.run(f, res.Revision, func() error {
				called = true
				return os.WriteFile(f.abs("note.md"), []byte("version 2"), 0o644)
			})
			if !called {
				t.Fatal("external modification point was not reached")
			}
			if !errors.Is(err, ErrConflict) {
				t.Errorf("%s after external change between checks = %v, want ErrConflict", op.name, err)
			}
			if got := f.read("note.md"); got != "version 2" {
				t.Errorf("external content was overwritten: %q", got)
			}
			assertNoTemporaryFiles(t, f)
		})
	}
}

func TestExpectRevisionAbortsOnExternalDeletion(t *testing.T) {
	for _, op := range revisionWriteCases() {
		t.Run(op.name, func(t *testing.T) {
			f := newFixture(t)
			f.write("note.md", "version 1")
			res, err := f.v.Read("note.md", ReadOptions{})
			if err != nil {
				t.Fatal(err)
			}
			_, err = op.run(f, res.Revision, func() error {
				return os.Remove(f.abs("note.md"))
			})
			if !errors.Is(err, ErrNotFound) {
				t.Errorf("%s after external deletion = %v, want ErrNotFound", op.name, err)
			}
			if f.exists("note.md") {
				t.Errorf("deleted file was recreated: %q", f.read("note.md"))
			}
			assertNoTemporaryFiles(t, f)
		})
	}
}

func TestExpectRevisionAbortsOnExternalReplacement(t *testing.T) {
	for _, op := range revisionWriteCases() {
		t.Run(op.name, func(t *testing.T) {
			f := newFixture(t)
			f.write("note.md", "version 1")
			res, err := f.v.Read("note.md", ReadOptions{})
			if err != nil {
				t.Fatal(err)
			}
			_, err = op.run(f, res.Revision, func() error {
				if err := os.Remove(f.abs("note.md")); err != nil {
					return err
				}
				return os.Mkdir(f.abs("note.md"), 0o755)
			})
			if err == nil {
				t.Errorf("%s over externally replaced path succeeded", op.name)
			}
			info, statErr := os.Stat(f.abs("note.md"))
			if statErr != nil {
				t.Fatalf("replaced path disappeared: %v", statErr)
			}
			if !info.IsDir() {
				t.Errorf("replaced directory was overwritten by a regular file")
			}
			assertNoTemporaryFiles(t, f)
		})
	}
}

func TestWritesWithoutExpectRevisionKeepBehavior(t *testing.T) {
	for _, op := range revisionWriteCases() {
		t.Run(op.name, func(t *testing.T) {
			f := newFixture(t)
			f.write("note.md", "version 1")
			called := false
			_, err := op.run(f, "", func() error {
				called = true
				return os.WriteFile(f.abs("note.md"), []byte("version 2"), 0o644)
			})
			if !called {
				t.Fatal("external modification point was not reached")
			}
			if err != nil {
				t.Fatalf("%s without ExpectRevision: %v", op.name, err)
			}
			if got := f.read("note.md"); got != op.want {
				t.Errorf("content = %q, want previous overwrite behavior %q", got, op.want)
			}
			assertNoTemporaryFiles(t, f)
		})
	}
}

func TestListAndTreeShowAttachments(t *testing.T) {
	f := newFixture(t)
	f.write("attachments/diagram.pdf", "%PDF-1.7\x00binary")
	f.write("attachments/photo.jpg", "\xff\xd8\xff\xe0\x00")

	entries, err := f.v.List("attachments")
	if err != nil {
		t.Fatalf("List(attachments): %v", err)
	}
	if got, want := pathsOf(entries), []string{"attachments/diagram.pdf", "attachments/photo.jpg"}; !reflect.DeepEqual(got, want) {
		t.Errorf("List = %v, want %v", got, want)
	}
	for _, e := range entries {
		if e.Kind != KindFile || e.IsDir {
			t.Errorf("attachment %q should be listed as file: %+v", e.Path, e)
		}
	}
}
