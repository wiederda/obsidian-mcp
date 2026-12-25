//go:build windows

package filesystem

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"
)

// TestDirectoryProbeAllowsRemoval verifies that an open availability probe
// handle does not prevent removing or renaming the probed directory on
// Windows. The probe opens directories with FILE_SHARE_DELETE so a running
// monitor cannot block a NAS unmount, mountpoint cleanup or vault restore.
func TestDirectoryProbeAllowsRemoval(t *testing.T) {
	parent := t.TempDir()
	dir := filepath.Join(parent, "vault")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	f, err := openDirectoryForProbe(dir)
	if err != nil {
		t.Fatalf("openDirectoryForProbe: %v", err)
	}
	defer f.Close()

	if _, err := f.Readdirnames(1); err != nil && !errors.Is(err, io.EOF) {
		t.Fatalf("read probe directory: %v", err)
	}
	if _, err := f.Stat(); err != nil {
		t.Fatalf("stat probe directory: %v", err)
	}
	if err := os.Remove(dir); err != nil {
		t.Fatalf("remove probed directory while probe handle is open: %v", err)
	}
}
