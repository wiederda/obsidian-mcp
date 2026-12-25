//go:build windows

package filesystem

import "io/fs"

// stableFileInfo re-stats path through an open handle. On Windows os.Stat
// returns a fileStat that loads the volume serial number and file index
// lazily from the path when os.SameFile is called. If the path has been
// replaced in the meantime, that would compare the replacement with itself and
// accept a local directory at an unmounted NAS mountpoint. Opening the
// directory and calling File.Stat captures the identity eagerly instead.
func stableFileInfo(path string, info fs.FileInfo) fs.FileInfo {
	if path == "" {
		return info
	}
	f, err := openDirectoryForProbe(path)
	if err != nil {
		return info
	}
	defer f.Close()
	stable, err := f.Stat()
	if err != nil {
		return info
	}
	return stable
}
