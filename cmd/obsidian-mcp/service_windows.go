//go:build windows

package main

import (
	"context"
	"fmt"
	"io"
	"net"
	"sync"
	"time"

	"golang.org/x/sys/windows/svc"

	"obsidian-mcp/internal/core"
	"obsidian-mcp/internal/service"
)

// runServeAsPlatformService detects whether the process was started by the
// Windows Service Control Manager. If so, it connects to the SCM and executes
// the existing serve implementation inside the service process; manual
// `obsidian-mcp serve` invocations are left untouched.
func runServeAsPlatformService(args []string, stderr io.Writer) (handled bool, code int) {
	isService, err := svc.IsWindowsService()
	if err != nil || !isService {
		return false, 0
	}
	handler := &windowsServiceHandler{stderr: stderr}
	if err := svc.Run(service.Name, handler); err != nil {
		fmt.Fprintf(stderr, "%s: Windows service dispatcher failed: %v\n", core.Name, err)
		return true, exitError
	}
	if handler.exitCode != 0 {
		return true, exitError
	}
	return true, exitOK
}

// windowsServiceHandler adapts the existing HTTP serve implementation to the
// Windows SCM handler interface. It reports StartPending, Running and
// StopPending accurately and maps SCM Stop/Shutdown to context cancellation so
// the graceful HTTP shutdown from Auftrag 7 runs unchanged.
type windowsServiceHandler struct {
	stderr   io.Writer
	exitCode uint32
}

func (h *windowsServiceHandler) Execute(args []string, r <-chan svc.ChangeRequest, s chan<- svc.Status) (bool, uint32) {
	const accepts = svc.AcceptStop | svc.AcceptShutdown
	s <- svc.Status{State: svc.StartPending, WaitHint: 30000}

	if len(args) < 1 {
		h.exitCode = 1
		return true, h.exitCode
	}
	configPath, err := parseServeServiceArgs(args[1:])
	if err != nil {
		fmt.Fprintf(h.stderr, "%s: invalid Windows service arguments: %v\n", core.Name, err)
		h.exitCode = 1
		return true, h.exitCode
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	ready := make(chan struct{})
	var readyOnce sync.Once
	done := make(chan int, 1)
	go func() {
		done <- runServeWithConfig(ctx, configPath, h.stderr, true, func(net.Addr) {
			readyOnce.Do(func() { close(ready) })
		})
	}()

	select {
	case <-ready:
	case code := <-done:
		h.exitCode = uint32(code)
		if h.exitCode == 0 {
			h.exitCode = 1
		}
		return true, h.exitCode
	case <-time.After(30 * time.Second):
		fmt.Fprintf(h.stderr, "%s: HTTP server did not become ready within 30s\n", core.Name)
		cancel()
		select {
		case <-done:
		case <-time.After(15 * time.Second):
		}
		h.exitCode = 1
		return true, h.exitCode
	}

	s <- svc.Status{State: svc.Running, Accepts: accepts}

	for {
		select {
		case req := <-r:
			switch req.Cmd {
			case svc.Interrogate:
				s <- svc.Status{State: svc.Running, Accepts: accepts}
			case svc.Stop, svc.Shutdown:
				s <- svc.Status{State: svc.StopPending, WaitHint: 20000}
				cancel()
				select {
				case code := <-done:
					if code != exitOK {
						h.exitCode = 1
						return true, 1
					}
					return true, 0
				case <-time.After(60 * time.Second):
					fmt.Fprintf(h.stderr, "%s: HTTP server did not stop within 60s\n", core.Name)
					h.exitCode = 1
					return true, 1
				}
			}
		case code := <-done:
			h.exitCode = uint32(code)
			if h.exitCode == 0 {
				h.exitCode = 1
			}
			return true, h.exitCode
		}
	}
}
