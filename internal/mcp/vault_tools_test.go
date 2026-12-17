package mcp

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"obsidian-mcp/internal/filesystem"
)

func testRevision(content string) string {
	sum := sha256.Sum256([]byte(content))
	return hex.EncodeToString(sum[:])
}

func paths(entries []filesystem.Entry) []string {
	out := make([]string, 0, len(entries))
	for _, e := range entries {
		out = append(out, e.Path)
	}
	return out
}

func hasEntry(entries []filesystem.Entry, path string, kind filesystem.Kind, depth int) bool {
	for _, e := range entries {
		if e.Path == path && e.Kind == kind && e.Depth == depth {
			return true
		}
	}
	return false
}

func TestVaultList(t *testing.T) {
	f := newFixture(t)
	f.write("root.md", "# Root\n")
	f.write("notes/a.md", "A")
	f.write("notes/sub/b.md", "B")
	f.write(".obsidian/app.json", "{}")

	out := decodeStructured[listOutput](t, f.callOK("vault_list", map[string]any{}))
	if out.Path != "." {
		t.Errorf("root list path = %q, want %q", out.Path, ".")
	}
	if out.Count != 3 || len(out.Entries) != 3 {
		t.Fatalf("root entries = %d (count %d), want 3: %v", len(out.Entries), out.Count, paths(out.Entries))
	}
	wantRoot := []string{".obsidian", "notes", "root.md"}
	if got := paths(out.Entries); strings.Join(got, ",") != strings.Join(wantRoot, ",") {
		t.Errorf("root entries = %v, want %v", got, wantRoot)
	}
	if !hasEntry(out.Entries, "notes", filesystem.KindDirectory, 0) {
		t.Errorf("notes entry is not reported as a directory: %+v", out.Entries)
	}
	if !hasEntry(out.Entries, "root.md", filesystem.KindFile, 0) {
		t.Errorf("root.md entry is not reported as a file: %+v", out.Entries)
	}

	out = decodeStructured[listOutput](t, f.callOK("vault_list", map[string]any{"path": "notes"}))
	if out.Path != "notes" || out.Count != 2 {
		t.Errorf("notes list = path %q, count %d; want notes, 2", out.Path, out.Count)
	}
	wantNotes := []string{"notes/a.md", "notes/sub"}
	if got := paths(out.Entries); strings.Join(got, ",") != strings.Join(wantNotes, ",") {
		t.Errorf("notes entries = %v, want %v", got, wantNotes)
	}

	// A hidden directory is listed normally and can be listed explicitly.
	out = decodeStructured[listOutput](t, f.callOK("vault_list", map[string]any{"path": ".obsidian"}))
	if out.Count != 1 || out.Entries[0].Path != ".obsidian/app.json" {
		t.Errorf(".obsidian entries = %v, want [.obsidian/app.json]", paths(out.Entries))
	}

	f.callError("vault_list", map[string]any{"path": "missing"}, codeNotFound)
	f.callError("vault_list", map[string]any{"path": "root.md"}, codeNotDirectory)
	f.callError("vault_list", map[string]any{"path": "../outside"}, codeInvalidPath)
	f.callError("vault_list", map[string]any{"path": "C:/Windows"}, codeInvalidPath)
}

func TestVaultTree(t *testing.T) {
	f := newFixture(t)
	f.write("root.md", "root")
	f.write("notes/a.md", "a")
	f.write("notes/sub/b.md", "b")

	out := decodeStructured[treeOutput](t, f.callOK("vault_tree", map[string]any{}))
	if out.Path != "." || out.Count != 5 || len(out.Entries) != 5 {
		t.Fatalf("tree = path %q, count %d, entries %v; want ., 5 entries", out.Path, out.Count, paths(out.Entries))
	}
	checks := []struct {
		path  string
		kind  filesystem.Kind
		depth int
	}{
		{"notes", filesystem.KindDirectory, 1},
		{"notes/a.md", filesystem.KindFile, 2},
		{"notes/sub", filesystem.KindDirectory, 2},
		{"notes/sub/b.md", filesystem.KindFile, 3},
		{"root.md", filesystem.KindFile, 1},
	}
	for _, c := range checks {
		if !hasEntry(out.Entries, c.path, c.kind, c.depth) {
			t.Errorf("tree is missing %s (kind %s, depth %d); entries: %v", c.path, c.kind, c.depth, paths(out.Entries))
		}
	}

	out = decodeStructured[treeOutput](t, f.callOK("vault_tree", map[string]any{"max_depth": 1}))
	if out.Count != 2 {
		t.Errorf("tree max_depth=1 count = %d, want 2 (%v)", out.Count, paths(out.Entries))
	}
	if got := paths(out.Entries); strings.Join(got, ",") != "notes,root.md" {
		t.Errorf("tree max_depth=1 entries = %v, want [notes root.md]", got)
	}

	out = decodeStructured[treeOutput](t, f.callOK("vault_tree", map[string]any{"path": "notes"}))
	if out.Path != "notes" || out.Count != 3 {
		t.Errorf("tree notes = path %q, count %d; want notes, 3", out.Path, out.Count)
	}
	if !hasEntry(out.Entries, "notes/sub/b.md", filesystem.KindFile, 2) {
		t.Errorf("tree notes is missing notes/sub/b.md at depth 2: %v", paths(out.Entries))
	}

	f.callError("vault_tree", map[string]any{"max_entries": 2}, codeTooManyEntries)
	f.callError("vault_tree", map[string]any{"max_depth": -1}, codeInvalidInput)
	f.callError("vault_tree", map[string]any{"max_entries": -1}, codeInvalidInput)
	f.callError("vault_tree", map[string]any{"path": "missing"}, codeNotFound)
	f.callError("vault_tree", map[string]any{"path": "root.md"}, codeNotDirectory)
	f.callError("vault_tree", map[string]any{"path": "../outside"}, codeInvalidPath)
}

func TestVaultRead(t *testing.T) {
	f := newFixture(t)
	const content = "# Überschrift\n\nGrüße aus dem Vault.\n"
	f.write("notes/note.md", content)
	f.writeBytes("binary.md", []byte("abc\x00def"))
	f.writeBytes("invalid.md", []byte{0xff, 0xfe, 'x'})

	out := decodeStructured[readOutput](t, f.callOK("vault_read", map[string]any{"path": "notes/note.md"}))
	if out.Path != "notes/note.md" || out.Name != "note.md" {
		t.Errorf("read path/name = %q/%q", out.Path, out.Name)
	}
	if out.Content != content {
		t.Errorf("content = %q, want %q", out.Content, content)
	}
	if want := testRevision(content); out.Revision != want {
		t.Errorf("revision = %q, want %q", out.Revision, want)
	}
	if want := int64(len(content)); out.Size != want {
		t.Errorf("size = %d, want %d", out.Size, want)
	}
	if out.Modified.IsZero() {
		t.Error("modified time is zero")
	}

	f.callError("vault_read", map[string]any{"path": "notes/note.md", "max_bytes": 4}, codeTooLarge)
	f.callError("vault_read", map[string]any{"path": "notes/note.md", "max_bytes": -1}, codeInvalidInput)
	f.callError("vault_read", map[string]any{"path": "missing.md"}, codeNotFound)
	f.callError("vault_read", map[string]any{"path": "notes"}, codeIsDirectory)
	f.callError("vault_read", map[string]any{"path": "binary.md"}, codeBinaryFile)
	f.callError("vault_read", map[string]any{"path": "invalid.md"}, codeNotText)
	f.callError("vault_read", map[string]any{"path": "../outside.md"}, codeInvalidPath)
	f.callError("vault_read", map[string]any{"path": "C:/Windows/win.ini"}, codeInvalidPath)
	f.callError("vault_read", map[string]any{"path": ""}, codeIsDirectory)
}

func TestVaultCreateAndOverwrite(t *testing.T) {
	f := newFixture(t)

	// Missing parent directories require create_parents.
	f.callError("vault_create", map[string]any{"path": "notes/new.md", "content": "first"}, codeNotFound)
	if f.exists("notes/new.md") {
		t.Fatal("file was created without create_parents")
	}

	res := f.callOK("vault_create", map[string]any{
		"path":           "notes/new.md",
		"content":        "# Neu\n",
		"create_parents": true,
	})
	out := decodeStructured[writeOutput](t, res)
	if out.Path != "notes/new.md" || out.Entry.Path != "notes/new.md" || out.Entry.Kind != filesystem.KindFile {
		t.Errorf("create output = %+v", out)
	}
	if out.Revision != testRevision("# Neu\n") {
		t.Errorf("create revision = %q, want %q", out.Revision, testRevision("# Neu\n"))
	}
	if got := f.readFile("notes/new.md"); got != "# Neu\n" {
		t.Errorf("file content after create = %q", got)
	}

	// Existing files are never overwritten without overwrite=true.
	f.callError("vault_create", map[string]any{"path": "notes/new.md", "content": "changed"}, codeAlreadyExists)
	if got := f.readFile("notes/new.md"); got != "# Neu\n" {
		t.Errorf("existing file was overwritten without overwrite: %q", got)
	}

	out = decodeStructured[writeOutput](t, f.callOK("vault_create", map[string]any{
		"path":      "notes/new.md",
		"content":   "changed\n",
		"overwrite": true,
	}))
	if out.Path != "notes/new.md" || out.Revision != testRevision("changed\n") {
		t.Errorf("overwrite output = %+v", out)
	}
	if got := f.readFile("notes/new.md"); got != "changed\n" {
		t.Errorf("file content after overwrite = %q", got)
	}

	// Empty content is a valid text file.
	out = decodeStructured[writeOutput](t, f.callOK("vault_create", map[string]any{"path": "empty.md", "content": ""}))
	if out.Revision != testRevision("") || f.readFile("empty.md") != "" {
		t.Errorf("empty file create output = %+v", out)
	}

	// Binary content and forbidden paths are rejected. (Invalid UTF-8 cannot
	// occur in MCP arguments because JSON text is always valid Unicode; the
	// vault API check is covered by the filesystem tests.)
	f.callError("vault_create", map[string]any{"path": "bin.md", "content": "a\x00b"}, codeBinaryFile)
	if f.exists("bin.md") {
		t.Error("rejected content was written to disk")
	}

	escaped := filepath.Join(filepath.Dir(f.root), "escape-vault-create.md")
	os.Remove(escaped)
	defer os.Remove(escaped)
	f.callError("vault_create", map[string]any{"path": "../escape-vault-create.md", "content": "x"}, codeInvalidPath)
	f.callError("vault_create", map[string]any{"path": escaped, "content": "x"}, codeInvalidPath)
	if _, err := os.Lstat(escaped); err == nil {
		t.Error("path traversal created a file outside the vault")
	}
	f.callError("vault_create", map[string]any{"path": "notes", "content": "x"}, codeIsDirectory)
}

func TestVaultUpdate(t *testing.T) {
	f := newFixture(t)
	f.write("notes/doc.md", "alt\n")
	before := decodeStructured[readOutput](t, f.callOK("vault_read", map[string]any{"path": "notes/doc.md"}))

	// Stale revision: conflict, content unchanged.
	f.callError("vault_update", map[string]any{
		"path":            "notes/doc.md",
		"content":         "stale\n",
		"expect_revision": strings.Repeat("0", 64),
	}, codeConflict)
	if got := f.readFile("notes/doc.md"); got != "alt\n" {
		t.Errorf("content after rejected update = %q", got)
	}

	// Matching revision: update succeeds, revision changes.
	out := decodeStructured[writeOutput](t, f.callOK("vault_update", map[string]any{
		"path":            "notes/doc.md",
		"content":         "neu\n",
		"expect_revision": before.Revision,
	}))
	if out.Path != "notes/doc.md" || out.Revision != testRevision("neu\n") {
		t.Errorf("update output = %+v", out)
	}
	if got := f.readFile("notes/doc.md"); got != "neu\n" {
		t.Errorf("content after update = %q", got)
	}
	if out.Revision == before.Revision {
		t.Error("revision did not change after update")
	}

	// Update without expect_revision replaces unconditionally.
	out = decodeStructured[writeOutput](t, f.callOK("vault_update", map[string]any{
		"path":    "notes/doc.md",
		"content": "",
	}))
	if out.Entry.Size != 0 || f.readFile("notes/doc.md") != "" {
		t.Errorf("update to empty content failed: %+v", out)
	}

	f.callError("vault_update", map[string]any{"path": "missing.md", "content": "x"}, codeNotFound)
	f.callError("vault_update", map[string]any{"path": "notes", "content": "x"}, codeIsDirectory)
	f.callError("vault_update", map[string]any{"path": "../escape.md", "content": "x"}, codeInvalidPath)
	f.callError("vault_update", map[string]any{"path": "notes/doc.md", "content": "\x00"}, codeBinaryFile)
}

func TestVaultAppend(t *testing.T) {
	f := newFixture(t)
	f.write("notes/no-newline.md", "Zeile 1")
	f.write("notes/with-newline.md", "Zeile 1\n")

	// Default ensure_newline=true inserts exactly one newline.
	out := decodeStructured[writeOutput](t, f.callOK("vault_append", map[string]any{
		"path":    "notes/no-newline.md",
		"content": "Zeile 2",
	}))
	if out.Path != "notes/no-newline.md" || out.Revision != "" {
		t.Errorf("append output = %+v", out)
	}
	if got, want := f.readFile("notes/no-newline.md"), "Zeile 1\nZeile 2"; got != want {
		t.Errorf("content after append = %q, want %q", got, want)
	}

	// ensure_newline=false appends byte for byte.
	f.callOK("vault_append", map[string]any{
		"path":           "notes/no-newline.md",
		"content":        "!",
		"ensure_newline": false,
	})
	if got, want := f.readFile("notes/no-newline.md"), "Zeile 1\nZeile 2!"; got != want {
		t.Errorf("content after raw append = %q, want %q", got, want)
	}

	// No extra newline when the file already ends with one.
	f.callOK("vault_append", map[string]any{
		"path":    "notes/with-newline.md",
		"content": "Zeile 2",
	})
	if got, want := f.readFile("notes/with-newline.md"), "Zeile 1\nZeile 2"; got != want {
		t.Errorf("content after append to newline file = %q, want %q", got, want)
	}

	// Optimistic concurrency via expect_revision.
	f.callError("vault_append", map[string]any{
		"path":            "notes/no-newline.md",
		"content":         "x",
		"expect_revision": "deadbeef",
	}, codeConflict)
	if got := f.readFile("notes/no-newline.md"); got != "Zeile 1\nZeile 2!" {
		t.Errorf("content after conflict = %q", got)
	}
	before := decodeStructured[readOutput](t, f.callOK("vault_read", map[string]any{"path": "notes/no-newline.md"}))
	f.callOK("vault_append", map[string]any{
		"path":            "notes/no-newline.md",
		"content":         " Ende",
		"ensure_newline":  false,
		"expect_revision": before.Revision,
	})
	if got, want := f.readFile("notes/no-newline.md"), "Zeile 1\nZeile 2! Ende"; got != want {
		t.Errorf("content after append with revision = %q, want %q", got, want)
	}

	f.callError("vault_append", map[string]any{"path": "missing.md", "content": "x"}, codeNotFound)
	f.callError("vault_append", map[string]any{"path": "notes", "content": "x"}, codeIsDirectory)
	f.callError("vault_append", map[string]any{"path": "../escape.md", "content": "x"}, codeInvalidPath)
}

func TestVaultMove(t *testing.T) {
	f := newFixture(t)
	f.write("notes/a.md", "A")
	f.write("notes/sub/b.md", "B")
	f.write("archive/keep.md", "K")

	out := decodeStructured[writeOutput](t, f.callOK("vault_move", map[string]any{
		"from": "notes/a.md",
		"to":   "archive/a.md",
	}))
	if out.Path != "archive/a.md" || out.Entry.Path != "archive/a.md" {
		t.Errorf("move output = %+v", out)
	}
	if f.exists("notes/a.md") || !f.exists("archive/a.md") || f.readFile("archive/a.md") != "A" {
		t.Error("file was not moved correctly")
	}

	// Existing destinations require overwrite and are only replaced when they are files.
	f.callError("vault_move", map[string]any{"from": "notes/sub/b.md", "to": "archive/a.md"}, codeAlreadyExists)
	if f.readFile("archive/a.md") != "A" {
		t.Error("existing destination was overwritten without overwrite=true")
	}
	f.callError("vault_move", map[string]any{"from": "notes/sub/b.md", "to": "archive", "overwrite": true}, codeIsDirectory)
	f.callOK("vault_move", map[string]any{"from": "notes/sub/b.md", "to": "archive/a.md", "overwrite": true})
	if f.readFile("archive/a.md") != "B" || f.exists("notes/sub/b.md") {
		t.Error("overwrite move did not replace the destination")
	}

	// Missing paths and forbidden targets.
	f.callError("vault_move", map[string]any{"from": "missing.md", "to": "archive/x.md"}, codeNotFound)
	f.callError("vault_move", map[string]any{"from": "archive/a.md", "to": "missing-dir/x.md"}, codeNotFound)
	f.callError("vault_move", map[string]any{"from": "", "to": "x.md"}, codeInvalidPath)
	f.callError("vault_move", map[string]any{"from": "archive/a.md", "to": "../escape.md"}, codeInvalidPath)
	f.callError("vault_move", map[string]any{"from": "../outside.md", "to": "x.md"}, codeInvalidPath)

	// Directories can be moved, but not into themselves.
	out = decodeStructured[writeOutput](t, f.callOK("vault_move", map[string]any{
		"from": "notes",
		"to":   "archive/notes",
	}))
	if out.Path != "archive/notes" || out.Entry.Kind != filesystem.KindDirectory {
		t.Errorf("directory move output = %+v", out)
	}
	if f.exists("notes") || !f.exists("archive/notes/sub") {
		t.Error("directory was not moved correctly")
	}
	f.callError("vault_move", map[string]any{"from": "archive/notes", "to": "archive/notes/sub/inside"}, codeInvalidPath)
}

func TestVaultDelete(t *testing.T) {
	f := newFixture(t)
	f.write("a.md", "A")
	f.write("dir/b.md", "B")
	f.write("dir/sub/c.md", "C")

	// Deleting a directory requires explicit recursion.
	f.callError("vault_delete", map[string]any{"path": "dir"}, codeIsDirectory)
	if !f.exists("dir/sub/c.md") {
		t.Fatal("directory was removed without recursive=true")
	}

	out := decodeStructured[deleteOutput](t, f.callOK("vault_delete", map[string]any{"path": "dir", "recursive": true}))
	if out.Path != "dir" || !out.Deleted {
		t.Errorf("delete output = %+v", out)
	}
	if f.exists("dir") {
		t.Error("directory still exists after recursive delete")
	}

	out = decodeStructured[deleteOutput](t, f.callOK("vault_delete", map[string]any{"path": "a.md"}))
	if out.Path != "a.md" || !out.Deleted || f.exists("a.md") {
		t.Errorf("file delete failed: %+v", out)
	}
	f.callError("vault_delete", map[string]any{"path": "a.md"}, codeNotFound)
	f.callError("vault_delete", map[string]any{"path": ""}, codeInvalidPath)
	f.callError("vault_delete", map[string]any{"path": "../escape.md"}, codeInvalidPath)
}

func TestVaultSymlinkProtection(t *testing.T) {
	f := newFixture(t)
	outsideDir := t.TempDir()
	outsideFile := filepath.Join(outsideDir, "secret.md")
	if err := os.WriteFile(outsideFile, []byte("secret"), 0o644); err != nil {
		t.Fatalf("write outside file: %v", err)
	}
	f.symlink(outsideFile, "external-link.md")

	// Reading and writing through a symlink that leaves the vault is refused.
	msg := f.callError("vault_read", map[string]any{"path": "external-link.md"}, codeInvalidPath)
	if strings.Contains(msg, outsideDir) || strings.Contains(msg, "secret") {
		t.Errorf("error message leaks external path or content: %q", msg)
	}
	f.callError("vault_update", map[string]any{"path": "external-link.md", "content": "changed"}, codeInvalidPath)
	f.callError("vault_append", map[string]any{"path": "external-link.md", "content": "changed"}, codeInvalidPath)
	f.callError("vault_create", map[string]any{"path": "external-link.md", "content": "changed"}, codeInvalidPath)
	f.callError("vault_list", map[string]any{"path": "external-link.md"}, codeInvalidPath)

	// Moving or deleting the symlink only affects the link itself, never the
	// external target.
	f.callOK("vault_move", map[string]any{"from": "external-link.md", "to": "moved-link.md"})
	if f.exists("external-link.md") || !f.exists("moved-link.md") {
		t.Error("symlink was not moved inside the vault")
	}
	f.callError("vault_read", map[string]any{"path": "moved-link.md"}, codeInvalidPath)
	if data, err := os.ReadFile(outsideFile); err != nil || string(data) != "secret" {
		t.Fatalf("file outside the vault was modified: %q, %v", data, err)
	}
	f.callOK("vault_delete", map[string]any{"path": "moved-link.md"})
	if f.exists("moved-link.md") {
		t.Error("symlink still exists after delete")
	}
	if data, err := os.ReadFile(outsideFile); err != nil || string(data) != "secret" {
		t.Fatalf("deleting the symlink touched its target: %q, %v", data, err)
	}

	// A symlinked directory to the outside is refused as well.
	f.symlink(outsideDir, "external-dir")
	f.callError("vault_list", map[string]any{"path": "external-dir"}, codeInvalidPath)
	f.callError("vault_tree", map[string]any{"path": "external-dir"}, codeInvalidPath)
	f.callError("vault_search", map[string]any{"query": "secret", "folder": "external-dir"}, codeInvalidPath)
}
