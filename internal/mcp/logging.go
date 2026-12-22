package mcp

import (
	"context"
	"log/slog"
	"strings"
)

// sdkLogger wraps logger for the MCP SDK so expected client disconnects on
// long-lived subscriptions/listen streams do not flood the log. The SDK logs
// a failed response write at WARN when a client closes such a stream while the
// server is still finishing the request; a closing connection is normal client
// behavior, not a server failure. All other SDK diagnostics pass through.
func sdkLogger(logger *slog.Logger) *slog.Logger {
	if logger == nil {
		return nil
	}
	return slog.New(&sdkLogHandler{next: logger.Handler()})
}

type sdkLogHandler struct {
	next slog.Handler
}

func (h *sdkLogHandler) Enabled(ctx context.Context, level slog.Level) bool {
	return h.next.Enabled(ctx, level)
}

func (h *sdkLogHandler) Handle(ctx context.Context, r slog.Record) error {
	if isExpectedListenDisconnect(r) {
		return nil
	}
	return h.next.Handle(ctx, r)
}

func (h *sdkLogHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	return &sdkLogHandler{next: h.next.WithAttrs(attrs)}
}

func (h *sdkLogHandler) WithGroup(name string) slog.Handler {
	return &sdkLogHandler{next: h.next.WithGroup(name)}
}

func isExpectedListenDisconnect(r slog.Record) bool {
	if r.Message != "failed to write response" {
		return false
	}
	var method, errText string
	r.Attrs(func(a slog.Attr) bool {
		switch a.Key {
		case "method":
			method = a.Value.String()
		case "error":
			errText = a.Value.String()
		}
		return true
	})
	return method == "subscriptions/listen" && strings.Contains(errText, "connection is closing")
}
