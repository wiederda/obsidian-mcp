//go:build windows

package service

// DefaultManager returns the Windows Service Control Manager backend.
func DefaultManager() Manager {
	return NewWindowsManager()
}
