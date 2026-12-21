//go:build linux

package service

// DefaultManager returns the Linux systemd service manager.
func DefaultManager() Manager {
	return NewLinuxManager()
}
