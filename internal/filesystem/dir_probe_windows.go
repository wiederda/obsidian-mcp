//go:build windows

package filesystem

import (
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/windows"
)

// openDirectoryForProbe opens a directory for a read-only availability probe
// with FILE_SHARE_DELETE. Go's os.Open does not grant delete sharing on
// Windows, so a directory handle opened by the periodic probe temporarily
// prevents removing or renaming that directory. Availability checks must not
// block a NAS unmount, a mountpoint cleanup, or restoring a displaced vault
// while the monitor is running.
func openDirectoryForProbe(dir string) (*os.File, error) {
	pathp, err := windows.UTF16PtrFromString(windowsExtendedPath(dir))
	if err != nil {
		return nil, &os.PathError{Op: "open", Path: dir, Err: err}
	}
	handle, err := windows.CreateFile(
		pathp,
		windows.GENERIC_READ,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE,
		nil,
		windows.OPEN_EXISTING,
		windows.FILE_FLAG_BACKUP_SEMANTICS,
		0,
	)
	if err != nil {
		return nil, &os.PathError{Op: "open", Path: dir, Err: err}
	}
	return os.NewFile(uintptr(handle), dir), nil
}

// windowsExtendedPath converts an absolute path to the extended-length form
// accepted by CreateFile, matching the long-path handling of the os package.
func windowsExtendedPath(path string) string {
	if strings.HasPrefix(path, `\\?\`) ||
		strings.HasPrefix(path, `\??\`) ||
		strings.HasPrefix(path, `\\.\`) {
		return path
	}
	if abs, err := filepath.Abs(path); err == nil {
		path = abs
	}
	if strings.HasPrefix(path, `\\`) {
		return `\\?\UNC\` + strings.TrimPrefix(path, `\\`)
	}
	return `\\?\` + path
}
