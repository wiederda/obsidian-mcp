package filesystem

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// openRoot opens an os.Root anchored at the vault's resolved directory for
// the duration of one file operation. The handle is deliberately not cached:
// an open Root keeps directory handles (and on Windows a handle on the
// directory itself) alive, which prevents unmounting or removing a vault on
// a NAS or in tests, and a cached handle would retain stale state across a
// network interruption.
//
// The caller must close the returned Root. os.Root resolves every path
// beneath the anchor with OS-level containment checks, so swapping an
// intermediate directory to a symlink after path validation cannot redirect
// the operation outside the vault.
func (v *Vault) openRoot() (*os.Root, error) {
	if err := v.checkRoot(); err != nil {
		return nil, err
	}
	root, err := os.OpenRoot(v.rootPath())
	if err != nil {
		// Re-check the root identity: an outage or an unmounted NAS that
		// appeared during the operation must be reported as unavailable, never
		// as a missing file or as an ordinary operation failure.
		if cerr := v.checkRoot(); cerr != nil {
			return nil, cerr
		}
		if isRootFailure(err) {
			cause := classifyUnavailableCause(err)
			v.markUnavailable(cause)
			return nil, fmt.Errorf("%w: %s", ErrUnavailable, cause)
		}
		return nil, fmt.Errorf("cannot open vault root: %w", err)
	}
	return root, nil
}

// relUnderRoot converts an absolute path that is already known to be within
// the vault into a path relative to the vault root, suitable for os.Root.
func (v *Vault) relUnderRoot(abs string) (string, error) {
	root := v.rootPath()
	if !isWithin(root, abs) {
		return "", fmt.Errorf("%w: %q", ErrOutsideVault, abs)
	}
	rel, err := filepath.Rel(root, abs)
	if err != nil {
		return "", fmt.Errorf("%w: %q", ErrOutsideVault, abs)
	}
	if rel == "" {
		rel = "."
	}
	return rel, nil
}

// wrapRootError maps the unexported os.Root escape error (and symlink loop
// errors from the root resolver) to the package's sentinel errors while
// preserving the original error text for ordinary filesystem failures.
func wrapRootError(err error) error {
	if err == nil {
		return nil
	}
	msg := err.Error()
	if strings.Contains(msg, "path escapes from parent") ||
		strings.Contains(msg, "too many symlinks") {
		return fmt.Errorf("%w: %v", ErrOutsideVault, err)
	}
	return err
}
