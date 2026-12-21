package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"testing"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"obsidian-mcp/internal/core"
)

func TestInitializeAnnouncesServerAndTools(t *testing.T) {
	f := newFixture(t)

	init := f.session.InitializeResult()
	if init == nil {
		t.Fatal("InitializeResult is nil")
	}
	if init.ServerInfo == nil {
		t.Fatal("ServerInfo is nil")
	}
	if init.ServerInfo.Name != core.Name {
		t.Errorf("ServerInfo.Name = %q, want %q", init.ServerInfo.Name, core.Name)
	}
	if init.ServerInfo.Version != core.Version {
		t.Errorf("ServerInfo.Version = %q, want %q", init.ServerInfo.Version, core.Version)
	}
	if init.ServerInfo.Title == "" {
		t.Error("ServerInfo.Title is empty")
	}
	if !slices.Contains(sdk.SupportedProtocolVersions(), init.ProtocolVersion) {
		t.Errorf("negotiated protocol version %q is not supported by the SDK (%v)", init.ProtocolVersion, sdk.SupportedProtocolVersions())
	}
	if init.Capabilities == nil || init.Capabilities.Tools == nil {
		t.Fatalf("tools capability is not advertised: %+v", init.Capabilities)
	}
	if init.Capabilities.Resources == nil || !init.Capabilities.Resources.Subscribe {
		t.Fatalf("resources capability with subscribe is not advertised: %+v", init.Capabilities.Resources)
	}
	if init.Capabilities.Prompts != nil {
		t.Errorf("prompts capability must not be advertised in this order: %+v", init.Capabilities.Prompts)
	}
	for _, want := range []string{"vault_search", "vault_read", "vault_create", "vault_delete"} {
		if !strings.Contains(init.Instructions, want) {
			t.Errorf("instructions do not mention %q:\n%s", want, init.Instructions)
		}
	}
}

func TestToolListContainsSchemasAndAnnotations(t *testing.T) {
	f := newFixture(t)

	res, err := f.session.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatalf("ListTools: %v", err)
	}

	readOnlyTools := []string{"vault_list", "vault_tree", "vault_read", "vault_search", "vault_status"}
	modifyingTools := []string{"vault_create", "vault_update", "vault_append", "vault_move", "vault_delete"}
	feedbackTools := []string{"vault_feedback"}

	var gotNames []string
	toolsByName := map[string]*sdk.Tool{}
	for _, tool := range res.Tools {
		gotNames = append(gotNames, tool.Name)
		toolsByName[tool.Name] = tool
	}
	slices.Sort(gotNames)
	wantNames := append(append(append([]string{}, readOnlyTools...), modifyingTools...), feedbackTools...)
	slices.Sort(wantNames)
	if !slices.Equal(gotNames, wantNames) {
		t.Fatalf("tool names = %v, want %v", gotNames, wantNames)
	}

	requiredParams := map[string][]string{
		"vault_list":     {},
		"vault_tree":     {},
		"vault_read":     {"path"},
		"vault_create":   {"path", "content"},
		"vault_update":   {"path", "content"},
		"vault_append":   {"path", "content"},
		"vault_move":     {"from", "to"},
		"vault_delete":   {"path"},
		"vault_search":   {"query"},
		"vault_feedback": {"search_id", "result_id", "rating"},
		"vault_status":   {},
	}
	searchParams := []string{
		"query", "mode", "folder", "limit", "match_types",
		"max_matches_per_file", "snippet_length", "case_sensitive", "max_file_bytes",
	}

	for _, name := range wantNames {
		tool := toolsByName[name]
		if tool == nil {
			t.Fatalf("tool %q missing", name)
		}
		if strings.TrimSpace(tool.Description) == "" {
			t.Errorf("tool %q has no description", name)
		}
		if !strings.Contains(tool.Description, "Read-only:") &&
			!strings.Contains(tool.Description, "Modifies the vault:") &&
			!strings.HasPrefix(tool.Description, "Records explicit feedback:") {
			t.Errorf("tool %q description does not state its read/write behavior:\n%s", name, tool.Description)
		}
		if tool.OutputSchema == nil {
			t.Errorf("tool %q has no output schema", name)
		}
		if tool.Annotations == nil {
			t.Errorf("tool %q has no annotations", name)
			continue
		}
		if tool.Annotations.OpenWorldHint == nil || *tool.Annotations.OpenWorldHint {
			t.Errorf("tool %q must be marked as not open world", name)
		}
		if slices.Contains(readOnlyTools, name) {
			if !tool.Annotations.ReadOnlyHint {
				t.Errorf("tool %q must be marked read-only", name)
			}
			if tool.Annotations.DestructiveHint == nil || *tool.Annotations.DestructiveHint {
				t.Errorf("read-only tool %q must not be marked destructive", name)
			}
		}
		if slices.Contains(modifyingTools, name) {
			if tool.Annotations.ReadOnlyHint {
				t.Errorf("modifying tool %q must not be marked read-only", name)
			}
			if tool.Annotations.DestructiveHint == nil {
				t.Errorf("modifying tool %q must state destructiveHint", name)
			}
		}
		if slices.Contains(feedbackTools, name) {
			if tool.Annotations.ReadOnlyHint {
				t.Errorf("feedback tool %q must not be marked read-only", name)
			}
			if tool.Annotations.DestructiveHint == nil || *tool.Annotations.DestructiveHint {
				t.Errorf("feedback tool %q must not be marked destructive", name)
			}
			if tool.Annotations.IdempotentHint {
				t.Errorf("feedback tool %q must not be marked idempotent; each call appends an event", name)
			}
		}

		schema, ok := tool.InputSchema.(map[string]any)
		if !ok {
			t.Fatalf("tool %q input schema has unexpected type %T", name, tool.InputSchema)
		}
		if schema["type"] != "object" {
			t.Errorf("tool %q input schema type = %v, want object", name, schema["type"])
		}
		props, _ := schema["properties"].(map[string]any)
		gotRequired := schemaStrings(schema["required"])
		wantRequired := requiredParams[name]
		if !slices.Equal(gotRequired, wantRequired) {
			t.Errorf("tool %q required parameters = %v, want %v", name, gotRequired, wantRequired)
		}
		if name == "vault_search" {
			for _, p := range searchParams {
				if _, ok := props[p]; !ok {
					t.Errorf("vault_search input schema is missing parameter %q", p)
				}
			}
		}
		if name == "vault_feedback" {
			for _, p := range []string{"search_id", "result_id", "rating", "reason"} {
				if _, ok := props[p]; !ok {
					t.Errorf("vault_feedback input schema is missing parameter %q", p)
				}
			}
			if _, ok := props["path"]; ok {
				t.Error("vault_feedback must not accept a client-supplied path")
			}
		}
	}
}

func schemaStrings(v any) []string {
	list, _ := v.([]any)
	out := make([]string, 0, len(list))
	for _, item := range list {
		if s, ok := item.(string); ok {
			out = append(out, s)
		}
	}
	return out
}

func TestUnknownToolAndInvalidArgumentsDoNotStopServer(t *testing.T) {
	f := newFixture(t)
	f.write("notes/a.md", "# A\n\nInhalt\n")

	// Unknown tools are protocol errors, not tool results.
	if _, err := f.session.CallTool(context.Background(), &sdk.CallToolParams{
		Name:      "vault_does_not_exist",
		Arguments: map[string]any{},
	}); err == nil {
		t.Error("CallTool with an unknown tool succeeded, want protocol error")
	}

	// Invalid arguments are rejected by the schema validation as tool errors.
	cases := []struct {
		name string
		args map[string]any
		want string
	}{
		{"vault_read", map[string]any{}, "path"},
		{"vault_read", map[string]any{"path": 123}, "path"},
		{"vault_read", map[string]any{"path": "notes/a.md", "bogus": true}, "bogus"},
		{"vault_search", map[string]any{}, "query"},
	}
	for _, tc := range cases {
		res := f.callTool(tc.name, tc.args)
		if !res.IsError {
			t.Errorf("CallTool(%s, %v) succeeded, want error result", tc.name, tc.args)
			continue
		}
		text := toolResultText(res)
		if text == "" {
			t.Errorf("CallTool(%s, %v) returned an empty error message", tc.name, tc.args)
		}
		if !strings.Contains(text, tc.want) {
			t.Errorf("CallTool(%s, %v) error = %q, want it to mention %q", tc.name, tc.args, text, tc.want)
		}
	}

	// Handler errors are structured tool results and do not stop the server.
	f.callError("vault_read", map[string]any{"path": "missing.md"}, codeNotFound)
	f.callError("vault_search", map[string]any{"query": ""}, codeInvalidSearch)

	// The server is still fully functional after all failed calls.
	out := decodeStructured[readOutput](t, f.callOK("vault_read", map[string]any{"path": "notes/a.md"}))
	if out.Content != "# A\n\nInhalt\n" {
		t.Errorf("content after failed calls = %q", out.Content)
	}
}

func TestRecoverHandlerReturnsInternalError(t *testing.T) {
	logger := slog.New(slog.DiscardHandler)
	panicking := func(context.Context, *sdk.CallToolRequest, struct{}) (*sdk.CallToolResult, struct{}, error) {
		panic("boom")
	}
	wrapped := recoverHandler[struct{}, struct{}](logger, panicking)

	res, out, err := wrapped(context.Background(), nil, struct{}{})
	if err != nil {
		t.Fatalf("recovered handler returned error: %v", err)
	}
	if out != (struct{}{}) {
		t.Errorf("out = %+v, want zero value", out)
	}
	if res == nil || !res.IsError {
		t.Fatalf("res = %+v, want error result", res)
	}
	var env toolErrorEnvelope
	if err := json.Unmarshal([]byte(toolResultText(res)), &env); err != nil {
		t.Fatalf("error payload is not JSON: %v", err)
	}
	if env.Error.Code != codeInternal {
		t.Errorf("error code = %q, want %q", env.Error.Code, codeInternal)
	}
	if strings.Contains(env.Error.Message, "boom") {
		t.Errorf("internal error message exposes panic details: %q", env.Error.Message)
	}
}

func TestConcurrentToolCalls(t *testing.T) {
	f := newFixture(t)
	f.write("notes/a.md", "# Alpha\n\nGemeinsamer Suchbegriff\n")
	f.write("notes/b.md", "# Beta\n\nGemeinsamer Suchbegriff\n")

	const workers = 6
	errCh := make(chan error, workers)
	for i := 0; i < workers; i++ {
		go func(i int) {
			ctx := context.Background()
			if i%2 == 0 {
				res, err := f.session.CallTool(ctx, &sdk.CallToolParams{
					Name:      "vault_search",
					Arguments: map[string]any{"query": "Suchbegriff"},
				})
				if err != nil {
					errCh <- err
					return
				}
				if res.IsError {
					errCh <- fmt.Errorf("search failed: %s", toolResultText(res))
					return
				}
				errCh <- nil
				return
			}
			res, err := f.session.CallTool(ctx, &sdk.CallToolParams{
				Name:      "vault_read",
				Arguments: map[string]any{"path": "notes/a.md"},
			})
			if err != nil {
				errCh <- err
				return
			}
			if res.IsError {
				errCh <- fmt.Errorf("read failed: %s", toolResultText(res))
				return
			}
			errCh <- nil
		}(i)
	}
	for i := 0; i < workers; i++ {
		if err := <-errCh; err != nil {
			t.Errorf("concurrent call failed: %v", err)
		}
	}
}

// ensure the SDK error used by Serve's clean shutdown detection is stable.
func TestSDKConnectionClosedErrorExists(t *testing.T) {
	if !errors.Is(sdk.ErrConnectionClosed, sdk.ErrConnectionClosed) {
		t.Fatal("unreachable")
	}
}
