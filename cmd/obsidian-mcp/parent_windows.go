//go:build windows

package main

import (
	"os"

	"golang.org/x/sys/windows"
)

func parentExitCheck() (func() bool, func()) {
	pid := os.Getppid()
	if pid <= 0 {
		return nil, nil
	}
	// Retain the process handle so PID reuse cannot change the watched parent.
	handle, err := windows.OpenProcess(windows.SYNCHRONIZE, false, uint32(pid))
	if err != nil {
		return nil, nil
	}
	return func() bool {
		result, err := windows.WaitForSingleObject(handle, 0)
		return err == nil && result == windows.WAIT_OBJECT_0
	}, func() { _ = windows.CloseHandle(handle) }
}
