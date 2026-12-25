//go:build !windows

package filesystem

import "os"

// openDirectoryForProbe opens a directory for a read-only availability probe.
// On Unix an open directory does not prevent removal or renaming, so the
// standard open is sufficient.
func openDirectoryForProbe(dir string) (*os.File, error) {
	return os.Open(dir)
}
