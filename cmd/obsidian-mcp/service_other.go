//go:build !windows

package main

import "io"

// runServeAsPlatformService is a no-op outside Windows. On Linux systemd
// starts the ordinary `obsidian-mcp serve` process and stops it with SIGTERM,
// which the existing signal handling in main already maps to a clean shutdown.
func runServeAsPlatformService(args []string, stderr io.Writer) (bool, int) {
	return false, 0
}
