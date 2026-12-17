package filesystem

import (
	"errors"
	"path/filepath"
	"testing"
)

func TestCleanRelativeValid(t *testing.T) {
	tests := map[string]string{
		"":                   "",
		".":                  "",
		"notes/a.md":         "notes/a.md",
		"notes\\a.md":        "notes/a.md",
		"notes/./a.md":       "notes/a.md",
		"notes/":             "notes",
		"notes//a.md":        "notes/a.md",
		"a b/c d.md":         "a b/c d.md",
		".obsidian/app.json": ".obsidian/app.json",
		"notes/COM10.md":     "notes/COM10.md",
		"ümlaut/notiz.md":    "ümlaut/notiz.md",
	}
	for input, want := range tests {
		got, err := cleanRelative(input)
		if err != nil {
			t.Errorf("cleanRelative(%q) returned error: %v", input, err)
			continue
		}
		if got != want {
			t.Errorf("cleanRelative(%q) = %q, want %q", input, got, want)
		}
	}
}

func TestCleanRelativeEscapes(t *testing.T) {
	inputs := []string{
		"..",
		"../outside.md",
		"notes/../../outside.md",
		"notes/../..",
		"notes/../a.md", // parent references are rejected, not cleaned away
		"notes\\..\\..\\outside.md",
		"/etc/passwd",
		"\\etc\\passwd",
		"//server/share/file.md",
		"\\\\server\\share\\file.md",
		"C:/Windows/win.ini",
		"C:\\Windows\\win.ini",
		"C:relative.txt",
		"c:relative.txt",
	}
	for _, input := range inputs {
		_, err := cleanRelative(input)
		if !errors.Is(err, ErrOutsideVault) {
			t.Errorf("cleanRelative(%q) = %v, want ErrOutsideVault", input, err)
		}
	}
}

func TestCleanRelativeInvalid(t *testing.T) {
	inputs := []string{
		"notes/\x00evil.md",
		"notes/file.md:stream",
		"file.md:",
		"NUL",
		"nul",
		"con.md",
		"CON",
		"notes/AUX.txt",
		"notes/COM1.txt",
		"notes/LPT9.log",
		"PRN.",
		"COM1 .md",
		"notes/C:/file.md",
	}
	for _, input := range inputs {
		_, err := cleanRelative(input)
		if !errors.Is(err, ErrInvalidPath) {
			t.Errorf("cleanRelative(%q) = %v, want ErrInvalidPath", input, err)
		}
	}
}

func TestIsWithin(t *testing.T) {
	root := t.TempDir()
	inside := filepath.Join(root, "sub", "file.md")
	outside := filepath.Join(filepath.Dir(root), "sibling.txt")
	sibling := root + "-2"

	if !isWithin(root, root) {
		t.Error("root should be within itself")
	}
	if !isWithin(root, inside) {
		t.Errorf("%q should be within %q", inside, root)
	}
	if isWithin(root, outside) {
		t.Errorf("%q should not be within %q", outside, root)
	}
	if isWithin(root, sibling) {
		t.Errorf("prefix sibling %q must not be treated as within %q", sibling, root)
	}
}
