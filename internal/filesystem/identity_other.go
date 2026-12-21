//go:build !windows

package filesystem

import "io/fs"

// stableFileInfo returns info unchanged. On Unix os.Stat captures the device
// and inode eagerly, so os.SameFile keeps working after the path is replaced.
func stableFileInfo(_ string, info fs.FileInfo) fs.FileInfo {
	return info
}
