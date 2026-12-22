package mcp

import (
	"bytes"
	"log/slog"
	"strings"
	"testing"
)

func TestSDKLoggerSuppressesExpectedListenDisconnect(t *testing.T) {
	var buf bytes.Buffer
	logger := sdkLogger(slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug})))

	logger.Warn("failed to write response",
		"method", "subscriptions/listen",
		"id", "listen:0",
		"error", "connection is closing: EOF",
	)
	if got := buf.String(); got != "" {
		t.Fatalf("expected listen disconnect warning to be suppressed, got %q", got)
	}

	logger.Warn("failed to write response",
		"method", "tools/call",
		"id", "1",
		"error", "connection is closing: EOF",
	)
	if got := buf.String(); !strings.Contains(got, "method=tools/call") {
		t.Fatalf("warning for another method was not forwarded: %q", got)
	}
	buf.Reset()

	logger.Warn("failed to write response",
		"method", "subscriptions/listen",
		"id", "listen:1",
		"error", "write tcp 127.0.0.1:1234->127.0.0.1:5678: broken pipe",
	)
	if got := buf.String(); !strings.Contains(got, "broken pipe") {
		t.Fatalf("unexpected listen write error was not forwarded: %q", got)
	}
	buf.Reset()

	logger.Warn("unrelated SDK warning", "method", "subscriptions/listen", "error", "connection is closing: EOF")
	if got := buf.String(); !strings.Contains(got, "unrelated SDK warning") {
		t.Fatalf("unrelated warning was suppressed: %q", got)
	}
}

func TestSDKLoggerNil(t *testing.T) {
	if sdkLogger(nil) != nil {
		t.Fatal("sdkLogger(nil) must return nil")
	}
}
