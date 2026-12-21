package mcp

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"obsidian-mcp/internal/feedback"
	"obsidian-mcp/internal/filesystem"
	"obsidian-mcp/internal/storage"
)

// fixture is an in-memory MCP client connected to a server backed by a fresh
// vault and feedback database in temporary directories.
type fixture struct {
	t        *testing.T
	root     string
	vault    *filesystem.Vault
	store    *storage.DB
	feedback *feedback.Service
	session  *sdk.ClientSession
	done     chan error
	cancel   context.CancelFunc
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	return newFixtureWithMonitor(t, 0)
}

// newFixtureWithMonitor creates a fixture whose availability monitor runs at
// the given interval (0 uses the production default).
func newFixtureWithMonitor(t *testing.T, interval time.Duration) *fixture {
	t.Helper()
	root := t.TempDir()
	vault, err := filesystem.Open(root)
	if err != nil {
		t.Fatalf("filesystem.Open(%q): %v", root, err)
	}
	store, err := storage.Open(filepath.Join(t.TempDir(), "feedback.db"))
	if err != nil {
		t.Fatalf("storage.Open: %v", err)
	}
	fb := feedback.New(store)

	ctx, cancel := context.WithCancel(context.Background())
	server := NewServer(vault, Options{
		Feedback:        fb,
		Context:         ctx,
		MonitorInterval: interval,
	})
	serverTransport, clientTransport := sdk.NewInMemoryTransports()
	done := make(chan error, 1)
	go func() { done <- server.Run(ctx, serverTransport) }()

	client := sdk.NewClient(&sdk.Implementation{Name: "obsidian-mcp-test", Version: "1.0.0"}, nil)
	session, err := client.Connect(ctx, clientTransport, nil)
	if err != nil {
		cancel()
		store.Close()
		t.Fatalf("client.Connect: %v", err)
	}

	f := &fixture{t: t, root: root, vault: vault, store: store, feedback: fb, session: session, done: done, cancel: cancel}
	t.Cleanup(func() {
		session.Close()
		cancel()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Errorf("server did not stop after session close")
		}
		if err := store.Close(); err != nil {
			t.Errorf("store.Close: %v", err)
		}
	})
	return f
}

func (f *fixture) abs(rel string) string {
	return filepath.Join(f.root, filepath.FromSlash(rel))
}

func (f *fixture) write(rel, content string) {
	f.t.Helper()
	f.writeBytes(rel, []byte(content))
}

func (f *fixture) writeBytes(rel string, content []byte) {
	f.t.Helper()
	abs := f.abs(rel)
	if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
		f.t.Fatalf("mkdir for %s: %v", rel, err)
	}
	if err := os.WriteFile(abs, content, 0o644); err != nil {
		f.t.Fatalf("write %s: %v", rel, err)
	}
}

func (f *fixture) readFile(rel string) string {
	f.t.Helper()
	data, err := os.ReadFile(f.abs(rel))
	if err != nil {
		f.t.Fatalf("read %s: %v", rel, err)
	}
	return string(data)
}

func (f *fixture) exists(rel string) bool {
	_, err := os.Lstat(f.abs(rel))
	return err == nil
}

// symlink creates a symbolic link inside the vault and skips the test if the
// platform does not allow symbolic links.
func (f *fixture) symlink(target, linkRel string) {
	f.t.Helper()
	abs := f.abs(linkRel)
	if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
		f.t.Fatalf("mkdir for %s: %v", linkRel, err)
	}
	if err := os.Symlink(target, abs); err != nil {
		f.t.Skipf("symbolic links are not available on this system: %v", err)
	}
}

func (f *fixture) callTool(name string, args map[string]any) *sdk.CallToolResult {
	f.t.Helper()
	res, err := f.session.CallTool(context.Background(), &sdk.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		f.t.Fatalf("CallTool(%s): %v", name, err)
	}
	if res == nil {
		f.t.Fatalf("CallTool(%s) returned no result", name)
	}
	return res
}

func (f *fixture) callOK(name string, args map[string]any) *sdk.CallToolResult {
	f.t.Helper()
	res := f.callTool(name, args)
	if res.IsError {
		f.t.Fatalf("CallTool(%s) returned an error result: %s", name, toolResultText(res))
	}
	if res.StructuredContent == nil {
		f.t.Fatalf("CallTool(%s) returned no structured content", name)
	}
	return res
}

// callError calls a tool and expects a structured tool error with wantCode.
// It also verifies that the message does not disclose absolute vault paths.
func (f *fixture) callError(name string, args map[string]any, wantCode string) string {
	f.t.Helper()
	res := f.callTool(name, args)
	if !res.IsError {
		f.t.Fatalf("CallTool(%s) succeeded, want error code %q", name, wantCode)
	}
	text := toolResultText(res)
	var env toolErrorEnvelope
	if err := json.Unmarshal([]byte(text), &env); err != nil {
		f.t.Fatalf("CallTool(%s) error content is not the structured error payload: %v (content: %q)", name, err, text)
	}
	if env.Error.Code != wantCode {
		f.t.Fatalf("CallTool(%s) error code = %q, want %q (message: %q)", name, env.Error.Code, wantCode, env.Error.Message)
	}
	if env.Error.Message == "" {
		f.t.Errorf("CallTool(%s) error %q has an empty message", name, wantCode)
	}
	for _, leaked := range []string{f.root, f.vault.Root(), filepath.ToSlash(f.root), filepath.ToSlash(f.vault.Root())} {
		if leaked != "" && strings.Contains(env.Error.Message, leaked) {
			f.t.Errorf("CallTool(%s) error message leaks an absolute path: %q", name, env.Error.Message)
		}
	}
	return env.Error.Message
}

func toolResultText(res *sdk.CallToolResult) string {
	var b strings.Builder
	for _, c := range res.Content {
		if tc, ok := c.(*sdk.TextContent); ok {
			b.WriteString(tc.Text)
		}
	}
	return b.String()
}

func decodeStructured[T any](t *testing.T, res *sdk.CallToolResult) T {
	t.Helper()
	raw, err := json.Marshal(res.StructuredContent)
	if err != nil {
		t.Fatalf("marshal structured content: %v", err)
	}
	var out T
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("unmarshal structured content: %v\n%s", err, raw)
	}
	return out
}
