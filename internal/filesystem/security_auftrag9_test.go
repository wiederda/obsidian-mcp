package filesystem

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestCleanRelativeHardening(t *testing.T) {
	valid := []string{"a/b.md", "Ordner/Datei.md", "ümlaut/notiz.md", "dir.name/file"}
	for _, in := range valid {
		if _, err := cleanRelative(in); err != nil {
			t.Errorf("cleanRelative(%q) rejected valid path: %v", in, err)
		}
	}

	invalid := []string{
		"note.md.",
		"note.md ",
		"folder./note.md",
		"folder /note.md",
		"a/.../b.md",
		"a\x7fb.md",
		"a\x1fb.md",
		"a\tb.md",
		"a\nb.md",
		"a\rb.md",
		string([]byte{'a', 0xff, 'b'}),
		strings.Repeat("a", MaxPathBytes+1),
	}
	for _, in := range invalid {
		if _, err := cleanRelative(in); !errors.Is(err, ErrInvalidPath) {
			t.Errorf("cleanRelative(%q) = %v, want ErrInvalidPath", in, err)
		}
	}
}

func TestVaultPathAttackMatrixHardenedInputs(t *testing.T) {
	f := newFixture(t)
	f.write("inside.md", "inside")

	outsideDir := t.TempDir()
	outside := filepath.Join(outsideDir, "outside.md")
	if err := os.WriteFile(outside, []byte("outside"), 0o644); err != nil {
		t.Fatal(err)
	}

	invalid := []string{
		"note.md.",
		"note.md ",
		"dir./note.md",
		"dir /note.md",
		"a\x01b.md",
		"a\x7fb.md",
		string([]byte{'a', 0xff, 'b'}),
		strings.Repeat("a", MaxPathBytes+1),
	}
	outsidePath := filepath.ToSlash(outside)
	escapes := []string{
		"../outside.md",
		"..\\outside.md",
		"a/../../outside.md",
		"a\\..\\..\\outside.md",
		outsidePath,
		filepath.ToSlash(outsideDir) + "/outside.md",
		"C:/outside.md",
		"C:outside.md",
		"//server/share/outside.md",
		"\\\\server\\share\\outside.md",
		"/absolute.md",
		"\\absolute.md",
		"a//b/../../../outside.md",
	}

	type tc struct {
		path string
		want error
	}
	var cases []tc
	for _, p := range invalid {
		cases = append(cases, tc{p, ErrInvalidPath})
	}
	for _, p := range escapes {
		cases = append(cases, tc{p, ErrOutsideVault})
	}

	for _, c := range cases {
		if _, err := f.v.Read(c.path, ReadOptions{}); !errors.Is(err, c.want) {
			t.Errorf("Read(%q) = %v, want %v", c.path, err, c.want)
		}
		if _, err := f.v.ExistingRevision(c.path); !errors.Is(err, c.want) {
			t.Errorf("ExistingRevision(%q) = %v, want %v", c.path, err, c.want)
		}
		if _, err := f.v.List(c.path); !errors.Is(err, c.want) {
			t.Errorf("List(%q) = %v, want %v", c.path, err, c.want)
		}
		if _, err := f.v.Tree(c.path, TreeOptions{}); !errors.Is(err, c.want) {
			t.Errorf("Tree(%q) = %v, want %v", c.path, err, c.want)
		}
		if _, err := f.v.Create(c.path, []byte("x"), CreateOptions{Overwrite: true, CreateParents: true}); !errors.Is(err, c.want) {
			t.Errorf("Create(%q) = %v, want %v", c.path, err, c.want)
		}
		if _, err := f.v.Update(c.path, []byte("x"), UpdateOptions{}); !errors.Is(err, c.want) {
			t.Errorf("Update(%q) = %v, want %v", c.path, err, c.want)
		}
		if _, err := f.v.Append(c.path, []byte("x"), AppendOptions{}); !errors.Is(err, c.want) {
			t.Errorf("Append(%q) = %v, want %v", c.path, err, c.want)
		}
		if _, err := f.v.Move(c.path, "moved.md", MoveOptions{Overwrite: true}); !errors.Is(err, c.want) {
			t.Errorf("Move(%q,...) = %v, want %v", c.path, err, c.want)
		}
		if _, err := f.v.Move("inside.md", c.path, MoveOptions{Overwrite: true}); !errors.Is(err, c.want) {
			t.Errorf("Move(...,%q) = %v, want %v", c.path, err, c.want)
		}
		if err := f.v.Delete(c.path, DeleteOptions{Recursive: true}); !errors.Is(err, c.want) {
			t.Errorf("Delete(%q) = %v, want %v", c.path, err, c.want)
		}
		if _, err := f.v.Exists(c.path); !errors.Is(err, c.want) {
			t.Errorf("Exists(%q) = %v, want %v", c.path, err, c.want)
		}
	}

	if got, err := os.ReadFile(outside); err != nil || string(got) != "outside" {
		t.Errorf("outside file was modified: %q, %v", got, err)
	}
	if f.read("inside.md") != "inside" {
		t.Error("inside file was modified by rejected inputs")
	}
	if entries, err := os.ReadDir(outsideDir); err != nil || len(entries) != 1 {
		t.Errorf("outside directory changed: %v, %v", entries, err)
	}
}

func TestVaultHardlinkContainment(t *testing.T) {
	f := newFixture(t)
	outsideDir := t.TempDir()
	outside := filepath.Join(outsideDir, "outside.md")
	if err := os.WriteFile(outside, []byte("outside content"), 0o644); err != nil {
		t.Fatal(err)
	}
	inside := f.abs("hardlink.md")
	if err := os.Link(outside, inside); err != nil {
		if runtime.GOOS == "windows" {
			t.Skipf("hard links are not available: %v", err)
		}
		t.Skipf("hard links are not available: %v", err)
	}
	// Reading through a hard link sees the shared inode; Go cannot
	// distinguish hard links from regular files. This is a documented limit.
	res, err := f.v.Read("hardlink.md", ReadOptions{})
	if err != nil || string(res.Content) != "outside content" {
		t.Fatalf("Read(hardlink) = %q, %v", res.Content, err)
	}
	// Update replaces the directory entry atomically, so the outside name
	// keeps the old inode and content.
	if _, err := f.v.Update("hardlink.md", []byte("updated inside"), UpdateOptions{ExpectRevision: res.Revision}); err != nil {
		t.Fatalf("Update(hardlink): %v", err)
	}
	if got, err := os.ReadFile(outside); err != nil || string(got) != "outside content" {
		t.Errorf("outside hard link target was modified: %q, %v", got, err)
	}
	if got := f.read("hardlink.md"); got != "updated inside" {
		t.Errorf("updated vault file = %q", got)
	}
	if err := f.v.Delete("hardlink.md", DeleteOptions{}); err != nil {
		t.Fatalf("Delete(hardlink): %v", err)
	}
	if got, err := os.ReadFile(outside); err != nil || string(got) != "outside content" {
		t.Errorf("deleting vault hard link affected outside file: %q, %v", got, err)
	}
}

func TestVaultAnchoredOperationsResistSymlinkSwap(t *testing.T) {
	f := newFixture(t)
	outsideDir := t.TempDir()
	outsideTarget := filepath.Join(outsideDir, "target.md")
	const outsideContent = "outside-marker-do-not-change"
	if err := os.WriteFile(outsideTarget, []byte(outsideContent), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(f.abs("race"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(f.abs("race/target.md"), []byte("inside"), 0o644); err != nil {
		t.Fatal(err)
	}
	// Detect whether symlinks can be created before starting the race.
	probe := f.abs("probe-link")
	if err := os.Symlink(outsideDir, probe); err != nil {
		t.Skipf("symbolic links are not available: %v", err)
	}
	_ = os.Remove(probe)

	stop := make(chan struct{})
	swapped := make(chan struct{})
	go func() {
		defer close(swapped)
		raceDir := f.abs("race")
		realDir := f.abs("race-real")
		for {
			select {
			case <-stop:
				return
			default:
			}
			// Switch between a real directory and an external symlink. Errors
			// from concurrent deletes on Windows are retried on the next pass.
			_ = os.RemoveAll(raceDir)
			if err := os.Symlink(outsideDir, raceDir); err == nil {
				_ = os.Remove(raceDir)
			}
			_ = os.RemoveAll(realDir)
			_ = os.MkdirAll(realDir, 0o755)
			_ = os.WriteFile(filepath.Join(realDir, "target.md"), []byte("inside"), 0o644)
			_ = os.Rename(realDir, raceDir)
		}
	}()

	for i := 0; i < 300; i++ {
		_, _ = f.v.Read("race/target.md", ReadOptions{})
		_, _ = f.v.Update("race/target.md", []byte("updated"), UpdateOptions{})
		_, _ = f.v.Append("race/target.md", []byte("+"), AppendOptions{})
		_, _ = f.v.Create("race/new.md", []byte("new"), CreateOptions{CreateParents: true, Overwrite: true})
		_ = f.v.Delete("race/new.md", DeleteOptions{})
	}
	close(stop)
	<-swapped

	if got, err := os.ReadFile(outsideTarget); err != nil || string(got) != outsideContent {
		t.Fatalf("outside target was modified during symlink race: %q, %v", got, err)
	}
	entries, err := os.ReadDir(outsideDir)
	if err != nil {
		t.Fatalf("ReadDir(outside): %v", err)
	}
	if len(entries) != 1 || entries[0].Name() != "target.md" {
		t.Errorf("outside directory gained entries during symlink race: %v", entries)
	}
}

func TestVaultOptionLimitsAndValidation(t *testing.T) {
	f := newFixture(t)
	f.write("a.md", "abc")

	if _, err := f.v.Read("a.md", ReadOptions{MaxBytes: -1}); !errors.Is(err, ErrInvalidOption) {
		t.Errorf("Read negative MaxBytes = %v, want ErrInvalidOption", err)
	}
	if _, err := f.v.Read("a.md", ReadOptions{MaxBytes: MaxReadBytesLimit + 1}); !errors.Is(err, ErrInvalidOption) {
		t.Errorf("Read too large MaxBytes = %v, want ErrInvalidOption", err)
	}
	if _, err := f.v.Tree("", TreeOptions{MaxDepth: MaxTreeDepth + 1}); !errors.Is(err, ErrInvalidOption) {
		t.Errorf("Tree too large MaxDepth = %v, want ErrInvalidOption", err)
	}
	if _, err := f.v.Tree("", TreeOptions{MaxEntries: MaxTreeEntriesLimit + 1}); !errors.Is(err, ErrInvalidOption) {
		t.Errorf("Tree too large MaxEntries = %v, want ErrInvalidOption", err)
	}
	f.write("big.md", strings.Repeat("x", 100))
	if _, err := f.v.Read("big.md", ReadOptions{MaxBytes: 10}); !errors.Is(err, ErrTooLarge) {
		t.Errorf("Read over MaxBytes = %v, want ErrTooLarge", err)
	}
}
