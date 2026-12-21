package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"obsidian-mcp/internal/core"
)

const helperEnv = "OBSIDIAN_MCP_TEST_HELPER"

// TestHelperProcess runs the real stdio command inside a child test process so
// the integration tests can talk to it over real STDIN/STDOUT pipes.
func TestHelperProcess(t *testing.T) {
	if os.Getenv(helperEnv) != "1" {
		return
	}
	// Tests of automatic availability recovery run the server with a short
	// monitor interval so they do not have to wait for the production default.
	if v := os.Getenv("OBSIDIAN_MCP_TEST_MONITOR_INTERVAL"); v != "" {
		if d, err := time.ParseDuration(v); err == nil {
			monitorInterval = d
		}
	}
	code := run(context.Background(), []string{"stdio"}, os.Stdin, os.Stdout, os.Stderr)
	os.Exit(code)
}

// helperCommand returns a command that starts `obsidian-mcp stdio` with the
// given configuration file.
func helperCommand(configPath string) *exec.Cmd {
	cmd := exec.Command(os.Args[0], "-test.run=^TestHelperProcess$")
	cmd.Env = append(os.Environ(),
		helperEnv+"=1",
		"OBSIDIAN_MCP_CONFIG="+configPath,
	)
	return cmd
}

func vaultDirOfConfig(configPath string) string {
	return filepath.Join(filepath.Dir(configPath), "vault")
}

func structuredResult(t *testing.T, res *sdk.CallToolResult, out any) {
	t.Helper()
	if res.IsError {
		var b strings.Builder
		for _, c := range res.Content {
			if tc, ok := c.(*sdk.TextContent); ok {
				b.WriteString(tc.Text)
			}
		}
		t.Fatalf("tool returned error result: %s", b.String())
	}
	raw, err := json.Marshal(res.StructuredContent)
	if err != nil {
		t.Fatalf("marshal structured content: %v", err)
	}
	if err := json.Unmarshal(raw, out); err != nil {
		t.Fatalf("unmarshal structured content: %v\n%s", err, raw)
	}
}

func errorCode(t *testing.T, res *sdk.CallToolResult) string {
	t.Helper()
	if !res.IsError {
		t.Fatal("tool call succeeded, want an error result")
	}
	var text string
	for _, c := range res.Content {
		if tc, ok := c.(*sdk.TextContent); ok {
			text += tc.Text
		}
	}
	var env struct {
		Error struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal([]byte(text), &env); err != nil {
		t.Fatalf("error result is not structured JSON: %v (content %q)", err, text)
	}
	return env.Error.Code
}

// TestStdioSubprocessEndToEnd starts the real program over STDIN/STDOUT and
// exercises initialization, tool discovery, reads, searches, writes, errors
// and a clean disconnect with exit code 0.
func TestStdioSubprocessEndToEnd(t *testing.T) {
	configPath := writeValidConfig(t)
	vaultDir := vaultDirOfConfig(configPath)

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	cmd := helperCommand(configPath)
	client := sdk.NewClient(&sdk.Implementation{Name: "obsidian-mcp-cli-test", Version: "1.0.0"}, nil)
	session, err := client.Connect(ctx, &sdk.CommandTransport{Command: cmd}, nil)
	if err != nil {
		t.Fatalf("connect to stdio subprocess: %v", err)
	}

	init := session.InitializeResult()
	if init == nil || init.ServerInfo == nil {
		t.Fatalf("missing initialize result: %+v", init)
	}
	if init.ServerInfo.Name != core.Name || init.ServerInfo.Version != core.Version {
		t.Errorf("serverInfo = %s %s, want %s %s", init.ServerInfo.Name, init.ServerInfo.Version, core.Name, core.Version)
	}
	if init.Capabilities == nil || init.Capabilities.Tools == nil {
		t.Errorf("tools capability not advertised: %+v", init.Capabilities)
	}

	tools, err := session.ListTools(ctx, nil)
	if err != nil {
		t.Fatalf("ListTools: %v", err)
	}
	if len(tools.Tools) != 11 {
		t.Errorf("tool count = %d, want 11", len(tools.Tools))
	}

	// Write through the tool, then verify the file in the configured vault.
	res, err := session.CallTool(ctx, &sdk.CallToolParams{
		Name: "vault_create",
		Arguments: map[string]any{
			"path":           "notes/hello.md",
			"content":        "# Hallo\n\nSuchwort im Vault\n",
			"create_parents": true,
		},
	})
	if err != nil {
		t.Fatalf("vault_create: %v", err)
	}
	var created struct {
		Path     string `json:"path"`
		Revision string `json:"revision"`
	}
	structuredResult(t, res, &created)
	if created.Path != "notes/hello.md" || len(created.Revision) != 64 {
		t.Errorf("create result = %+v", created)
	}
	data, err := os.ReadFile(filepath.Join(vaultDir, "notes", "hello.md"))
	if err != nil || string(data) != "# Hallo\n\nSuchwort im Vault\n" {
		t.Fatalf("file in vault = %q, err %v", data, err)
	}

	// Read through the tool.
	res, err = session.CallTool(ctx, &sdk.CallToolParams{
		Name:      "vault_read",
		Arguments: map[string]any{"path": "notes/hello.md"},
	})
	if err != nil {
		t.Fatalf("vault_read: %v", err)
	}
	var read struct {
		Content  string `json:"content"`
		Revision string `json:"revision"`
	}
	structuredResult(t, res, &read)
	if read.Content != "# Hallo\n\nSuchwort im Vault\n" || read.Revision != created.Revision {
		t.Errorf("read result = %+v", read)
	}

	// Search through the tool.
	res, err = session.CallTool(ctx, &sdk.CallToolParams{
		Name:      "vault_search",
		Arguments: map[string]any{"query": "Suchwort", "mode": "OR", "folder": "notes", "limit": 5},
	})
	if err != nil {
		t.Fatalf("vault_search: %v", err)
	}
	var found struct {
		SearchID string `json:"search_id"`
		Results  []struct {
			ID   string `json:"id"`
			Path string `json:"path"`
		} `json:"results"`
	}
	structuredResult(t, res, &found)
	if len(found.Results) != 1 || found.Results[0].Path != "notes/hello.md" {
		t.Fatalf("search results = %+v, want notes/hello.md", found.Results)
	}

	// Feedback for a search result is stored through the same MCP session.
	res, err = session.CallTool(ctx, &sdk.CallToolParams{
		Name: "vault_feedback",
		Arguments: map[string]any{
			"search_id": found.SearchID,
			"result_id": found.Results[0].ID,
			"rating":    "useful",
			"reason":    "found the note",
		},
	})
	if err != nil {
		t.Fatalf("vault_feedback: %v", err)
	}
	var fb struct {
		FeedbackID int64  `json:"feedback_id"`
		Path       string `json:"path"`
		Rating     string `json:"rating"`
		Reason     string `json:"reason"`
	}
	structuredResult(t, res, &fb)
	if fb.FeedbackID <= 0 || fb.Path != "notes/hello.md" || fb.Rating != "useful" || fb.Reason != "found the note" {
		t.Errorf("feedback result = %+v", fb)
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(configPath), "data", "feedback.db")); err != nil {
		t.Errorf("feedback database was not created at the configured storage path: %v", err)
	}

	// A failing call returns a structured tool error and the session survives.
	res, err = session.CallTool(ctx, &sdk.CallToolParams{
		Name:      "vault_read",
		Arguments: map[string]any{"path": "notes/missing.md"},
	})
	if err != nil {
		t.Fatalf("vault_read missing: protocol error %v", err)
	}
	if code := errorCode(t, res); code != "not_found" {
		t.Errorf("missing file error code = %q, want not_found", code)
	}
	res, err = session.CallTool(ctx, &sdk.CallToolParams{
		Name:      "vault_delete",
		Arguments: map[string]any{"path": "notes"},
	})
	if err != nil {
		t.Fatalf("vault_delete directory: protocol error %v", err)
	}
	if code := errorCode(t, res); code != "is_directory" {
		t.Errorf("non-recursive directory delete error code = %q, want is_directory", code)
	}

	// Server still works after errors.
	res, err = session.CallTool(ctx, &sdk.CallToolParams{
		Name:      "vault_read",
		Arguments: map[string]any{"path": "notes/hello.md"},
	})
	if err != nil {
		t.Fatalf("vault_read after errors: %v", err)
	}
	structuredResult(t, res, &read)
	if read.Content != "# Hallo\n\nSuchwort im Vault\n" {
		t.Errorf("content after errors = %q", read.Content)
	}

	// Closing the session closes STDIN; the subprocess must exit cleanly.
	if err := session.Close(); err != nil {
		t.Errorf("closing session / waiting for subprocess: %v", err)
	}
	if state := cmd.ProcessState; state == nil {
		t.Error("subprocess state not available after Close")
	} else if code := state.ExitCode(); code != 0 {
		t.Errorf("subprocess exit code = %d, want 0", code)
	}
}

// TestStdioRawStdoutCarriesOnlyProtocol starts the program without an SDK
// client and checks the raw newline-delimited JSON on STDOUT, the clean exit
// on STDIN EOF and the empty STDERR on a normal session.
func TestStdioRawStdoutCarriesOnlyProtocol(t *testing.T) {
	configPath := writeValidConfig(t)

	cmd := helperCommand(configPath)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatalf("StdinPipe: %v", err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatalf("StdoutPipe: %v", err)
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		t.Fatalf("start subprocess: %v", err)
	}
	defer func() {
		if cmd.ProcessState == nil {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
		}
	}()

	writeLine := func(line string) {
		t.Helper()
		if _, err := io.WriteString(stdin, line+"\n"); err != nil {
			t.Fatalf("write to stdin: %v", err)
		}
	}
	writeLine(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-11-25","capabilities":{},"clientInfo":{"name":"raw-test","version":"1.0"}}}`)
	writeLine(`{"jsonrpc":"2.0","method":"notifications/initialized"}`)
	writeLine(`{"jsonrpc":"2.0","id":2,"method":"tools/list","params":{}}`)
	writeLine(`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"vault_list","arguments":{}}}`)

	reader := bufio.NewReader(stdout)
	seen := map[int]map[string]any{}
	for id := 1; id <= 3; id++ {
		for {
			line, err := reader.ReadString('\n')
			if err != nil {
				t.Fatalf("reading stdout line for id %d: %v (stderr: %s)", id, err, stderr.String())
			}
			trimmed := strings.TrimRight(line, "\r\n")
			if trimmed == "" {
				t.Errorf("STDOUT contains an empty line; only protocol messages are allowed")
				continue
			}
			var msg map[string]any
			if err := json.Unmarshal([]byte(trimmed), &msg); err != nil {
				t.Fatalf("STDOUT line is not a JSON-RPC message: %v\n%q\nstderr: %s", err, trimmed, stderr.String())
			}
			if msg["jsonrpc"] != "2.0" {
				t.Errorf("STDOUT message has jsonrpc %v, want 2.0", msg["jsonrpc"])
			}
			rawID, ok := msg["id"].(float64)
			if !ok {
				// Server notifications would be fine, keep reading.
				continue
			}
			seen[int(rawID)] = msg
			break
		}
	}

	initResult, _ := seen[1]["result"].(map[string]any)
	serverInfo, _ := initResult["serverInfo"].(map[string]any)
	if serverInfo["name"] != core.Name {
		t.Errorf("serverInfo.name = %v, want %q", serverInfo["name"], core.Name)
	}
	if _, ok := seen[2]["result"].(map[string]any); !ok {
		t.Errorf("tools/list response has no result: %v", seen[2])
	}
	callResult, _ := seen[3]["result"].(map[string]any)
	if callResult == nil || callResult["isError"] == true {
		t.Errorf("vault_list response = %v, want a successful tool result", seen[3])
	}

	// Trigger a tool error and check the server keeps serving afterwards.
	writeLine(`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"vault_read","arguments":{"path":"../outside.md"}}}`)
	writeLine(`{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"vault_list","arguments":{}}}`)
	for id := 4; id <= 5; id++ {
		for {
			line, err := reader.ReadString('\n')
			if err != nil {
				t.Fatalf("reading stdout line for id %d: %v (stderr: %s)", id, err, stderr.String())
			}
			var msg map[string]any
			if err := json.Unmarshal([]byte(strings.TrimSpace(line)), &msg); err != nil {
				t.Fatalf("STDOUT line is not JSON: %v\n%q", err, line)
			}
			if rawID, ok := msg["id"].(float64); ok && int(rawID) == id {
				result, _ := msg["result"].(map[string]any)
				if id == 4 && (result == nil || result["isError"] != true) {
					t.Errorf("path traversal call = %v, want a tool error result", msg)
				}
				if id == 5 && (result == nil || result["isError"] == true) {
					t.Errorf("vault_list after error = %v, want success", msg)
				}
				break
			}
		}
	}

	// Disconnect: close STDIN and expect a clean exit.
	if err := stdin.Close(); err != nil {
		t.Fatalf("close stdin: %v", err)
	}
	waitDone := make(chan error, 1)
	go func() { waitDone <- cmd.Wait() }()
	select {
	case err := <-waitDone:
		if err != nil {
			t.Errorf("subprocess exited with error after stdin EOF: %v (stderr: %s)", err, stderr.String())
		}
	case <-time.After(10 * time.Second):
		_ = cmd.Process.Kill()
		t.Fatal("subprocess did not exit after stdin EOF")
	}
	if stderr.Len() != 0 {
		t.Errorf("STDERR is not empty during a normal session:\n%s", stderr.String())
	}
}

// TestStdioSubprocessStartupErrors checks that configuration errors such as an
// invalid vault path are reported on STDERR with a non-zero exit code and
// without protocol output on STDOUT.
func TestStdioSubprocessStartupErrors(t *testing.T) {
	dir := t.TempDir()
	for _, sub := range []string{"vault-file", "data"} {
		abs := filepath.Join(dir, sub)
		if sub == "vault-file" {
			if err := os.WriteFile(abs, []byte("not a directory"), 0o644); err != nil {
				t.Fatalf("write vault file: %v", err)
			}
			continue
		}
		if err := os.MkdirAll(abs, 0o755); err != nil {
			t.Fatalf("create %s: %v", sub, err)
		}
	}
	configPath := filepath.Join(dir, "config.json")
	// The configured vault path is a regular file, which is a configuration
	// error (unlike a temporarily missing vault directory).
	cfg := `{"vault":{"path":"./vault-file"},"storage":{"path":"./data/feedback.db"}}`
	if err := os.WriteFile(configPath, []byte(cfg), 0o644); err != nil {
		t.Fatalf("write config: %v", err)
	}

	cmd := helperCommand(configPath)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	if err == nil {
		t.Fatal("stdio with invalid vault path succeeded, want non-zero exit")
	}
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) || exitErr.ExitCode() != exitError {
		t.Errorf("exit error = %v, want exit code %d", err, exitError)
	}
	if stdout.Len() != 0 {
		t.Errorf("STDOUT = %q, want empty on startup failure", stdout.String())
	}
	if !strings.Contains(stderr.String(), "vault") {
		t.Errorf("STDERR does not describe the vault problem:\n%s", stderr.String())
	}
}

// TestStdioSubprocessRejectsCorruptStorage checks that an unusable SQLite file
// is reported on STDERR before any protocol output and is not overwritten.
func TestStdioSubprocessRejectsCorruptStorage(t *testing.T) {
	dir := t.TempDir()
	vaultDir := filepath.Join(dir, "vault")
	dataDir := filepath.Join(dir, "data")
	if err := os.MkdirAll(vaultDir, 0o755); err != nil {
		t.Fatalf("create vault: %v", err)
	}
	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		t.Fatalf("create data dir: %v", err)
	}
	dbPath := filepath.Join(dataDir, "feedback.db")
	corrupt := []byte("not a sqlite database")
	if err := os.WriteFile(dbPath, corrupt, 0o644); err != nil {
		t.Fatalf("write corrupt db: %v", err)
	}
	configPath := filepath.Join(dir, "config.json")
	if err := os.WriteFile(configPath, []byte(`{"vault":{"path":"./vault"},"storage":{"path":"./data/feedback.db"}}`), 0o644); err != nil {
		t.Fatalf("write config: %v", err)
	}

	cmd := helperCommand(configPath)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	if err == nil {
		t.Fatal("stdio with corrupt database succeeded, want non-zero exit")
	}
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) || exitErr.ExitCode() != exitError {
		t.Errorf("exit error = %v, want exit code %d", err, exitError)
	}
	if stdout.Len() != 0 {
		t.Errorf("STDOUT = %q, want empty on startup failure", stdout.String())
	}
	if !strings.Contains(stderr.String(), "database") && !strings.Contains(stderr.String(), "storage") {
		t.Errorf("STDERR does not describe the storage problem:\n%s", stderr.String())
	}
	got, readErr := os.ReadFile(dbPath)
	if readErr != nil {
		t.Fatalf("read corrupt db: %v", readErr)
	}
	if string(got) != string(corrupt) {
		t.Errorf("corrupt database was modified: got %q, want %q", got, corrupt)
	}
}
