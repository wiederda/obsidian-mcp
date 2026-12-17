package filesystem

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"strings"
)

// target is the result of resolving a vault-relative path.
//
// linkPath is the absolute path of the entry itself: all intermediate
// components (including symlinks) are resolved and verified to be inside the
// vault, but the final component is not followed. realPath is the final
// component with symlinks resolved, but only if the entry exists and is a
// symlink whose target is inside the vault; otherwise it equals linkPath
// (regular entries) or is empty (missing, external or broken links).
type target struct {
	rel       string
	linkPath  string
	realPath  string
	info      fs.FileInfo
	exists    bool
	isSymlink bool
	external  bool
	broken    bool
}

// cleanRelative validates a vault-relative path and returns it in cleaned,
// slash-separated form. "" represents the vault root.
//
// The same rules apply on every platform so that a vault behaves identically
// under Windows and Linux:
//   - backslashes are treated as path separators everywhere
//   - absolute paths, drive letters, UNC paths and colons are rejected
//   - any ".." segment is rejected instead of being cleaned away
//   - Windows device names (CON, NUL, COM1, ...) are rejected
func cleanRelative(rel string) (string, error) {
	if strings.ContainsRune(rel, 0) {
		return "", fmt.Errorf("%w: path contains a NUL byte", ErrInvalidPath)
	}
	normalized := strings.ReplaceAll(rel, "\\", "/")

	if strings.HasPrefix(normalized, "//") {
		return "", fmt.Errorf("%w: %q is an absolute or UNC path", ErrOutsideVault, rel)
	}
	if strings.HasPrefix(normalized, "/") {
		return "", fmt.Errorf("%w: %q is an absolute path", ErrOutsideVault, rel)
	}
	if len(normalized) >= 2 && isASCIILetter(normalized[0]) && normalized[1] == ':' {
		return "", fmt.Errorf("%w: %q contains a drive letter", ErrOutsideVault, rel)
	}
	if strings.ContainsRune(normalized, ':') {
		return "", fmt.Errorf("%w: %q contains a colon", ErrInvalidPath, rel)
	}

	for _, segment := range strings.Split(normalized, "/") {
		if segment == ".." {
			return "", fmt.Errorf("%w: %q contains a parent directory reference", ErrOutsideVault, rel)
		}
		if isReservedDeviceName(segment) {
			return "", fmt.Errorf("%w: %q contains the reserved device name %q", ErrInvalidPath, rel, segment)
		}
	}

	clean := path.Clean(normalized)
	if clean == "." || clean == "" {
		return "", nil
	}
	if clean == ".." || strings.HasPrefix(clean, "../") {
		return "", fmt.Errorf("%w: %q escapes the vault", ErrOutsideVault, rel)
	}
	return clean, nil
}

func isASCIILetter(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z')
}

// isReservedDeviceName reports whether a path segment names a Windows device
// (CON, PRN, AUX, NUL, COM1-9, LPT1-9), also with an extension or trailing
// dots/spaces. Such names are rejected on all platforms because Windows would
// open a device instead of a vault file.
func isReservedDeviceName(segment string) bool {
	name := segment
	if i := strings.IndexByte(name, '.'); i >= 0 {
		name = name[:i]
	}
	name = strings.ToUpper(strings.TrimRight(name, " "))
	switch name {
	case "CON", "PRN", "AUX", "NUL":
		return true
	}
	if len(name) == 4 && name[3] >= '1' && name[3] <= '9' &&
		(strings.HasPrefix(name, "COM") || strings.HasPrefix(name, "LPT")) {
		return true
	}
	return false
}

// resolve validates rel, resolves the deepest existing ancestor and inspects
// the entry itself. Paths that leave the vault lexically return ErrOutsideVault;
// symbolic links whose target lies outside the vault are reported through the
// target flags so that operations which do not follow links (Delete, Move,
// Exists) can still handle the link itself.
func (v *Vault) resolve(rel string) (target, error) {
	clean, err := cleanRelative(rel)
	if err != nil {
		return target{}, err
	}
	if clean == "" {
		info, err := os.Lstat(v.realRoot)
		if err != nil {
			return target{}, fmt.Errorf("cannot inspect vault root: %w", err)
		}
		return target{rel: "", linkPath: v.realRoot, realPath: v.realRoot, info: info, exists: true}, nil
	}

	linkPath, err := v.resolveParent(clean)
	if err != nil {
		return target{}, err
	}
	t := target{rel: clean, linkPath: linkPath}

	info, err := os.Lstat(linkPath)
	if errors.Is(err, fs.ErrNotExist) {
		return t, nil
	}
	if err != nil {
		return target{}, fmt.Errorf("cannot inspect %q: %w", clean, err)
	}
	t.info = info
	t.exists = true

	if info.Mode()&fs.ModeSymlink != 0 {
		t.isSymlink = true
		real, err := filepath.EvalSymlinks(linkPath)
		if err != nil {
			t.broken = true
			return t, nil
		}
		if !isWithin(v.realRoot, real) {
			t.external = true
			return t, nil
		}
		t.realPath = real
		return t, nil
	}
	t.realPath = linkPath
	return t, nil
}

// resolveParent returns the absolute path of clean's parent directory (which
// must exist after resolving symlinks) joined with the final path element.
// Missing intermediate directories are allowed for Create with CreateParents;
// the deepest existing ancestor is resolved and verified to be inside the vault.
func (v *Vault) resolveParent(clean string) (string, error) {
	parent := path.Dir(clean)
	var segments []string
	if parent != "." && parent != "" {
		segments = strings.Split(parent, "/")
	}
	base := path.Base(clean)

	for i := len(segments); i >= 0; i-- {
		candidate := v.realRoot
		if i > 0 {
			candidate = filepath.Join(v.realRoot, filepath.FromSlash(strings.Join(segments[:i], "/")))
		}
		real, err := filepath.EvalSymlinks(candidate)
		if err != nil {
			continue
		}
		if !isWithin(v.realRoot, real) {
			return "", fmt.Errorf("%w: %q", ErrOutsideVault, clean)
		}
		result := real
		for _, segment := range segments[i:] {
			result = filepath.Join(result, segment)
		}
		result = filepath.Join(result, base)
		if !isWithin(v.realRoot, result) {
			return "", fmt.Errorf("%w: %q", ErrOutsideVault, clean)
		}
		return result, nil
	}
	// The vault root always exists, so this is only reachable if the root
	// itself became unavailable after Open.
	return "", fmt.Errorf("cannot resolve parent directory of %q: vault root is not accessible", clean)
}

// isWithin reports whether p is root itself or lies below root. Both paths
// must be absolute and cleaned. On Windows the comparison ignores case.
func isWithin(root, p string) bool {
	if runtime.GOOS == "windows" {
		root = strings.ToLower(root)
		p = strings.ToLower(p)
	}
	rel, err := filepath.Rel(root, p)
	if err != nil || filepath.IsAbs(rel) {
		return false
	}
	return rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)))
}
