package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"obsidian-mcp/internal/core"
	"obsidian-mcp/internal/feedback"
	"obsidian-mcp/internal/filesystem"
	"obsidian-mcp/internal/search"
	"obsidian-mcp/internal/storage"
)

// headerTransport adds fixed headers (for example Authorization) to every
// request made by an SDK HTTP client.
type headerTransport struct {
	base   http.RoundTripper
	header http.Header
}

func (t *headerTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	clone := req.Clone(req.Context())
	for k, values := range t.header {
		clone.Header[k] = append([]string(nil), values...)
	}
	base := t.base
	if base == nil {
		base = http.DefaultTransport
	}
	return base.RoundTrip(clone)
}

func newHTTPFixture(t *testing.T, token string) *fixture {
	t.Helper()
	root := t.TempDir()
	vault, err := filesystem.Open(root)
	if err != nil {
		t.Fatalf("filesystem.Open: %v", err)
	}
	store, err := storage.Open(filepath.Join(t.TempDir(), "feedback.db"))
	if err != nil {
		t.Fatalf("storage.Open: %v", err)
	}
	fb := feedback.New(store)
	server := NewServer(vault, Options{Feedback: fb})
	handler, err := NewHTTPHandler(server, HTTPOptions{AuthToken: token})
	if err != nil {
		store.Close()
		t.Fatalf("NewHTTPHandler: %v", err)
	}
	ts := httptest.NewServer(handler)

	httpClient := &http.Client{}
	if token != "" {
		httpClient.Transport = &headerTransport{
			header: http.Header{"Authorization": {"Bearer " + token}},
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	client := sdk.NewClient(&sdk.Implementation{Name: "obsidian-mcp-http-test", Version: "1.0.0"}, nil)
	session, err := client.Connect(ctx, &sdk.StreamableClientTransport{
		Endpoint:   ts.URL + DefaultHTTPPath,
		HTTPClient: httpClient,
	}, nil)
	if err != nil {
		cancel()
		ts.Close()
		store.Close()
		t.Fatalf("connect over Streamable HTTP: %v", err)
	}

	f := &fixture{t: t, root: root, vault: vault, store: store, feedback: fb, session: session}
	t.Cleanup(func() {
		session.Close()
		cancel()
		ts.Close()
		if err := store.Close(); err != nil {
			t.Errorf("store.Close: %v", err)
		}
	})
	return f
}

func TestHTTPTransportProvidesSameTools(t *testing.T) {
	f := newHTTPFixture(t, "")

	tools, err := f.session.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatalf("ListTools: %v", err)
	}
	var names []string
	for _, tool := range tools.Tools {
		names = append(names, tool.Name)
	}
	want := []string{
		"vault_list", "vault_tree", "vault_read", "vault_create", "vault_update",
		"vault_append", "vault_move", "vault_delete", "vault_search", "vault_feedback",
		"vault_status",
	}
	gotSet := map[string]bool{}
	for _, name := range names {
		gotSet[name] = true
	}
	for _, name := range want {
		if !gotSet[name] {
			t.Errorf("HTTP tool list is missing %q (got %v)", name, names)
		}
	}
	if len(names) != len(want) {
		t.Errorf("HTTP tool count = %d, want %d (%v)", len(names), len(want), names)
	}

	// Call every existing tool over HTTP.
	f.callOK("vault_create", map[string]any{"path": "notes/a.md", "content": "# A\n\nGemeinsamer Begriff\n", "create_parents": true})
	f.callOK("vault_create", map[string]any{"path": "notes/b.md", "content": "# B\n\nGemeinsamer Begriff\n", "create_parents": true})
	f.callOK("vault_list", map[string]any{"path": "notes"})
	f.callOK("vault_tree", map[string]any{"path": "notes"})
	read := decodeStructured[struct {
		Content  string `json:"content"`
		Revision string `json:"revision"`
	}](t, f.callOK("vault_read", map[string]any{"path": "notes/a.md"}))
	if read.Revision == "" || !strings.Contains(read.Content, "Gemeinsamer") {
		t.Fatalf("vault_read over HTTP returned %+v", read)
	}
	f.callOK("vault_update", map[string]any{
		"path": "notes/a.md", "content": "# A\n\nGemeinsamer Begriff, aktualisiert\n", "expect_revision": read.Revision,
	})
	f.callOK("vault_append", map[string]any{"path": "notes/a.md", "content": "Anhang\n"})
	f.callOK("vault_move", map[string]any{"from": "notes/b.md", "to": "notes/c.md"})

	found := decodeStructured[search.Response](t, f.callOK("vault_search", map[string]any{"query": "Gemeinsamer"}))
	if len(found.Results) != 2 {
		t.Fatalf("search over HTTP returned %d results, want 2", len(found.Results))
	}
	resultC := resultByPath(t, found, "notes/c.md")
	fb := decodeStructured[feedbackOutput](t, f.callOK("vault_feedback", feedbackArgs(found.SearchID, resultC, "useful", "hilfreich")))
	if fb.FeedbackID <= 0 || fb.Path != "notes/c.md" || fb.Rating != "useful" {
		t.Errorf("vault_feedback over HTTP returned %+v", fb)
	}

	f.callOK("vault_delete", map[string]any{"path": "notes/c.md"})
	if f.exists("notes/c.md") {
		t.Error("vault_delete over HTTP did not delete notes/c.md")
	}
	f.callOK("vault_status", map[string]any{})

	// The filesystem security boundary is unchanged over HTTP.
	message := f.callError("vault_read", map[string]any{"path": "../outside.md"}, codeInvalidPath)
	if strings.Contains(message, f.root) {
		t.Errorf("HTTP tool error leaked an absolute path: %q", message)
	}
}

func TestHTTPAuth(t *testing.T) {
	const token = "test-secret-token"
	f := newHTTPFixture(t, token)
	f.write("notes/a.md", "# A\n")
	f.callOK("vault_list", map[string]any{})

	ts := httptest.NewServer(mustHTTPHandler(t, token))
	defer ts.Close()

	// Missing and wrong credentials are rejected with 401 and do not reveal
	// the configured token.
	for _, header := range []string{"", "Bearer wrong-token", "Basic " + token} {
		req, err := http.NewRequest(http.MethodPost, ts.URL+DefaultHTTPPath, strings.NewReader(initializeBody))
		if err != nil {
			t.Fatalf("NewRequest: %v", err)
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json, text/event-stream")
		if header != "" {
			req.Header.Set("Authorization", header)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("unauthenticated request: %v", err)
		}
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != http.StatusUnauthorized {
			t.Errorf("Authorization %q: status = %d, want 401 (body %s)", header, resp.StatusCode, body)
		}
		if strings.Contains(string(body), token) {
			t.Errorf("401 response leaked the configured token: %s", body)
		}
	}

	// A valid bearer token is accepted.
	resp, body := rawInitialize(t, ts.URL+DefaultHTTPPath, token)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("authenticated initialize status = %d, want 200 (body %s)", resp.StatusCode, body)
	}
	if resp.Header.Get("Mcp-Session-Id") == "" {
		t.Error("authenticated initialize response has no Mcp-Session-Id")
	}

	// An SDK client with a wrong token cannot connect; one with the right
	// token can (covered by newHTTPFixture above).
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	client := sdk.NewClient(&sdk.Implementation{Name: "wrong-token-client", Version: "1.0.0"}, nil)
	_, err := client.Connect(ctx, &sdk.StreamableClientTransport{
		Endpoint: ts.URL + DefaultHTTPPath,
		HTTPClient: &http.Client{Transport: &headerTransport{
			header: http.Header{"Authorization": {"Bearer definitely-wrong"}},
		}},
	}, nil)
	if err == nil {
		t.Fatal("SDK client connected with a wrong bearer token")
	}
	if strings.Contains(err.Error(), token) {
		t.Errorf("connection error leaked the configured token: %v", err)
	}
}

func TestHTTPPathIsConfigurableAndUnknownPathsAre404(t *testing.T) {
	root := t.TempDir()
	vault, err := filesystem.Open(root)
	if err != nil {
		t.Fatalf("filesystem.Open: %v", err)
	}
	server := NewServer(vault, Options{})
	handler, err := NewHTTPHandler(server, HTTPOptions{Path: "/custom/rpc"})
	if err != nil {
		t.Fatalf("NewHTTPHandler: %v", err)
	}
	ts := httptest.NewServer(handler)
	defer ts.Close()

	for _, endpoint := range []string{"/mcp", "/custom/rpc/extra", "/"} {
		resp, err := http.Get(ts.URL + endpoint)
		if err != nil {
			t.Fatalf("GET %s: %v", endpoint, err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusNotFound {
			t.Errorf("GET %s status = %d, want 404", endpoint, resp.StatusCode)
		}
	}

	resp, body := rawInitialize(t, ts.URL+"/custom/rpc", "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("initialize on configured path status = %d, want 200 (body %s)", resp.StatusCode, body)
	}
}

func TestHTTPStreamableProtocolBehavior(t *testing.T) {
	ts := httptest.NewServer(mustHTTPHandler(t, ""))
	defer ts.Close()
	endpoint := ts.URL + DefaultHTTPPath

	// POST initialize creates a session.
	resp, body := rawInitialize(t, endpoint, "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("initialize status = %d, want 200 (body %s)", resp.StatusCode, body)
	}
	sessionID := resp.Header.Get("Mcp-Session-Id")
	if sessionID == "" {
		t.Fatal("initialize response has no Mcp-Session-Id header")
	}
	if !strings.Contains(string(body), "serverInfo") || !strings.Contains(string(body), "protocolVersion") {
		t.Errorf("initialize body does not contain an MCP initialize result:\n%s", body)
	}

	// GET opens the standalone SSE stream for the session.
	getCtx, cancelGet := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancelGet()
	getReq, err := http.NewRequestWithContext(getCtx, http.MethodGet, endpoint, nil)
	if err != nil {
		t.Fatalf("GET request: %v", err)
	}
	getReq.Header.Set("Mcp-Session-Id", sessionID)
	getReq.Header.Set("Accept", "text/event-stream")
	getResp, err := http.DefaultClient.Do(getReq)
	if err != nil {
		t.Fatalf("GET standalone SSE stream: %v", err)
	}
	if getResp.StatusCode != http.StatusOK {
		t.Errorf("GET status = %d, want 200", getResp.StatusCode)
	}
	if ct := getResp.Header.Get("Content-Type"); !strings.HasPrefix(ct, "text/event-stream") {
		t.Errorf("GET Content-Type = %q, want text/event-stream", ct)
	}
	getResp.Body.Close()
	cancelGet()

	// DELETE terminates the session and a later request with the same ID is
	// rejected as unknown.
	delReq, err := http.NewRequest(http.MethodDelete, endpoint, nil)
	if err != nil {
		t.Fatalf("DELETE request: %v", err)
	}
	delReq.Header.Set("Mcp-Session-Id", sessionID)
	delResp, err := http.DefaultClient.Do(delReq)
	if err != nil {
		t.Fatalf("DELETE: %v", err)
	}
	delResp.Body.Close()
	if delResp.StatusCode != http.StatusNoContent {
		t.Errorf("DELETE status = %d, want 204", delResp.StatusCode)
	}

	unknownReq, err := http.NewRequest(http.MethodPost, endpoint, strings.NewReader(`{"jsonrpc":"2.0","id":2,"method":"ping"}`))
	if err != nil {
		t.Fatalf("unknown-session request: %v", err)
	}
	unknownReq.Header.Set("Content-Type", "application/json")
	unknownReq.Header.Set("Accept", "application/json, text/event-stream")
	unknownReq.Header.Set("Mcp-Session-Id", sessionID)
	unknownResp, err := http.DefaultClient.Do(unknownReq)
	if err != nil {
		t.Fatalf("unknown-session POST: %v", err)
	}
	unknownResp.Body.Close()
	if unknownResp.StatusCode != http.StatusNotFound {
		t.Errorf("POST with terminated session status = %d, want 404", unknownResp.StatusCode)
	}

	// Protocol errors are reported with HTTP status codes and do not stop the
	// server.
	badRequests := []struct {
		name        string
		contentType string
		accept      string
		body        string
		wantStatus  int
	}{
		{"wrong content type", "text/plain", "application/json, text/event-stream", initializeBody, http.StatusUnsupportedMediaType},
		{"missing stream accept", "application/json", "application/json", initializeBody, http.StatusBadRequest},
		{"malformed JSON", "application/json", "application/json, text/event-stream", `{"jsonrpc":`, http.StatusBadRequest},
		{"missing session GET", "text/plain", "text/event-stream", "", http.StatusBadRequest},
	}
	for _, tc := range badRequests {
		t.Run(tc.name, func(t *testing.T) {
			method := http.MethodPost
			if tc.body == "" && strings.Contains(tc.name, "GET") {
				method = http.MethodGet
			}
			req, err := http.NewRequest(method, endpoint, strings.NewReader(tc.body))
			if err != nil {
				t.Fatalf("NewRequest: %v", err)
			}
			if tc.contentType != "" {
				req.Header.Set("Content-Type", tc.contentType)
			}
			if tc.accept != "" {
				req.Header.Set("Accept", tc.accept)
			}
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatalf("bad request: %v", err)
			}
			io.Copy(io.Discard, resp.Body)
			resp.Body.Close()
			if resp.StatusCode != tc.wantStatus {
				t.Errorf("status = %d, want %d", resp.StatusCode, tc.wantStatus)
			}
		})
	}

	// The server still answers after all those errors.
	resp, body = rawInitialize(t, endpoint, "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("server stopped answering after protocol errors: status %d, body %s", resp.StatusCode, body)
	}
}

func TestHTTPMultipleClientsAndConcurrentAccess(t *testing.T) {
	root := t.TempDir()
	vault, err := filesystem.Open(root)
	if err != nil {
		t.Fatalf("filesystem.Open: %v", err)
	}
	store, err := storage.Open(filepath.Join(t.TempDir(), "feedback.db"))
	if err != nil {
		t.Fatalf("storage.Open: %v", err)
	}
	defer store.Close()
	server := NewServer(vault, Options{Feedback: feedback.New(store)})
	handler, err := NewHTTPHandler(server, HTTPOptions{})
	if err != nil {
		t.Fatalf("NewHTTPHandler: %v", err)
	}
	ts := httptest.NewServer(handler)
	defer ts.Close()

	const clients = 6
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	type clientFixture struct {
		session *sdk.ClientSession
		close   func()
	}
	clientsList := make([]*clientFixture, clients)
	for i := 0; i < clients; i++ {
		c := sdk.NewClient(&sdk.Implementation{Name: fmt.Sprintf("client-%d", i), Version: "1.0.0"}, nil)
		session, err := c.Connect(ctx, &sdk.StreamableClientTransport{Endpoint: ts.URL + DefaultHTTPPath}, nil)
		if err != nil {
			t.Fatalf("client %d connect: %v", i, err)
		}
		clientsList[i] = &clientFixture{session: session, close: func() { session.Close() }}
	}
	defer func() {
		for _, c := range clientsList {
			c.close()
		}
	}()

	var wg sync.WaitGroup
	errCh := make(chan error, clients*8)
	for i, c := range clientsList {
		wg.Add(1)
		go func(i int, session *sdk.ClientSession) {
			defer wg.Done()
			name := fmt.Sprintf("client-%d.md", i)
			if _, err := session.CallTool(ctx, &sdk.CallToolParams{
				Name:      "vault_create",
				Arguments: map[string]any{"path": name, "content": fmt.Sprintf("# Client %d\n\nGemeinsamer Begriff\n", i)},
			}); err != nil {
				errCh <- fmt.Errorf("client %d create: %w", i, err)
				return
			}
			res, err := session.CallTool(ctx, &sdk.CallToolParams{
				Name:      "vault_read",
				Arguments: map[string]any{"path": name},
			})
			if err != nil {
				errCh <- fmt.Errorf("client %d read: %w", i, err)
				return
			}
			if res.IsError {
				errCh <- fmt.Errorf("client %d read tool error: %s", i, toolResultText(res))
				return
			}
			for j := 0; j < 3; j++ {
				res, err := session.CallTool(ctx, &sdk.CallToolParams{
					Name:      "vault_search",
					Arguments: map[string]any{"query": "Gemeinsamer"},
				})
				if err != nil {
					errCh <- fmt.Errorf("client %d search: %w", i, err)
					return
				}
				if res.IsError {
					errCh <- fmt.Errorf("client %d search tool error: %s", i, toolResultText(res))
					return
				}
			}
		}(i, c.session)
	}

	// One client's invalid request must not affect the others.
	wg.Add(1)
	go func() {
		defer wg.Done()
		res, err := clientsList[0].session.CallTool(ctx, &sdk.CallToolParams{
			Name:      "vault_read",
			Arguments: map[string]any{"path": "../outside.md"},
		})
		if err != nil {
			errCh <- fmt.Errorf("invalid call transport error: %w", err)
			return
		}
		if !res.IsError {
			errCh <- fmt.Errorf("invalid vault_read over HTTP succeeded")
		}
	}()
	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Errorf("concurrent HTTP client failed: %v", err)
	}

	for i := 0; i < clients; i++ {
		name := fmt.Sprintf("client-%d.md", i)
		if _, err := os.Stat(filepath.Join(root, name)); err != nil {
			t.Errorf("file created by client %d is missing: %v", i, err)
		}
	}
}

func TestServeHTTPShutdownWithActiveStream(t *testing.T) {
	root := t.TempDir()
	vault, err := filesystem.Open(root)
	if err != nil {
		t.Fatalf("filesystem.Open: %v", err)
	}
	store, err := storage.Open(filepath.Join(t.TempDir(), "feedback.db"))
	if err != nil {
		t.Fatalf("storage.Open: %v", err)
	}
	defer store.Close()
	server := NewServer(vault, Options{Feedback: feedback.New(store)})

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	addr := ln.Addr().String()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		done <- ServeHTTP(ctx, server, HTTPOptions{
			Address:         "127.0.0.1",
			Port:            0,
			Listener:        ln,
			ShutdownTimeout: 200 * time.Millisecond,
		})
	}()

	endpoint := "http://" + addr + DefaultHTTPPath
	// Wait until the HTTP server accepts requests.
	deadline := time.Now().Add(5 * time.Second)
	var status int
	var body []byte
	var sessionID string
	for {
		req, reqErr := http.NewRequest(http.MethodPost, endpoint, strings.NewReader(initializeBody))
		if reqErr == nil {
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Accept", "application/json, text/event-stream")
			resp, doErr := http.DefaultClient.Do(req)
			if doErr == nil {
				body, _ = io.ReadAll(resp.Body)
				resp.Body.Close()
				status = resp.StatusCode
				sessionID = resp.Header.Get("Mcp-Session-Id")
				if status == http.StatusOK {
					break
				}
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("server did not start: status=%d body=%s", status, body)
		}
		time.Sleep(20 * time.Millisecond)
	}
	if sessionID == "" {
		t.Fatal("initialize response has no session ID")
	}

	// Open a long-lived standalone SSE stream, which keeps an HTTP request
	// active during shutdown.
	sseCtx, cancelSSE := context.WithCancel(context.Background())
	defer cancelSSE()
	sseReq, err := http.NewRequestWithContext(sseCtx, http.MethodGet, endpoint, nil)
	if err != nil {
		t.Fatalf("SSE request: %v", err)
	}
	sseReq.Header.Set("Mcp-Session-Id", sessionID)
	sseReq.Header.Set("Accept", "text/event-stream")
	sseResp, err := http.DefaultClient.Do(sseReq)
	if err != nil {
		t.Fatalf("open SSE stream: %v", err)
	}
	defer sseResp.Body.Close()
	if sseResp.StatusCode != http.StatusOK {
		t.Fatalf("SSE status = %d, want 200", sseResp.StatusCode)
	}

	start := time.Now()
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Errorf("ServeHTTP shutdown error = %v, want nil", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("ServeHTTP did not stop with an active SSE stream")
	}
	if elapsed := time.Since(start); elapsed > 3*time.Second {
		t.Errorf("shutdown with active stream took %v, want a bounded shutdown", elapsed)
	}
	cancelSSE()

	// The listener is closed, so new connections are refused.
	if conn, err := net.DialTimeout("tcp", addr, 200*time.Millisecond); err == nil {
		conn.Close()
		t.Error("listener still accepts connections after shutdown")
	}
}

func TestHTTPHandlerValidationAndLoopbackDetection(t *testing.T) {
	root := t.TempDir()
	vault, err := filesystem.Open(root)
	if err != nil {
		t.Fatalf("filesystem.Open: %v", err)
	}
	server := NewServer(vault, Options{})

	if _, err := NewHTTPHandler(nil, HTTPOptions{}); err == nil {
		t.Error("NewHTTPHandler accepted a nil server")
	}
	for _, p := range []string{"mcp", "/mcp/", "//mcp", "/mcp?x=1", "/mcp\\x", "/mcp x"} {
		if _, err := NewHTTPHandler(server, HTTPOptions{Path: p}); err == nil {
			t.Errorf("NewHTTPHandler accepted invalid path %q", p)
		}
	}
	if _, err := NewHTTPHandler(server, HTTPOptions{Path: "/ok"}); err != nil {
		t.Errorf("NewHTTPHandler rejected valid path: %v", err)
	}
	invalidOptions := []HTTPOptions{
		{MaxBodyBytes: -1},
		{MaxConcurrentRequests: -1},
		{ReadTimeout: -1},
		{IdleTimeout: -1},
		{MaxHeaderBytes: -1},
	}
	for _, opts := range invalidOptions {
		if _, err := NewHTTPHandler(server, opts); err == nil {
			t.Errorf("NewHTTPHandler accepted negative limit option %+v", opts)
		}
	}

	// A non-loopback bind without a token must fail before listening.
	err = ServeHTTP(context.Background(), server, HTTPOptions{Address: "0.0.0.0", Port: 0})
	if err == nil || !strings.Contains(err.Error(), "authentication") {
		t.Errorf("ServeHTTP on 0.0.0.0 without auth error = %v, want authentication error", err)
	}
	err = ServeHTTP(context.Background(), server, HTTPOptions{Address: "192.0.2.10", Port: 0})
	if err == nil || !strings.Contains(err.Error(), "authentication") {
		t.Errorf("ServeHTTP on non-loopback IP without auth error = %v, want authentication error", err)
	}
	err = ServeHTTP(context.Background(), server, HTTPOptions{Address: "", Port: 0})
	if err == nil {
		t.Error("ServeHTTP accepted an empty bind address")
	}

	for _, address := range []string{"127.0.0.1", "127.0.0.2", "::1", "localhost", "LOCALHOST"} {
		if !IsLoopbackAddress(address) {
			t.Errorf("IsLoopbackAddress(%q) = false, want true", address)
		}
	}
	for _, address := range []string{"", "0.0.0.0", "::", "192.168.1.10", "example.com", "localhost.example.com"} {
		if IsLoopbackAddress(address) {
			t.Errorf("IsLoopbackAddress(%q) = true, want false", address)
		}
	}
}

const initializeBody = `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-11-25","capabilities":{},"clientInfo":{"name":"http-test","version":"1.0.0"}}}`

func mustHTTPHandler(t *testing.T, token string) http.Handler {
	t.Helper()
	root := t.TempDir()
	vault, err := filesystem.Open(root)
	if err != nil {
		t.Fatalf("filesystem.Open: %v", err)
	}
	store, err := storage.Open(filepath.Join(t.TempDir(), "feedback.db"))
	if err != nil {
		t.Fatalf("storage.Open: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	server := NewServer(vault, Options{Feedback: feedback.New(store)})
	handler, err := NewHTTPHandler(server, HTTPOptions{AuthToken: token})
	if err != nil {
		t.Fatalf("NewHTTPHandler: %v", err)
	}
	return handler
}

func rawInitialize(t *testing.T, endpoint, token string) (*http.Response, []byte) {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, endpoint, strings.NewReader(initializeBody))
	if err != nil {
		t.Fatalf("NewRequest: %v", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("POST initialize: %v", err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read initialize response: %v", err)
	}
	return resp, body
}

func TestHTTPRawInitializeResponseIsValidJSONRPC(t *testing.T) {
	ts := httptest.NewServer(mustHTTPHandler(t, ""))
	defer ts.Close()
	resp, body := rawInitialize(t, ts.URL+DefaultHTTPPath, "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("initialize status = %d, want 200", resp.StatusCode)
	}
	// The default response is an SSE stream; extract the JSON payload from
	// its data line and verify that it is a JSON-RPC response.
	var payload string
	for _, line := range strings.Split(string(body), "\n") {
		if strings.HasPrefix(line, "data:") {
			payload = strings.TrimSpace(strings.TrimPrefix(line, "data:"))
			break
		}
	}
	if payload == "" {
		t.Fatalf("initialize response contains no SSE data line:\n%s", body)
	}
	var msg struct {
		JSONRPC string          `json:"jsonrpc"`
		ID      json.RawMessage `json:"id"`
		Result  struct {
			ProtocolVersion string `json:"protocolVersion"`
		} `json:"result"`
	}
	if err := json.Unmarshal([]byte(payload), &msg); err != nil {
		t.Fatalf("initialize SSE payload is not JSON: %v\n%s", err, payload)
	}
	if msg.JSONRPC != "2.0" || msg.Result.ProtocolVersion == "" {
		t.Errorf("initialize response = %+v, want JSON-RPC 2.0 initialize result", msg)
	}
}

func TestHTTPHealthEndpoint(t *testing.T) {
	const token = "health-secret-token"

	// Without authentication configured, GET and HEAD answer 200 and the
	// response contains no application data. Other methods are rejected.
	ts := httptest.NewServer(mustHTTPHandler(t, ""))
	defer ts.Close()
	resp, err := http.Get(ts.URL + core.HealthPath)
	if err != nil {
		t.Fatalf("GET health: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET health status = %d, want 200 (body %s)", resp.StatusCode, body)
	}
	var health struct {
		Status     string            `json:"status"`
		Components map[string]string `json:"components"`
	}
	if err := json.Unmarshal(body, &health); err != nil {
		t.Fatalf("health body is not JSON: %v (%s)", err, body)
	}
	if health.Status != "ok" || health.Components["mcp"] != "available" ||
		health.Components["vault"] != "available" || health.Components["storage"] != "available" {
		t.Errorf("health body = %s, want status ok and all components available", body)
	}
	headResp, err := http.Head(ts.URL + core.HealthPath)
	if err != nil {
		t.Fatalf("HEAD health: %v", err)
	}
	headBody, _ := io.ReadAll(headResp.Body)
	headResp.Body.Close()
	if headResp.StatusCode != http.StatusOK || len(headBody) != 0 {
		t.Errorf("HEAD health = %d body %q, want 200 and empty body", headResp.StatusCode, headBody)
	}
	postResp, err := http.Post(ts.URL+core.HealthPath, "application/json", strings.NewReader(`{}`))
	if err != nil {
		t.Fatalf("POST health: %v", err)
	}
	postResp.Body.Close()
	if postResp.StatusCode != http.StatusMethodNotAllowed {
		t.Errorf("POST health status = %d, want 405", postResp.StatusCode)
	}

	// With authentication configured, the health endpoint requires the same
	// bearer token as the MCP endpoint.
	authServer := httptest.NewServer(mustHTTPHandler(t, token))
	defer authServer.Close()
	for _, header := range []string{"", "Bearer wrong-token"} {
		req, err := http.NewRequest(http.MethodGet, authServer.URL+core.HealthPath, nil)
		if err != nil {
			t.Fatalf("NewRequest: %v", err)
		}
		if header != "" {
			req.Header.Set("Authorization", header)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("unauthenticated health request: %v", err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusUnauthorized {
			t.Errorf("health with Authorization %q status = %d, want 401", header, resp.StatusCode)
		}
	}
	req, err := http.NewRequest(http.MethodGet, authServer.URL+core.HealthPath, nil)
	if err != nil {
		t.Fatalf("NewRequest: %v", err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("authenticated health request: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Errorf("authenticated health status = %d, want 200", resp.StatusCode)
	}
}

func TestHTTPRequestBodyLimitAndServerSurvives(t *testing.T) {
	root := t.TempDir()
	vault, err := filesystem.Open(root)
	if err != nil {
		t.Fatalf("filesystem.Open: %v", err)
	}
	store, err := storage.Open(filepath.Join(t.TempDir(), "feedback.db"))
	if err != nil {
		t.Fatalf("storage.Open: %v", err)
	}
	defer store.Close()
	server := NewServer(vault, Options{Feedback: feedback.New(store)})
	const maxBody = 256
	if len(initializeBody) >= maxBody {
		t.Fatalf("test initialize body is %d bytes; increase maxBody above it", len(initializeBody))
	}
	handler, err := NewHTTPHandler(server, HTTPOptions{MaxBodyBytes: maxBody})
	if err != nil {
		t.Fatalf("NewHTTPHandler: %v", err)
	}
	ts := httptest.NewServer(handler)
	defer ts.Close()
	endpoint := ts.URL + DefaultHTTPPath

	oversized := strings.Repeat("x", maxBody+1000)

	setMCPHeaders := func(req *http.Request) {
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json, text/event-stream")
	}

	t.Run("declared content length", func(t *testing.T) {
		req, err := http.NewRequest(http.MethodPost, endpoint, strings.NewReader(oversized))
		if err != nil {
			t.Fatalf("NewRequest: %v", err)
		}
		setMCPHeaders(req)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("oversized request: %v", err)
		}
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != http.StatusRequestEntityTooLarge {
			t.Errorf("status = %d, want 413 (body %s)", resp.StatusCode, body)
		}
	})

	t.Run("chunked body without content length", func(t *testing.T) {
		req, err := http.NewRequest(http.MethodPost, endpoint, io.NopCloser(strings.NewReader(oversized)))
		if err != nil {
			t.Fatalf("NewRequest: %v", err)
		}
		req.ContentLength = -1
		setMCPHeaders(req)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("oversized chunked request: %v", err)
		}
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != http.StatusRequestEntityTooLarge {
			t.Errorf("status = %d, want 413 (body %s)", resp.StatusCode, body)
		}
	})

	// A body within the limit still works, and an error response from the
	// MCP layer is not mistaken for a body-limit response.
	resp, body := rawInitialize(t, endpoint, "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("initialize within limit status = %d, want 200 (body %s)", resp.StatusCode, body)
	}
	badReq, err := http.NewRequest(http.MethodPost, endpoint, strings.NewReader(`{"jsonrpc":`))
	if err != nil {
		t.Fatalf("NewRequest: %v", err)
	}
	setMCPHeaders(badReq)
	badResp, err := http.DefaultClient.Do(badReq)
	if err != nil {
		t.Fatalf("malformed request: %v", err)
	}
	badBody, _ := io.ReadAll(badResp.Body)
	badResp.Body.Close()
	if badResp.StatusCode != http.StatusBadRequest {
		t.Errorf("malformed JSON status = %d, want 400 (body %s)", badResp.StatusCode, badBody)
	}
}

func TestHTTPConcurrencyLimitReturns503AndRecovers(t *testing.T) {
	entered := make(chan struct{}, 1)
	release := make(chan struct{})
	handler := limitHTTPHandler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/block" {
			entered <- struct{}{}
			<-release
		}
		w.WriteHeader(http.StatusOK)
	}), 1024, 1)
	ts := httptest.NewServer(handler)
	defer ts.Close()

	firstDone := make(chan int, 1)
	go func() {
		resp, err := http.Get(ts.URL + "/block")
		if err != nil {
			firstDone <- -1
			return
		}
		io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
		firstDone <- resp.StatusCode
	}()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("first request did not enter the handler")
	}

	second, err := http.Get(ts.URL + "/other")
	if err != nil {
		t.Fatalf("second request: %v", err)
	}
	io.Copy(io.Discard, second.Body)
	second.Body.Close()
	if second.StatusCode != http.StatusServiceUnavailable {
		t.Errorf("concurrent request status = %d, want 503", second.StatusCode)
	}
	if retry := second.Header.Get("Retry-After"); retry != "1" {
		t.Errorf("Retry-After = %q, want 1", retry)
	}

	close(release)
	select {
	case status := <-firstDone:
		if status != http.StatusOK {
			t.Errorf("first request status = %d, want 200", status)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("first request did not finish")
	}

	third, err := http.Get(ts.URL + "/other")
	if err != nil {
		t.Fatalf("request after release: %v", err)
	}
	io.Copy(io.Discard, third.Body)
	third.Body.Close()
	if third.StatusCode != http.StatusOK {
		t.Errorf("request after release status = %d, want 200", third.StatusCode)
	}
}

func TestServeHTTPCallsReadyAfterListening(t *testing.T) {
	root := t.TempDir()
	vault, err := filesystem.Open(root)
	if err != nil {
		t.Fatalf("filesystem.Open: %v", err)
	}
	server := NewServer(vault, Options{})

	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ready := make(chan net.Addr, 1)
	done := make(chan error, 1)
	go func() {
		done <- ServeHTTP(ctx, server, HTTPOptions{
			Address:  "127.0.0.1",
			Port:     0,
			Listener: listener,
			Ready:    func(addr net.Addr) { ready <- addr },
		})
	}()

	select {
	case addr := <-ready:
		if addr == nil || addr.String() != listener.Addr().String() {
			t.Errorf("ready address = %v, want %v", addr, listener.Addr())
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Ready callback was not called")
	}
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Errorf("ServeHTTP returned error after cancellation: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("ServeHTTP did not stop after cancellation")
	}
}
