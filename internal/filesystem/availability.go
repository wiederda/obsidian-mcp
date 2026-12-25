package filesystem

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"
)

// ErrUnavailable marks operations that could not be performed because the
// configured vault root itself is currently missing, inaccessible or no longer
// the same directory that was previously reachable. It is deliberately
// different from ErrNotFound (a missing file inside an available vault).
var ErrUnavailable = errors.New("vault is unavailable")

const (
	statusMessageAvailable   = "Configured vault is available."
	statusMessageUnavailable = "Configured vault is currently unavailable."
)

// Availability is a snapshot of the vault's availability state. Message and
// Cause never contain absolute paths or raw operating system error text, so
// they are safe to expose to MCP clients.
type Availability struct {
	Available   bool      `json:"available"`
	LastCheck   time.Time `json:"last_check"`
	LastSuccess time.Time `json:"last_successful_check"`
	LastChange  time.Time `json:"last_status_change"`
	Message     string    `json:"message"`
	Cause       string    `json:"cause,omitempty"`
}

// rootIdentity identifies the directory that was reachable when the vault last
// became available. os.SameFile compares the underlying file identity (on
// Windows volume serial and file index, on Unix device and inode). Keeping the
// original identity while the vault is unavailable means a local placeholder
// directory at an unmounted NAS mountpoint is never accepted as the vault.
type rootIdentity struct {
	info fs.FileInfo
}

func newRootIdentity(path string, info fs.FileInfo) *rootIdentity {
	if info == nil {
		return nil
	}
	return &rootIdentity{info: stableFileInfo(path, info)}
}

func (r *rootIdentity) Match(current *rootIdentity) (match, update bool) {
	if r == nil || r.info == nil {
		return true, current != nil
	}
	if current == nil || current.info == nil {
		return false, false
	}
	return os.SameFile(r.info, current.info), false
}

func newVault(configured string) *Vault {
	now := time.Now().UTC()
	return &Vault{
		configured: configured,
		realRoot:   configured,
		availability: Availability{
			Available:  false,
			LastCheck:  now,
			LastChange: now,
			Message:    statusMessageUnavailable,
			Cause:      "configured vault path is not accessible",
		},
	}
}

func (v *Vault) rootPath() string {
	v.stateMu.RLock()
	defer v.stateMu.RUnlock()
	return v.realRoot
}

// OpenConfigured binds a Vault handle to path without requiring the directory
// to be currently reachable. It rejects configuration errors (empty/invalid
// paths and an existing non-directory path) but accepts a missing or
// temporarily inaccessible directory as an unavailable vault, so the MCP
// server can still start during a NAS mount outage.
func OpenConfigured(path string) (*Vault, error) {
	if err := validateConfiguredPath(path); err != nil {
		return nil, err
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, fmt.Errorf("cannot resolve vault path %q: %w", path, err)
	}
	v := newVault(abs)
	v.Check()
	return v, nil
}

// validateConfiguredPath rejects paths that are structurally invalid or
// point to something other than a directory. A missing or temporarily
// inaccessible directory is not a configuration error: it is represented as
// vault unavailability at runtime.
func validateConfiguredPath(path string) error {
	if strings.TrimSpace(path) == "" {
		return fmt.Errorf("%w: vault path is empty", ErrInvalidPath)
	}
	if strings.ContainsRune(path, 0) {
		return fmt.Errorf("%w: vault path contains a NUL byte", ErrInvalidPath)
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return fmt.Errorf("%w: cannot resolve vault path %q: %v", ErrInvalidPath, path, err)
	}
	if info, err := os.Stat(abs); err == nil {
		if !info.IsDir() {
			return fmt.Errorf("vault path %q is not a directory", path)
		}
		return nil
	} else if isConfigPathError(err) {
		return fmt.Errorf("%w: vault path %q is invalid: %v", ErrInvalidPath, path, err)
	}

	// A missing path whose existing ancestor is a regular file (for example
	// /tmp/file/vault) is a configuration error, not an outage.
	for dir := filepath.Dir(abs); ; dir = filepath.Dir(dir) {
		info, err := os.Stat(dir)
		if err == nil {
			if !info.IsDir() {
				return fmt.Errorf("%w: ancestor %q of vault path %q is not a directory", ErrInvalidPath, dir, path)
			}
			break
		}
		if errors.Is(err, fs.ErrNotExist) ||
			errors.Is(err, syscall.ENOTDIR) {
			parent := filepath.Dir(dir)
			if parent == dir {
				break
			}
			continue
		}
		if isConfigPathError(err) {
			return fmt.Errorf("%w: vault path %q is invalid: %v", ErrInvalidPath, path, err)
		}
		// Permission or transport errors are temporary availability
		// problems; they must not turn into configuration errors.
		break
	}
	return nil
}

func isConfigPathError(err error) bool {
	if errors.Is(err, fs.ErrInvalid) || errors.Is(err, syscall.EINVAL) {
		return true
	}
	// On Windows an invalid file name character (for example <, >, |, *)
	// is reported as ERROR_INVALID_NAME rather than fs.ErrInvalid.
	return runtime.GOOS == "windows" && errors.Is(err, syscall.Errno(123))
}

// isRootFailure reports whether err indicates that the configured root itself
// disappeared or failed, rather than a missing entry below an available root.
func isRootFailure(err error) bool {
	if err == nil {
		return false
	}
	return errors.Is(err, fs.ErrNotExist) ||
		errors.Is(err, fs.ErrPermission) ||
		errors.Is(err, fs.ErrClosed)
}

// Status returns a copy of the current cached availability state. It does not
// touch the file system.
func (v *Vault) Status() Availability {
	v.stateMu.RLock()
	defer v.stateMu.RUnlock()
	return v.availability
}

// Available reports the cached availability state without touching the file
// system.
func (v *Vault) Available() bool {
	v.stateMu.RLock()
	defer v.stateMu.RUnlock()
	return v.availability.Available
}

// SetAvailabilityListener registers a callback invoked when the vault changes
// between available and unavailable. It is used by the status reporter to
// publish MCP notifications; the callback runs without internal locks held.
func (v *Vault) SetAvailabilityListener(fn func(Availability)) {
	v.stateMu.Lock()
	v.listener = fn
	v.stateMu.Unlock()
}

// Check probes the configured vault path again, updates the cached state and
// returns the resulting snapshot. It is serialized so concurrent probes do not
// pile up on a slow or unreachable file system. It is called by the periodic
// monitor, not by each tool request while the vault is cached as unavailable.
func (v *Vault) Check() Availability {
	v.probeMu.Lock()
	defer v.probeMu.Unlock()

	now := time.Now().UTC()
	configured := v.configured

	var (
		available bool
		cause     string
		real      string
		identity  *rootIdentity
	)

	info, err := os.Stat(configured)
	switch {
	case err != nil:
		cause = classifyUnavailableCause(err)
	case !info.IsDir():
		cause = "configured vault path is not a directory"
	default:
		real, err = filepath.EvalSymlinks(configured)
		if err != nil {
			cause = classifyUnavailableCause(err)
			break
		}
		info, err = os.Stat(real)
		if err != nil {
			cause = classifyUnavailableCause(err)
			break
		}
		if !info.IsDir() {
			cause = "configured vault path is not a directory"
			break
		}
		if err := checkReadableDir(real); err != nil {
			cause = classifyUnavailableCause(err)
			break
		}
		current := newRootIdentity(real, info)
		v.stateMu.RLock()
		expected := v.identity
		v.stateMu.RUnlock()
		if expected != nil {
			match, update := expected.Match(current)
			if !match {
				cause = "configured vault path refers to a different directory"
				break
			}
			if update {
				identity = current
			}
		} else {
			identity = current
		}
		available = true
	}

	if available {
		return v.setAvailable(real, identity, now)
	}
	return v.setUnavailable(cause, now)
}

// checkRoot performs the lightweight root identity verification before an
// operation while the vault is cached as available. If the vault is already
// cached as unavailable the check returns immediately without touching the
// possibly slow or unreachable file system; recovery is handled by the
// periodic monitor. This is not a retry probe per request.
func (v *Vault) checkRoot() error {
	v.stateMu.RLock()
	available := v.availability.Available
	expected := v.identity
	cause := v.availability.Cause
	v.stateMu.RUnlock()
	if !available {
		if cause == "" {
			cause = "configured vault path is not accessible"
		}
		return fmt.Errorf("%w: %s", ErrUnavailable, cause)
	}

	info, err := os.Stat(v.configured)
	if err != nil {
		cause := classifyUnavailableCause(err)
		v.markUnavailable(cause)
		return fmt.Errorf("%w: %s", ErrUnavailable, cause)
	}
	if !info.IsDir() {
		v.markUnavailable("configured vault path is not a directory")
		return fmt.Errorf("%w: configured vault path is not a directory", ErrUnavailable)
	}
	if expected != nil {
		current := newRootIdentity(v.configured, info)
		match, update := expected.Match(current)
		if !match {
			cause := "configured vault path refers to a different directory"
			v.markUnavailable(cause)
			return fmt.Errorf("%w: %s", ErrUnavailable, cause)
		}
		if update {
			v.updateIdentity(current)
		}
	}
	return nil
}

func (v *Vault) setAvailable(real string, identity *rootIdentity, now time.Time) Availability {
	v.stateMu.Lock()
	changed := !v.availability.Available
	if real != "" {
		v.realRoot = real
	}
	if identity != nil {
		v.identity = identity
	}
	v.availability.Available = true
	v.availability.LastCheck = now
	v.availability.LastSuccess = now
	v.availability.Message = statusMessageAvailable
	v.availability.Cause = ""
	if changed {
		v.availability.LastChange = now
	}
	snapshot := v.availability
	listener := v.listener
	v.stateMu.Unlock()
	if changed && listener != nil {
		listener(snapshot)
	}
	return snapshot
}

func (v *Vault) setUnavailable(cause string, now time.Time) Availability {
	v.stateMu.Lock()
	changed := v.availability.Available
	v.availability.Available = false
	v.availability.LastCheck = now
	v.availability.Message = statusMessageUnavailable
	v.availability.Cause = cause
	if changed {
		v.availability.LastChange = now
	}
	snapshot := v.availability
	listener := v.listener
	v.stateMu.Unlock()
	if changed && listener != nil {
		listener(snapshot)
	}
	return snapshot
}

func (v *Vault) markUnavailable(cause string) {
	if cause == "" {
		cause = "configured vault path is not accessible"
	}
	v.setUnavailable(cause, time.Now().UTC())
}

func (v *Vault) updateIdentity(identity *rootIdentity) {
	v.stateMu.Lock()
	v.identity = identity
	v.stateMu.Unlock()
}

func checkReadableDir(dir string) error {
	f, err := openDirectoryForProbe(dir)
	if err != nil {
		return err
	}
	defer f.Close()
	_, err = f.Readdirnames(1)
	if err != nil && !errors.Is(err, io.EOF) {
		return err
	}
	return nil
}

func classifyUnavailableCause(err error) string {
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return "configured vault path does not exist"
	case errors.Is(err, fs.ErrPermission):
		return "configured vault path is not accessible (permission denied)"
	case errors.Is(err, fs.ErrInvalid):
		return "configured vault path is invalid"
	case errors.Is(err, syscall.ENOTDIR):
		return "configured vault path is not a directory"
	case errors.Is(err, io.EOF):
		return "configured vault path is not accessible"
	default:
		return "configured vault path is not accessible"
	}
}
