package mcp

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"path"
	"strconv"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/auth"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"obsidian-mcp/internal/core"
)

// Defaults for the Streamable HTTP transport.
const (
	// DefaultHTTPPath is the default MCP endpoint path.
	DefaultHTTPPath = "/mcp"
	// DefaultHTTPSessionTimeout closes idle MCP sessions after this period.
	DefaultHTTPSessionTimeout = 30 * time.Minute
	// DefaultHTTPShutdownTimeout bounds the graceful shutdown.
	DefaultHTTPShutdownTimeout = 10 * time.Second
	// DefaultHTTPReadHeaderTimeout bounds reading request headers.
	DefaultHTTPReadHeaderTimeout = 10 * time.Second
	// DefaultHTTPReadTimeout bounds reading the complete request including
	// its body. Response streaming (SSE) is not affected by this read limit.
	DefaultHTTPReadTimeout = 30 * time.Second
	// DefaultHTTPIdleTimeout closes idle keep-alive connections.
	DefaultHTTPIdleTimeout = 2 * time.Minute
	// DefaultHTTPMaxBodyBytes bounds a single request body (16 MiB).
	DefaultHTTPMaxBodyBytes = 16 << 20
	// DefaultHTTPMaxConcurrentRequests bounds simultaneously handled HTTP
	// requests, including long-lived event streams.
	DefaultHTTPMaxConcurrentRequests = 64
	// DefaultHTTPMaxHeaderBytes bounds the total size of request headers.
	DefaultHTTPMaxHeaderBytes = 1 << 20
)

// HTTPOptions configures the Streamable HTTP transport.
type HTTPOptions struct {
	// Address is the bind address, for example 127.0.0.1.
	Address string
	// Port is the TCP port. The value 0 asks the operating system for a free
	// port and is useful for tests; the CLI configuration requires 1-65535.
	Port int
	// Path is the MCP endpoint path. An empty value uses DefaultHTTPPath.
	Path string
	// AuthToken enables bearer-token authentication when non-empty. The token
	// is compared in constant time and never logged.
	AuthToken string
	// Logger receives diagnostics. A nil logger discards diagnostics.
	Logger *slog.Logger
	// SessionTimeout closes idle MCP sessions. Zero uses
	// DefaultHTTPSessionTimeout; a negative value disables idle cleanup.
	SessionTimeout time.Duration
	// ShutdownTimeout bounds the graceful shutdown. Zero uses
	// DefaultHTTPShutdownTimeout.
	ShutdownTimeout time.Duration
	// ReadHeaderTimeout bounds reading request headers. Zero uses
	// DefaultHTTPReadHeaderTimeout.
	ReadHeaderTimeout time.Duration
	// ReadTimeout bounds reading complete requests. Zero uses
	// DefaultHTTPReadTimeout.
	ReadTimeout time.Duration
	// IdleTimeout bounds idle keep-alive connections. Zero uses
	// DefaultHTTPIdleTimeout.
	IdleTimeout time.Duration
	// MaxBodyBytes bounds a single request body. Zero uses
	// DefaultHTTPMaxBodyBytes.
	MaxBodyBytes int64
	// MaxConcurrentRequests bounds concurrent request handling. Zero uses
	// DefaultHTTPMaxConcurrentRequests.
	MaxConcurrentRequests int
	// MaxHeaderBytes bounds request header bytes. Zero uses
	// DefaultHTTPMaxHeaderBytes.
	MaxHeaderBytes int
	// Listener, when non-nil, is used instead of opening a new TCP listener.
	// It is intended for tests and embedding; Address is still checked for
	// the loopback/authentication rule.
	Listener net.Listener
	// Ready, when non-nil, is called once after the listener has been opened
	// and the server is about to serve requests. Service integration uses it
	// to report a successful start to the operating system service manager.
	Ready func(net.Addr)
}

// NewHTTPHandler returns an http.Handler that serves the MCP Streamable HTTP
// transport for srv. The handler uses the SDK's session management, streaming,
// GET/DELETE and content negotiation; this package only wires the existing
// transport-independent server to it.
//
// When opts.AuthToken is non-empty, every request must carry a matching
// "Authorization: Bearer <token>" header. The token is never included in
// diagnostics.
func NewHTTPHandler(srv *sdk.Server, opts HTTPOptions) (http.Handler, error) {
	if srv == nil {
		return nil, errors.New("mcp: server must not be nil")
	}
	endpointPath := opts.Path
	if endpointPath == "" {
		endpointPath = DefaultHTTPPath
	}
	if err := validateHTTPPath(endpointPath); err != nil {
		return nil, err
	}
	logger := opts.Logger
	if logger == nil {
		logger = slog.New(slog.DiscardHandler)
	}
	sessionTimeout := opts.SessionTimeout
	if sessionTimeout == 0 {
		sessionTimeout = DefaultHTTPSessionTimeout
	}
	maxBody := opts.MaxBodyBytes
	if maxBody < 0 {
		return nil, errors.New("mcp: MaxBodyBytes must not be negative")
	}
	if maxBody == 0 {
		maxBody = DefaultHTTPMaxBodyBytes
	}
	maxConcurrent := opts.MaxConcurrentRequests
	if maxConcurrent < 0 {
		return nil, errors.New("mcp: MaxConcurrentRequests must not be negative")
	}
	if maxConcurrent == 0 {
		maxConcurrent = DefaultHTTPMaxConcurrentRequests
	}
	if opts.ReadTimeout < 0 || opts.IdleTimeout < 0 || opts.MaxHeaderBytes < 0 {
		return nil, errors.New("mcp: HTTP timeouts and header limits must not be negative")
	}

	streamable := sdk.NewStreamableHTTPHandler(
		func(*http.Request) *sdk.Server { return srv },
		&sdk.StreamableHTTPOptions{
			Logger:         sdkLogger(logger),
			SessionTimeout: sessionTimeout,
		},
	)

	protect := func(h http.Handler) http.Handler {
		if opts.AuthToken == "" {
			return h
		}
		verifier := func(_ context.Context, token string, _ *http.Request) (*auth.TokenInfo, error) {
			if !tokensEqual(token, opts.AuthToken) {
				return nil, auth.ErrInvalidToken
			}
			return &auth.TokenInfo{UserID: "obsidian-mcp"}, nil
		}
		return auth.RequireBearerToken(verifier, &auth.RequireBearerTokenOptions{
			// The configured token is a long-lived shared secret, not a
			// short-lived OAuth access token with an expiration claim.
			AllowMissingExpiration: true,
		})(h)
	}

	mux := http.NewServeMux()
	mux.Handle(endpointPath, protect(streamable))
	mux.Handle(core.HealthPath, protect(http.HandlerFunc(healthHandler(srv))))
	return limitHTTPHandler(mux, maxBody, maxConcurrent), nil
}

// limitHTTPHandler enforces the request body and concurrency bounds before
// requests reach the MCP transport. A full semaphore rejects with 503 rather
// than queueing unbounded work; an oversized body is rejected with 413 both
// for declared Content-Length and for chunked bodies. Flush passes through so
// long-lived SSE responses continue to stream.
func limitHTTPHandler(next http.Handler, maxBody int64, maxConcurrent int) http.Handler {
	sem := make(chan struct{}, maxConcurrent)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case sem <- struct{}{}:
			defer func() { <-sem }()
		default:
			w.Header().Set("Retry-After", "1")
			http.Error(w, "too many concurrent requests", http.StatusServiceUnavailable)
			return
		}
		if r.ContentLength > maxBody {
			http.Error(w, "request body too large", http.StatusRequestEntityTooLarge)
			return
		}
		lw := &limitResponseWriter{ResponseWriter: w, maxBody: maxBody}
		if r.Body != nil {
			r.Body = &limitedBody{ReadCloser: r.Body, remaining: maxBody, rw: lw}
		}
		next.ServeHTTP(lw, r)
	})
}

type limitedBody struct {
	io.ReadCloser
	remaining int64
	rw        *limitResponseWriter
}

func (b *limitedBody) Read(p []byte) (int, error) {
	if b.remaining < 0 {
		b.rw.exceeded = true
		return 0, &http.MaxBytesError{Limit: b.rw.maxBody}
	}
	if int64(len(p)) > b.remaining+1 {
		p = p[:b.remaining+1]
	}
	n, err := b.ReadCloser.Read(p)
	b.remaining -= int64(n)
	if b.remaining < 0 {
		// Reject the complete body rather than letting a handler act on a
		// silently truncated request.
		b.rw.exceeded = true
		return 0, &http.MaxBytesError{Limit: b.rw.maxBody}
	}
	return n, err
}

type limitResponseWriter struct {
	http.ResponseWriter
	maxBody     int64
	exceeded    bool
	wroteHeader bool
	suppressed  bool
}

func (w *limitResponseWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func (w *limitResponseWriter) WriteHeader(code int) {
	if w.wroteHeader {
		return
	}
	w.wroteHeader = true
	if w.exceeded {
		w.suppressed = true
		w.ResponseWriter.Header().Del("Content-Type")
		w.ResponseWriter.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.ResponseWriter.WriteHeader(http.StatusRequestEntityTooLarge)
		_, _ = w.ResponseWriter.Write([]byte("request body too large\n"))
		return
	}
	w.ResponseWriter.WriteHeader(code)
}

func (w *limitResponseWriter) Write(p []byte) (int, error) {
	if !w.wroteHeader {
		w.WriteHeader(http.StatusOK)
	}
	if w.suppressed {
		return len(p), nil
	}
	return w.ResponseWriter.Write(p)
}

func (w *limitResponseWriter) Flush() {
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

// healthHandler answers the local probe used by the Docker healthcheck. It
// reports whether the HTTP server itself is alive separately from the cached
// vault and SQLite availability: a temporarily unavailable vault or storage
// yields HTTP 200 with overall status "degraded" (so Docker does not restart
// a healthy process because of an external outage), while "ok" means all
// components are available. It does not touch the file system or expose
// application data. When bearer authentication is configured it is protected
// like the MCP endpoint.
func healthHandler(srv *sdk.Server) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.Header().Set("Allow", "GET, HEAD")
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		snapshot := statusOutput{
			Status: statusOK,
			Components: statusComponents{
				MCP:     componentAvailable,
				Vault:   componentUnavailable,
				Storage: componentUnavailable,
			},
			Message: "Status information is not available for this server.",
			Cause:   "server was not created by mcp.NewServer",
		}
		if provider, ok := statusProvider(srv); ok {
			snapshot = provider()
		}
		body, err := json.Marshal(snapshot)
		if err != nil {
			http.Error(w, "cannot encode health status", http.StatusInternalServerError)
			return
		}
		body = append(body, '\n')
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		if r.Method == http.MethodGet {
			_, _ = w.Write(body)
		}
	}
}

// ServeHTTP starts a Streamable HTTP server and blocks until ctx is cancelled
// or the listener fails. A cancelled context triggers a graceful shutdown;
// the SQLite connection and all sessions are released by the caller.
//
// For non-loopback bind addresses an authentication token is mandatory. This
// prevents an accidental unauthenticated network exposure; binding to a
// non-local interface without a token fails before the listener is opened.
func ServeHTTP(ctx context.Context, srv *sdk.Server, opts HTTPOptions) error {
	if opts.Address == "" {
		return errors.New("mcp: HTTP bind address must not be empty")
	}
	if !IsLoopbackAddress(opts.Address) && opts.AuthToken == "" {
		return fmt.Errorf("refusing to listen on non-loopback address %q without authentication; set server.auth.token_env and export the token", opts.Address)
	}

	handler, err := NewHTTPHandler(srv, opts)
	if err != nil {
		return err
	}

	logger := opts.Logger
	if logger == nil {
		logger = slog.New(slog.DiscardHandler)
	}
	addr := net.JoinHostPort(opts.Address, strconv.Itoa(opts.Port))
	listener := opts.Listener
	if listener == nil {
		listener, err = net.Listen("tcp", addr)
		if err != nil {
			return fmt.Errorf("cannot listen on %s: %w", addr, err)
		}
	}
	defer listener.Close()

	readHeaderTimeout := opts.ReadHeaderTimeout
	if readHeaderTimeout <= 0 {
		readHeaderTimeout = DefaultHTTPReadHeaderTimeout
	}
	readTimeout := opts.ReadTimeout
	if readTimeout <= 0 {
		readTimeout = DefaultHTTPReadTimeout
	}
	idleTimeout := opts.IdleTimeout
	if idleTimeout <= 0 {
		idleTimeout = DefaultHTTPIdleTimeout
	}
	maxHeaderBytes := opts.MaxHeaderBytes
	if maxHeaderBytes <= 0 {
		maxHeaderBytes = DefaultHTTPMaxHeaderBytes
	}
	httpServer := &http.Server{
		Handler:           handler,
		ReadHeaderTimeout: readHeaderTimeout,
		ReadTimeout:       readTimeout,
		IdleTimeout:       idleTimeout,
		MaxHeaderBytes:    maxHeaderBytes,
		// WriteTimeout is intentionally not set: Streamable HTTP uses
		// long-lived SSE responses that must stay open across requests.
	}

	logger.Info("MCP Streamable HTTP server listening",
		"address", listener.Addr().String(),
		"path", endpointPathOf(opts),
		"authentication", opts.AuthToken != "",
	)
	if opts.Ready != nil {
		opts.Ready(listener.Addr())
	}

	serveErr := make(chan error, 1)
	go func() { serveErr <- httpServer.Serve(listener) }()

	select {
	case err := <-serveErr:
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return err
	case <-ctx.Done():
		shutdownTimeout := opts.ShutdownTimeout
		if shutdownTimeout <= 0 {
			shutdownTimeout = DefaultHTTPShutdownTimeout
		}
		shutdownCtx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
		defer cancel()
		if err := httpServer.Shutdown(shutdownCtx); err != nil {
			// Long-lived SSE streams keep connections active. Force them
			// closed after the graceful period so no goroutine remains.
			logger.Warn("HTTP shutdown did not complete gracefully; closing connections", "error", err)
			_ = httpServer.Close()
		}
		if err := <-serveErr; err != nil && !errors.Is(err, http.ErrServerClosed) {
			return err
		}
		return nil
	}
}

// IsLoopbackAddress reports whether address is a loopback IP literal or
// "localhost". Other host names are treated as non-local even if they might
// resolve to loopback, so authentication is required conservatively.
func IsLoopbackAddress(address string) bool {
	if strings.EqualFold(address, "localhost") {
		return true
	}
	ip := net.ParseIP(address)
	return ip != nil && ip.IsLoopback()
}

func endpointPathOf(opts HTTPOptions) string {
	if opts.Path == "" {
		return DefaultHTTPPath
	}
	return opts.Path
}

// validateHTTPPath mirrors the configuration validation so the transport
// package is also safe when used directly.
func validateHTTPPath(p string) error {
	if p == "" {
		return errors.New("mcp: HTTP endpoint path must not be empty")
	}
	if !strings.HasPrefix(p, "/") {
		return fmt.Errorf("mcp: HTTP endpoint path %q must start with '/'", p)
	}
	if strings.ContainsAny(p, "?#\\{}") || strings.ContainsAny(p, " \t\r\n") || strings.ContainsRune(p, 0) {
		return fmt.Errorf("mcp: HTTP endpoint path %q contains unsupported characters", p)
	}
	if path.Clean(p) != p {
		return fmt.Errorf("mcp: HTTP endpoint path %q must not contain duplicate or trailing slashes", p)
	}
	if p == core.HealthPath {
		return fmt.Errorf("mcp: HTTP endpoint path %q is reserved for the health endpoint", p)
	}
	return nil
}

func tokensEqual(got, want string) bool {
	return subtle.ConstantTimeCompare([]byte(got), []byte(want)) == 1
}
