package filesystem

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

// TestOpenConfiguredStartsUnavailableAndRecovers verifies that a temporarily
// missing vault directory is represented as an unavailable vault (not a
// configuration error), that every tool fails with ErrUnavailable instead of
// ErrNotFound, and that a later Check recovers once the directory appears.
func TestOpenConfiguredStartsUnavailableAndRecovers(t *testing.T) {
	root := filepath.Join(t.TempDir(), "vault")

	v, err := OpenConfigured(root)
	if err != nil {
		t.Fatalf("OpenConfigured(%q) = %v, want unavailable vault handle", root, err)
	}
	if v.Available() {
		t.Fatal("vault reported available although its directory does not exist")
	}
	st := v.Status()
	if st.Available || st.Message != statusMessageUnavailable || st.Cause == "" {
		t.Errorf("initial status = %+v, want unavailable with cause", st)
	}
	if !st.LastSuccess.IsZero() {
		t.Errorf("LastSuccess = %v before any successful check, want zero", st.LastSuccess)
	}
	if st.LastChange.IsZero() || st.LastCheck.IsZero() {
		t.Errorf("status timestamps missing: %+v", st)
	}

	if _, err := v.List(""); !errors.Is(err, ErrUnavailable) {
		t.Errorf("List on unavailable vault error = %v, want ErrUnavailable", err)
	}
	if _, err := v.Read("note.md", ReadOptions{}); !errors.Is(err, ErrUnavailable) {
		t.Errorf("Read on unavailable vault error = %v, want ErrUnavailable", err)
	}
	if _, err := v.Create("note.md", []byte("x"), CreateOptions{}); !errors.Is(err, ErrUnavailable) {
		t.Errorf("Create on unavailable vault error = %v, want ErrUnavailable", err)
	}

	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatalf("create vault directory: %v", err)
	}
	if err := os.WriteFile(filepath.Join(root, "note.md"), []byte("# Note\n"), 0o644); err != nil {
		t.Fatalf("write note: %v", err)
	}

	recovered := v.Check()
	if !recovered.Available || recovered.Cause != "" {
		t.Fatalf("Check after directory appeared = %+v, want available", recovered)
	}
	if recovered.LastSuccess.IsZero() || recovered.LastSuccess.Before(st.LastCheck) {
		t.Errorf("LastSuccess = %v, want recent success timestamp", recovered.LastSuccess)
	}
	res, err := v.Read("note.md", ReadOptions{})
	if err != nil || string(res.Content) != "# Note\n" {
		t.Errorf("Read after recovery = %+v, %v; want note content", res, err)
	}
}

// TestOpenConfiguredRejectsStructuralPathErrors verifies that real
// configuration mistakes are still rejected and not degraded to a runtime
// availability state.
func TestOpenConfiguredRejectsStructuralPathErrors(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "note.md")
	if err := os.WriteFile(file, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	cases := []string{"", file, filepath.Join(file, "child")}
	for _, p := range cases {
		if _, err := OpenConfigured(p); err == nil {
			t.Errorf("OpenConfigured(%q) succeeded, want configuration error", p)
		}
	}
	if _, err := Open(filepath.Join(dir, "missing")); err == nil {
		t.Error("strict Open accepted a missing directory")
	}
}

// TestUnmountedVaultReplacedByLocalDirectoryIsRejected models an unmounted
// NAS share: the vault root disappears and a local placeholder directory
// appears at the same path. The original root identity must prevent the
// placeholder from being used as the vault, both via tool operations and via
// the periodic Check. Restoring the original directory recovers the vault.
func TestUnmountedVaultReplacedByLocalDirectoryIsRejected(t *testing.T) {
	parent := t.TempDir()
	root := filepath.Join(parent, "vault")
	away := filepath.Join(parent, "vault.nas")
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "note.md"), []byte("original"), 0o644); err != nil {
		t.Fatal(err)
	}
	v, err := Open(root)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	healthy := v.Status()
	if !healthy.Available {
		t.Fatalf("initial vault status = %+v, want available", healthy)
	}

	// Simulate the NAS dropping away while a local directory exists at the
	// mountpoint path.
	if err := os.Rename(root, away); err != nil {
		t.Fatalf("move original vault away: %v", err)
	}
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatalf("create local placeholder directory: %v", err)
	}

	// The next operation detects the identity mismatch immediately without
	// waiting for the periodic monitor, and never writes into the placeholder.
	if _, err := v.List(""); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("List against local placeholder error = %v, want ErrUnavailable", err)
	}
	if v.Available() {
		t.Fatal("vault still reported available after root replacement")
	}
	if _, err := v.Read("note.md", ReadOptions{}); !errors.Is(err, ErrUnavailable) {
		t.Errorf("Read against local placeholder error = %v, want ErrUnavailable", err)
	}
	if _, err := v.Create("written.md", []byte("must not be written"), CreateOptions{}); !errors.Is(err, ErrUnavailable) {
		t.Errorf("Create against local placeholder error = %v, want ErrUnavailable", err)
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		t.Fatalf("read placeholder directory: %v", err)
	}
	if len(entries) != 0 {
		t.Errorf("placeholder directory was modified: %v", entries)
	}

	// A probe must keep rejecting the replacement rather than rebaselining
	// the vault identity to the local directory.
	probe := v.Check()
	if probe.Available {
		t.Fatalf("Check accepted local placeholder directory: %+v", probe)
	}
	if !strings.Contains(probe.Cause, "different directory") {
		t.Errorf("Cause = %q, want root identity mismatch", probe.Cause)
	}
	if !probe.LastSuccess.Equal(healthy.LastSuccess) {
		t.Errorf("LastSuccess changed during outage: got %v want %v", probe.LastSuccess, healthy.LastSuccess)
	}

	// Remove the placeholder and remount (restore) the original vault.
	if err := os.Remove(root); err != nil {
		t.Fatalf("remove placeholder: %v", err)
	}
	if err := os.Rename(away, root); err != nil {
		t.Fatalf("restore original vault: %v", err)
	}
	recovered := v.Check()
	if !recovered.Available {
		t.Fatalf("Check after restoring original vault = %+v, want available", recovered)
	}
	res, err := v.Read("note.md", ReadOptions{})
	if err != nil || string(res.Content) != "original" {
		t.Errorf("Read after restore = %+v, %v; want original content", res, err)
	}
}

// TestRemovedVaultIsDetectedOnNextOperation covers a share disappearing
// completely without a placeholder directory: the next operation reports
// ErrUnavailable instead of ErrNotFound for existing content.
func TestRemovedVaultIsDetectedOnNextOperation(t *testing.T) {
	parent := t.TempDir()
	root := filepath.Join(parent, "vault")
	away := filepath.Join(parent, "vault.away")
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "note.md"), []byte("content"), 0o644); err != nil {
		t.Fatal(err)
	}
	v, err := Open(root)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	if err := os.Rename(root, away); err != nil {
		t.Fatalf("remove vault directory: %v", err)
	}
	if _, err := v.Read("note.md", ReadOptions{}); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("Read after vault removal error = %v, want ErrUnavailable", err)
	}
	st := v.Status()
	if st.Available || st.Cause == "" {
		t.Errorf("status after removal = %+v, want unavailable with cause", st)
	}
}

// TestVaultPermissionChangeIsUnavailable verifies that a permission change on
// the vault directory is treated as temporary unavailability and recovers.
// The test needs a non-root Unix account; Windows ACL behavior differs from
// chmod and is skipped.
func TestVaultPermissionChangeIsUnavailable(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("chmod-based permission outage is only meaningful on Unix")
	}
	if os.Geteuid() == 0 {
		t.Skip("root bypasses directory permission checks")
	}
	root := t.TempDir()
	v, err := Open(root)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = os.Chmod(root, 0o755) })
	if err := os.Chmod(root, 0); err != nil {
		t.Fatalf("chmod 0: %v", err)
	}
	st := v.Check()
	if st.Available {
		t.Fatal("vault reported available without directory permissions")
	}
	if !strings.Contains(st.Cause, "permission") {
		t.Errorf("Cause = %q, want permission cause", st.Cause)
	}
	if _, err := v.List(""); !errors.Is(err, ErrUnavailable) {
		t.Errorf("List without permissions error = %v, want ErrUnavailable", err)
	}
	if err := os.Chmod(root, 0o755); err != nil {
		t.Fatalf("restore permissions: %v", err)
	}
	if recovered := v.Check(); !recovered.Available {
		t.Errorf("Check after restoring permissions = %+v, want available", recovered)
	}
}

// TestAvailabilityStateTimestamps verifies that successful checks update
// LastSuccess without spurious status changes, and that a transition records
// LastChange and invokes the listener only on changes.
func TestAvailabilityStateTimestamps(t *testing.T) {
	root := t.TempDir()
	v, err := Open(root)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	var events []Availability
	v.SetAvailabilityListener(func(a Availability) { events = append(events, a) })

	first := v.Status()
	time.Sleep(2 * time.Millisecond)
	second := v.Check()
	if !second.Available {
		t.Fatalf("Check = %+v, want available", second)
	}
	if !second.LastSuccess.After(first.LastSuccess) {
		t.Errorf("LastSuccess not advanced: first=%v second=%v", first.LastSuccess, second.LastSuccess)
	}
	if !second.LastChange.Equal(first.LastChange) {
		t.Errorf("LastChange changed without availability transition: first=%v second=%v", first.LastChange, second.LastChange)
	}
	if len(events) != 0 {
		t.Errorf("listener called %d times without transition: %+v", len(events), events)
	}
	if err := os.Remove(root); err != nil {
		t.Fatal(err)
	}
	if third := v.Check(); third.Available {
		t.Fatalf("Check after removal = %+v, want unavailable", third)
	}
	if len(events) != 1 || events[0].Available {
		t.Errorf("listener events after outage = %+v, want one unavailable event", events)
	}
	if !v.Status().LastChange.After(second.LastChange) {
		t.Error("LastChange not updated on availability transition")
	}
}
