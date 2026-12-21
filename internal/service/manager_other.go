//go:build !windows && !linux

package service

import (
	"context"
	"errors"
)

var errUnsupported = errors.New("service management is only supported on Windows (SCM) and Linux (systemd); use `serve` or `stdio` on this platform")

type unsupportedManager struct{}

// DefaultManager returns a manager that reports a clear unsupported error.
func DefaultManager() Manager { return unsupportedManager{} }

func (unsupportedManager) Install(context.Context, InstallOptions) error { return errUnsupported }
func (unsupportedManager) Uninstall(context.Context) error               { return errUnsupported }
func (unsupportedManager) Status(context.Context) (Status, error) {
	return Status{}, errUnsupported
}
