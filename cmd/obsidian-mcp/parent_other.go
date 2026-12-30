//go:build !windows

package main

import "os"

func parentExitCheck() (func() bool, func()) {
	pid := os.Getppid()
	if pid <= 0 {
		return nil, nil
	}
	// On Unix a child is reparented when its parent exits.
	return func() bool { return os.Getppid() != pid }, func() {}
}
