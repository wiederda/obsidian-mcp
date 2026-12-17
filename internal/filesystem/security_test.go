package filesystem

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestTraversalRejectedForAllOperations(t *testing.T) {
	f := newFixture(t)
	f.write("inside.md", "inside")

	outsideDir := t.TempDir()
	outsideFile := filepath.Join(outsideDir, "outside.md")
	if err := os.WriteFile(outsideFile, []byte("outside"), 0o644); err != nil {
		t.Fatal(err)
	}

	outsideSlash := filepath.ToSlash(outsideFile)
	attempts := []string{
		"../outside.md",
		"..\\outside.md",
		"notes/../../outside.md",
		"notes\\..\\..\\outside.md",
		"..",
		outsideFile,
		outsideSlash,
		"C:/Windows/win.ini",
		"C:\\Windows\\win.ini",
		"C:outside.md",
		"\\\\server\\share\\outside.md",
		"//server/share/outside.md",
		"\\outside.md",
	}

	for _, attempt := range attempts {
		if _, err := f.v.Read(attempt, ReadOptions{}); !errors.Is(err, ErrOutsideVault) {
			t.Errorf("Read(%q) = %v, want ErrOutsideVault", attempt, err)
		}
		if _, err := f.v.List(attempt); !errors.Is(err, ErrOutsideVault) {
			t.Errorf("List(%q) = %v, want ErrOutsideVault", attempt, err)
		}
		if _, err := f.v.Tree(attempt, TreeOptions{}); !errors.Is(err, ErrOutsideVault) {
			t.Errorf("Tree(%q) = %v, want ErrOutsideVault", attempt, err)
		}
		if _, err := f.v.Create(attempt, []byte("x"), CreateOptions{Overwrite: true, CreateParents: true}); !errors.Is(err, ErrOutsideVault) {
			t.Errorf("Create(%q) = %v, want ErrOutsideVault", attempt, err)
		}
		if _, err := f.v.Update(attempt, []byte("x"), UpdateOptions{}); !errors.Is(err, ErrOutsideVault) {
			t.Errorf("Update(%q) = %v, want ErrOutsideVault", attempt, err)
		}
		if _, err := f.v.Append(attempt, []byte("x"), AppendOptions{}); !errors.Is(err, ErrOutsideVault) {
			t.Errorf("Append(%q) = %v, want ErrOutsideVault", attempt, err)
		}
		if _, err := f.v.Move(attempt, "moved.md", MoveOptions{}); !errors.Is(err, ErrOutsideVault) {
			t.Errorf("Move(%q, ...) = %v, want ErrOutsideVault", attempt, err)
		}
		if _, err := f.v.Move("inside.md", attempt, MoveOptions{Overwrite: true}); !errors.Is(err, ErrOutsideVault) {
			t.Errorf("Move(..., %q) = %v, want ErrOutsideVault", attempt, err)
		}
		if err := f.v.Delete(attempt, DeleteOptions{Recursive: true}); !errors.Is(err, ErrOutsideVault) {
			t.Errorf("Delete(%q) = %v, want ErrOutsideVault", attempt, err)
		}
		if _, err := f.v.Exists(attempt); !errors.Is(err, ErrOutsideVault) {
			t.Errorf("Exists(%q) = %v, want ErrOutsideVault", attempt, err)
		}
	}

	// Nothing outside the vault was touched or created.
	if data, err := os.ReadFile(outsideFile); err != nil || string(data) != "outside" {
		t.Errorf("outside file was modified: %q, %v", data, err)
	}
	if !f.exists("inside.md") || f.read("inside.md") != "inside" {
		t.Error("inside file was modified by rejected operations")
	}
}

func TestMalformedPathsRejected(t *testing.T) {
	f := newFixture(t)
	f.write("note.md", "x")

	attempts := []string{
		"note.md:stream",
		"notes/\x00evil.md",
		"NUL",
		"con.md",
		"notes/COM1.txt",
	}
	for _, attempt := range attempts {
		if _, err := f.v.Read(attempt, ReadOptions{}); !errors.Is(err, ErrInvalidPath) {
			t.Errorf("Read(%q) = %v, want ErrInvalidPath", attempt, err)
		}
		if _, err := f.v.Create(attempt, []byte("x"), CreateOptions{Overwrite: true, CreateParents: true}); !errors.Is(err, ErrInvalidPath) {
			t.Errorf("Create(%q) = %v, want ErrInvalidPath", attempt, err)
		}
		if err := f.v.Delete(attempt, DeleteOptions{Recursive: true}); !errors.Is(err, ErrInvalidPath) {
			t.Errorf("Delete(%q) = %v, want ErrInvalidPath", attempt, err)
		}
	}
}

func TestSymlinkToExternalFileIsNotFollowed(t *testing.T) {
	f := newFixture(t)
	outsideDir := t.TempDir()
	outsideFile := filepath.Join(outsideDir, "secret.txt")
	if err := os.WriteFile(outsideFile, []byte("secret"), 0o644); err != nil {
		t.Fatal(err)
	}

	f.symlink(outsideFile, "link.md")
	f.symlink(outsideFile, "move-me.md")

	// Listing shows the link as a symlink with an external target.
	entries, err := f.v.List("")
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	byPath := entriesByPath(entries)
	link, ok := byPath["link.md"]
	if !ok {
		t.Fatalf("link.md missing from listing: %v", pathsOf(entries))
	}
	if link.Kind != KindSymlink || link.IsDir || !link.ExternalTarget || link.BrokenLink {
		t.Errorf("unexpected symlink entry: %+v", link)
	}

	// Content operations must refuse to follow the link.
	if _, err := f.v.Read("link.md", ReadOptions{}); !errors.Is(err, ErrOutsideVault) {
		t.Errorf("Read(external link) = %v, want ErrOutsideVault", err)
	}
	if _, err := f.v.ExistingRevision("link.md"); !errors.Is(err, ErrOutsideVault) {
		t.Errorf("ExistingRevision(external link) = %v, want ErrOutsideVault", err)
	}
	if _, err := f.v.Update("link.md", []byte("pwned"), UpdateOptions{}); !errors.Is(err, ErrOutsideVault) {
		t.Errorf("Update(external link) = %v, want ErrOutsideVault", err)
	}
	if _, err := f.v.Append("link.md", []byte("pwned"), AppendOptions{}); !errors.Is(err, ErrOutsideVault) {
		t.Errorf("Append(external link) = %v, want ErrOutsideVault", err)
	}
	if _, err := f.v.Create("link.md", []byte("pwned"), CreateOptions{Overwrite: true}); !errors.Is(err, ErrSymlink) {
		t.Errorf("Create(over external link) = %v, want ErrSymlink", err)
	}

	// Exists reports the link itself, without following it for content.
	if exists, err := f.v.Exists("link.md"); err != nil || !exists {
		t.Errorf("Exists(external link) = %v, %v; want true, nil", exists, err)
	}

	// The external file is untouched.
	if data, err := os.ReadFile(outsideFile); err != nil || string(data) != "secret" {
		t.Fatalf("external file was modified: %q, %v", data, err)
	}

	// Moving and deleting affect the link only, never the target.
	if _, err := f.v.Move("move-me.md", "moved-link.md", MoveOptions{}); err != nil {
		t.Fatalf("Move(external link): %v", err)
	}
	if f.exists("move-me.md") || !f.exists("moved-link.md") {
		t.Error("link was not moved")
	}
	if data, err := os.ReadFile(outsideFile); err != nil || string(data) != "secret" {
		t.Errorf("external target changed after moving the link: %q, %v", data, err)
	}
	if err := f.v.Delete("moved-link.md", DeleteOptions{}); err != nil {
		t.Fatalf("Delete(external link): %v", err)
	}
	if f.exists("moved-link.md") {
		t.Error("link still exists after Delete")
	}
	if data, err := os.ReadFile(outsideFile); err != nil || string(data) != "secret" {
		t.Errorf("external target was deleted or changed: %q, %v", data, err)
	}
}

func TestSymlinkToExternalDirectoryIsNotFollowed(t *testing.T) {
	f := newFixture(t)
	f.write("top.md", "top")

	outsideDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(outsideDir, "marker.md"), []byte("marker"), 0o644); err != nil {
		t.Fatal(err)
	}
	f.symlink(outsideDir, "extdir")

	if _, err := f.v.List("extdir"); !errors.Is(err, ErrOutsideVault) {
		t.Errorf("List(external dir link) = %v, want ErrOutsideVault", err)
	}
	if _, err := f.v.Tree("extdir", TreeOptions{}); !errors.Is(err, ErrOutsideVault) {
		t.Errorf("Tree(external dir link) = %v, want ErrOutsideVault", err)
	}
	if _, err := f.v.Read("extdir/marker.md", ReadOptions{}); !errors.Is(err, ErrOutsideVault) {
		t.Errorf("Read(through external dir link) = %v, want ErrOutsideVault", err)
	}
	if _, err := f.v.Create("extdir/new.md", []byte("x"), CreateOptions{CreateParents: true}); !errors.Is(err, ErrOutsideVault) {
		t.Errorf("Create(through external dir link) = %v, want ErrOutsideVault", err)
	}
	if _, err := f.v.Move("top.md", "extdir/top.md", MoveOptions{}); !errors.Is(err, ErrOutsideVault) {
		t.Errorf("Move(into external dir link) = %v, want ErrOutsideVault", err)
	}

	// Tree lists the link but does not descend into it.
	tree, err := f.v.Tree("", TreeOptions{})
	if err != nil {
		t.Fatalf("Tree: %v", err)
	}
	byPath := entriesByPath(tree)
	link, ok := byPath["extdir"]
	if !ok {
		t.Fatalf("extdir missing from tree: %v", pathsOf(tree))
	}
	if link.Kind != KindSymlink || !link.ExternalTarget || !link.ExternalTarget && link.IsDir {
		t.Errorf("unexpected external dir link entry: %+v", link)
	}
	for _, e := range tree {
		if strings.HasPrefix(e.Path, "extdir/") {
			t.Errorf("Tree descended into external symlinked directory: %q", e.Path)
		}
	}
	if _, err := os.Stat(filepath.Join(outsideDir, "marker.md")); err != nil {
		t.Errorf("outside content is no longer accessible: %v", err)
	}

	// Recursive delete removes only the link, not the external directory.
	if err := f.v.Delete("extdir", DeleteOptions{Recursive: true}); err != nil {
		t.Fatalf("Delete(external dir link): %v", err)
	}
	if f.exists("extdir") {
		t.Error("link still exists")
	}
	if data, err := os.ReadFile(filepath.Join(outsideDir, "marker.md")); err != nil || string(data) != "marker" {
		t.Errorf("external directory content was deleted or changed: %q, %v", data, err)
	}
}

func TestSymlinkInsideVault(t *testing.T) {
	f := newFixture(t)
	f.write("targets/note.md", "target content")
	f.write("targets/inner.md", "inner")
	f.write("top.md", "top")

	f.symlink(f.abs("targets/note.md"), "alias.md")
	f.symlink(f.abs("targets"), "linkdir")

	// Read follows a link whose target is inside the vault.
	res, err := f.v.Read("alias.md", ReadOptions{})
	if err != nil {
		t.Fatalf("Read(internal link): %v", err)
	}
	if string(res.Content) != "target content" {
		t.Errorf("content = %q", res.Content)
	}

	// Update follows the link and changes the target; the link stays a link.
	if _, err := f.v.Update("alias.md", []byte("updated"), UpdateOptions{ExpectRevision: res.Revision}); err != nil {
		t.Fatalf("Update(internal link): %v", err)
	}
	if got := f.read("targets/note.md"); got != "updated" {
		t.Errorf("target content = %q", got)
	}
	info, err := os.Lstat(f.abs("alias.md"))
	if err != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Errorf("alias.md is no longer a symlink: %v, %v", info, err)
	}

	// Listing shows the internal link without the external marker.
	entries, err := f.v.List("")
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	byPath := entriesByPath(entries)
	if e := byPath["alias.md"]; e.Kind != KindSymlink || e.ExternalTarget || e.BrokenLink {
		t.Errorf("unexpected internal file link entry: %+v", e)
	}
	if e := byPath["linkdir"]; e.Kind != KindSymlink || e.ExternalTarget || e.IsDir {
		t.Errorf("unexpected internal dir link entry: %+v", e)
	}

	// List follows an internal directory link, Tree does not.
	listed, err := f.v.List("linkdir")
	if err != nil {
		t.Fatalf("List(internal dir link): %v", err)
	}
	if got, want := pathsOf(listed), []string{"linkdir/inner.md", "linkdir/note.md"}; !equalStrings(got, want) {
		t.Errorf("List(linkdir) = %v, want %v", got, want)
	}
	tree, err := f.v.Tree("", TreeOptions{})
	if err != nil {
		t.Fatalf("Tree: %v", err)
	}
	for _, e := range tree {
		if strings.HasPrefix(e.Path, "linkdir/") {
			t.Errorf("Tree descended into symlinked directory: %q", e.Path)
		}
	}
	// The real directory is still traversed.
	treePaths := entriesByPath(tree)
	if _, ok := treePaths["targets/inner.md"]; !ok {
		t.Errorf("real directory content missing from tree: %v", pathsOf(tree))
	}

	// Deleting the link leaves the internal target intact.
	if err := f.v.Delete("alias.md", DeleteOptions{}); err != nil {
		t.Fatalf("Delete(internal link): %v", err)
	}
	if f.exists("alias.md") {
		t.Error("link still exists")
	}
	if got := f.read("targets/note.md"); got != "updated" {
		t.Errorf("internal target was affected by deleting the link: %q", got)
	}
}

func TestBrokenSymlink(t *testing.T) {
	f := newFixture(t)
	f.symlink(f.abs("does-not-exist.md"), "broken.md")

	entries, err := f.v.List("")
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	e := entriesByPath(entries)["broken.md"]
	if e.Kind != KindSymlink || !e.BrokenLink || e.ExternalTarget {
		t.Errorf("unexpected broken link entry: %+v", e)
	}

	if exists, err := f.v.Exists("broken.md"); err != nil || !exists {
		t.Errorf("Exists(broken) = %v, %v; want true, nil", exists, err)
	}
	if _, err := f.v.Read("broken.md", ReadOptions{}); !errors.Is(err, ErrBrokenLink) {
		t.Errorf("Read(broken) = %v, want ErrBrokenLink", err)
	}
	if _, err := f.v.Update("broken.md", []byte("x"), UpdateOptions{}); !errors.Is(err, ErrBrokenLink) {
		t.Errorf("Update(broken) = %v, want ErrBrokenLink", err)
	}
	if err := f.v.Delete("broken.md", DeleteOptions{}); err != nil {
		t.Errorf("Delete(broken): %v", err)
	}
	if f.exists("broken.md") {
		t.Error("broken link still exists after Delete")
	}
}

func equalStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}
