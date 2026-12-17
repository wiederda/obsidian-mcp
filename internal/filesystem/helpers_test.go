package filesystem

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

// fixture is a vault in a temporary directory together with helpers for
// arranging files directly on disk (outside the Vault API).
type fixture struct {
	t    *testing.T
	v    *Vault
	root string
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	root := t.TempDir()
	v, err := Open(root)
	if err != nil {
		t.Fatalf("Open(%q): %v", root, err)
	}
	return &fixture{t: t, v: v, root: root}
}

func (f *fixture) abs(rel string) string {
	return filepath.Join(f.root, filepath.FromSlash(rel))
}

func (f *fixture) write(rel, content string) {
	f.t.Helper()
	abs := f.abs(rel)
	if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
		f.t.Fatalf("mkdir for %s: %v", rel, err)
	}
	if err := os.WriteFile(abs, []byte(content), 0o644); err != nil {
		f.t.Fatalf("write %s: %v", rel, err)
	}
}

func (f *fixture) read(rel string) string {
	f.t.Helper()
	data, err := os.ReadFile(f.abs(rel))
	if err != nil {
		f.t.Fatalf("read %s: %v", rel, err)
	}
	return string(data)
}

func (f *fixture) exists(rel string) bool {
	_, err := os.Lstat(f.abs(rel))
	return err == nil
}

// symlink creates a symbolic link inside the vault. The test is skipped if
// the platform does not allow creating symbolic links (for example Windows
// without Developer Mode or elevation).
func (f *fixture) symlink(target, linkRel string) {
	f.t.Helper()
	abs := f.abs(linkRel)
	if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
		f.t.Fatalf("mkdir for %s: %v", linkRel, err)
	}
	if err := os.Symlink(target, abs); err != nil {
		f.t.Skipf("symbolic links are not available on this system: %v", err)
	}
}

// skipDirPermissions skips tests that rely on directory permissions blocking
// writes; Windows does not enforce them and root bypasses them on POSIX.
func skipDirPermissions(t *testing.T) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("directory permissions are not enforced on Windows")
	}
	if os.Geteuid() == 0 {
		t.Skip("running as root bypasses directory permissions")
	}
}

// skipFileReadPermissions skips tests that rely on unreadable files; Windows
// and root on POSIX can read files regardless of permission bits.
func skipFileReadPermissions(t *testing.T) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("read permissions are not enforced on Windows")
	}
	if os.Geteuid() == 0 {
		t.Skip("running as root can read files regardless of permissions")
	}
}

func entriesByPath(entries []Entry) map[string]Entry {
	m := make(map[string]Entry, len(entries))
	for _, e := range entries {
		m[e.Path] = e
	}
	return m
}

func pathsOf(entries []Entry) []string {
	paths := make([]string, 0, len(entries))
	for _, e := range entries {
		paths = append(paths, e.Path)
	}
	return paths
}
