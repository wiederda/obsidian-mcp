package main

import (
	"context"
	"time"
)

// watchStdioParent ties a client-launched STDIO server to its immediate
// parent. A closed input stream still ends the session independently.
func watchStdioParent(ctx context.Context) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithCancel(ctx)
	exited, release := parentExitCheck()
	if exited == nil {
		return ctx, cancel
	}
	go func() {
		defer release()
		ticker := time.NewTicker(500 * time.Millisecond)
		defer ticker.Stop()
		for {
			if exited() {
				cancel()
				return
			}
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
		}
	}()
	return ctx, cancel
}
