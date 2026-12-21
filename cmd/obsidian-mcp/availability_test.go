package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

type availabilityStatus struct {
	Status     string `json:"status"`
	Components struct {
		MCP     string `json:"mcp"`
		Vault   string `json:"vault"`
		Storage string `json:"storage"`
	} `json:"components"`
	Message string `json:"message"`
	Cause   string `json:"cause"`
}

type availabilityError struct {
	Code      string `json:"code"`
	Message   string `json:"message"`
	Retryable bool   `json:"retryable"`
}

type availabilityErrorEnvelope struct {
	Error availabilityError `json:"error"`
}

type availabilityEnv struct {
	Vault   struct{ Available bool } `json:"vault"`
	Storage struct{ Available bool } `json:"storage"`
}

func fetchAvailabilityHealth(url string) (int, availabilityStatus, error) {
	client := &http.Client{Timeout: 2 * time.Second}
	resp, err := client.Get(url)
	if err != nil {
		return 0, availabilityStatus{}, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if err != nil {
		return resp.StatusCode, availabilityStatus{}, err
	}
	var st availabilityStatus
	if err := json.Unmarshal(body, &st); err != nil {
		return resp.StatusCode, availabilityStatus{}, err
	}
	return resp.StatusCode, st, nil
}

func waitForHTTPHealth(t *testing.T, url, wantStatus string) availabilityStatus {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	var last availabilityStatus
	var lastCode int
	var lastErr error
	for time.Now().Before(deadline) {
		lastCode, last, lastErr = fetchAvailabilityHealth(url)
		if lastErr == nil && lastCode == http.StatusOK && last.Status == wantStatus {
			return last
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("health at %s did not reach status %q within deadline: code=%d status=%+v err=%v",
		url, wantStatus, lastCode, last, lastErr)
	return availabilityStatus{}
}

func callAvailabilityTool(t *testing.T, session *sdk.ClientSession, name string, args map[string]any) *sdk.CallToolResult {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	res, err := session.CallTool(ctx, &sdk.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		t.Fatalf("CallTool(%s): %v", name, err)
	}
	if res == nil {
		t.Fatalf("CallTool(%s) returned nil result", name)
	}
	return res
}

func decodeAvailabilityStatus(t *testing.T, res *sdk.CallToolResult) availabilityStatus {
	t.Helper()
	if res.IsError {
		t.Fatalf("vault_status returned error: %s", toolResultTextForTest(res))
	}
	raw, err := json.Marshal(res.StructuredContent)
	if err != nil {
		t.Fatalf("marshal vault_status: %v", err)
	}
	var st availabilityStatus
	if err := json.Unmarshal(raw, &st); err != nil {
		t.Fatalf("decode vault_status: %v (raw %s)", err, raw)
	}
	return st
}

func toolResultTextForTest(res *sdk.CallToolResult) string {
	var b strings.Builder
	for _, c := range res.Content {
		if tc, ok := c.(*sdk.TextContent); ok {
			b.WriteString(tc.Text)
		}
	}
	return b.String()
}

func waitForStdioStatus(t *testing.T, session *sdk.ClientSession, wantStatus, wantVault string) availabilityStatus {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	var last availabilityStatus
	for time.Now().Before(deadline) {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		res, err := session.CallTool(ctx, &sdk.CallToolParams{Name: "vault_status", Arguments: map[string]any{}})
		cancel()
		if err == nil && res != nil && !res.IsError {
			raw, merr := json.Marshal(res.StructuredContent)
			if merr == nil && json.Unmarshal(raw, &last) == nil &&
				last.Status == wantStatus && last.Components.Vault == wantVault {
				return last
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("vault_status did not reach status=%q vault=%q within deadline: last=%+v", wantStatus, wantVault, last)
	return availabilityStatus{}
}

func decodeAvailabilityError(t *testing.T, res *sdk.CallToolResult) availabilityError {
	t.Helper()
	if !res.IsError {
		t.Fatalf("tool call succeeded, want structured error (content %q)", toolResultTextForTest(res))
	}
	text := toolResultTextForTest(res)
	var env availabilityErrorEnvelope
	if err := json.Unmarshal([]byte(text), &env); err != nil {
		t.Fatalf("tool error is not structured JSON: %v (content %q)", err, text)
	}
	return env.Error
}

// TestServeStartsDegradedWithoutVaultAndRecovers verifies that the real serve
// command starts and keeps running while the configured vault path is missing,
// that healthcheck/healthz report degraded server-available state with exit
// code 0, and that the monitor picks up the vault once it appears without a
// restart.
func TestServeStartsDegradedWithoutVaultAndRecovers(t *testing.T) {
	oldInterval := monitorInterval
	monitorInterval = 25 * time.Millisecond
	t.Cleanup(func() { monitorInterval = oldInterval })

	dir := t.TempDir()
	dataDir := filepath.Join(dir, "data")
	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(dir, "vault") // deliberately does not exist yet
	port := freePort(t)
	addr := fmt.Sprintf("127.0.0.1:%d", port)
	cfg, err := json.Marshal(map[string]any{
		"vault":   map[string]any{"path": "./vault"},
		"storage": map[string]any{"path": "./data/feedback.db"},
		"server":  map[string]any{"address": "127.0.0.1", "port": port, "path": "/mcp"},
	})
	if err != nil {
		t.Fatal(err)
	}
	configPath := filepath.Join(dir, "config.json")
	if err := os.WriteFile(configPath, cfg, 0o644); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var stdout, stderr bytes.Buffer
	done := make(chan int, 1)
	go func() {
		done <- run(ctx, []string{"serve", "-config", configPath}, strings.NewReader(""), &stdout, &stderr)
	}()
	waitForTCP(t, addr, 10*time.Second)

	healthURL := "http://" + addr + "/healthz"
	st := waitForHTTPHealth(t, healthURL, "degraded")
	if st.Components.MCP != "available" || st.Components.Vault != "unavailable" || st.Components.Storage != "available" {
		t.Errorf("degraded health components = %+v, want mcp+storage available and vault unavailable", st)
	}
	if st.Message == "" || st.Cause == "" {
		t.Errorf("degraded health lacks message/cause: %+v", st)
	}

	code, cliOut, cliErr := runCLI(t, "healthcheck", "-config", configPath)
	if code != exitOK {
		t.Fatalf("healthcheck during vault outage exit = %d, want %d (stdout %q stderr %q)", code, exitOK, cliOut, cliErr)
	}
	if !strings.Contains(cliOut, "degraded") || !strings.Contains(cliOut, "mcp=available") ||
		!strings.Contains(cliOut, "vault=unavailable") || !strings.Contains(cliOut, "storage=available") {
		t.Errorf("healthcheck during vault outage stdout = %q, want explicit degraded component state", cliOut)
	}
	select {
	case c := <-done:
		t.Fatalf("serve exited with code %d during vault outage", c)
	default:
	}

	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "note.md"), []byte("# Note\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	waitForHTTPHealth(t, healthURL, "ok")

	code, cliOut, cliErr = runCLI(t, "healthcheck", "-config", configPath)
	if code != exitOK || strings.TrimSpace(cliOut) != "healthy" {
		t.Fatalf("healthcheck after recovery: code=%d stdout=%q stderr=%q", code, cliOut, cliErr)
	}

	cancel()
	select {
	case code := <-done:
		if code != exitOK {
			t.Errorf("serve exit code after shutdown = %d, want %d (stderr: %s)", code, exitOK, stderr.String())
		}
	case <-time.After(15 * time.Second):
		t.Fatal("serve did not shut down after context cancellation")
	}
}

// TestHealthcheckFailsOnlyWhenServerIsUnreachable verifies that transport
// failures are distinct from a live server reporting degraded vault state.
func TestHealthcheckFailsOnlyWhenServerIsUnreachable(t *testing.T) {
	port := freePort(t)
	configPath, _ := writeServeConfig(t, "127.0.0.1", port, "/mcp", "")

	code, stdout, stderr := runCLI(t, "healthcheck", "-config", configPath, "-timeout", "500ms")
	if code != exitError {
		t.Errorf("healthcheck unreachable exit code = %d, want %d", code, exitError)
	}
	if stdout != "" {
		t.Errorf("healthcheck unreachable stdout = %q, want empty", stdout)
	}
	if !strings.Contains(stderr, "healthcheck failed") {
		t.Errorf("healthcheck unreachable stderr = %q, want failure explanation", stderr)
	}
}

// TestStdioSubprocessVaultOutageAndRecovery drives the real STDIO subprocess
// through a simulated NAS outage (original vault moved away while a local
// placeholder directory exists at the mountpoint): all vault tools must report
// retryable VAULT_UNAVAILABLE, storage must stay available, the placeholder
// must not be written to, and the same process must recover automatically.
func TestStdioSubprocessVaultOutageAndRecovery(t *testing.T) {
	configPath := writeValidConfig(t)
	dir := filepath.Dir(configPath)
	root := vaultDirOfConfig(configPath)
	away := filepath.Join(dir, "vault.nas")
	if err := os.WriteFile(filepath.Join(root, "note.md"), []byte("# Note\n\nSuchwort\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cmd := helperCommand(configPath)
	cmd.Env = append(cmd.Env, "OBSIDIAN_MCP_TEST_MONITOR_INTERVAL=25ms")
	client := sdk.NewClient(&sdk.Implementation{Name: "obsidian-mcp-availability-test", Version: "1.0.0"}, nil)
	session, err := client.Connect(ctx, &sdk.CommandTransport{Command: cmd}, nil)
	if err != nil {
		t.Fatalf("connect to stdio subprocess: %v", err)
	}
	defer func() {
		if cmd.ProcessState == nil && cmd.Process != nil {
			_ = cmd.Process.Kill()
		}
	}()

	st := waitForStdioStatus(t, session, "ok", "available")
	if st.Components.MCP != "available" || st.Components.Storage != "available" {
		t.Fatalf("initial status = %+v, want all components available", st)
	}

	// Simulate an unmounted NAS: the vault disappears and a local placeholder
	// directory exists at the same path.
	if err := os.Rename(root, away); err != nil {
		t.Fatalf("move vault away: %v", err)
	}
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatalf("create local placeholder: %v", err)
	}

	st = waitForStdioStatus(t, session, "degraded", "unavailable")
	if st.Components.MCP != "available" || st.Components.Storage != "available" {
		t.Errorf("degraded status = %+v, want mcp+storage available during vault outage", st)
	}

	readRes := callAvailabilityTool(t, session, "vault_read", map[string]any{"path": "note.md"})
	if err := decodeAvailabilityError(t, readRes); err.Code != "VAULT_UNAVAILABLE" || !err.Retryable {
		t.Errorf("vault_read during outage error = %+v, want retryable VAULT_UNAVAILABLE", err)
	}
	listRes := callAvailabilityTool(t, session, "vault_list", map[string]any{})
	if err := decodeAvailabilityError(t, listRes); err.Code != "VAULT_UNAVAILABLE" || !err.Retryable {
		t.Errorf("vault_list during outage error = %+v, want retryable VAULT_UNAVAILABLE", err)
	}
	searchRes := callAvailabilityTool(t, session, "vault_search", map[string]any{"query": "Suchwort"})
	if err := decodeAvailabilityError(t, searchRes); err.Code != "VAULT_UNAVAILABLE" || !err.Retryable {
		t.Errorf("vault_search during outage error = %+v, want retryable VAULT_UNAVAILABLE", err)
	}
	createRes := callAvailabilityTool(t, session, "vault_create", map[string]any{"path": "written.md", "content": "must not be written"})
	if err := decodeAvailabilityError(t, createRes); err.Code != "VAULT_UNAVAILABLE" || !err.Retryable {
		t.Errorf("vault_create during outage error = %+v, want retryable VAULT_UNAVAILABLE", err)
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		t.Fatalf("read placeholder directory: %v", err)
	}
	if len(entries) != 0 {
		t.Errorf("placeholder directory was written to during outage: %v", entries)
	}

	// Restore the original vault; the running subprocess must recover without
	// a restart.
	if err := os.Remove(root); err != nil {
		t.Fatalf("remove placeholder: %v", err)
	}
	if err := os.Rename(away, root); err != nil {
		t.Fatalf("restore vault: %v", err)
	}
	waitForStdioStatus(t, session, "ok", "available")
	readRes = callAvailabilityTool(t, session, "vault_read", map[string]any{"path": "note.md"})
	if readRes.IsError {
		t.Fatalf("vault_read after recovery returned error: %s", toolResultTextForTest(readRes))
	}
	var read struct {
		Content string `json:"content"`
	}
	structured := readRes.StructuredContent
	raw, err := json.Marshal(structured)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &read); err != nil {
		t.Fatal(err)
	}
	if read.Content != "# Note\n\nSuchwort\n" {
		t.Errorf("content after recovery = %q, want original note", read.Content)
	}

	if err := session.Close(); err != nil {
		t.Errorf("closing session: %v", err)
	}
	if state := cmd.ProcessState; state == nil {
		t.Error("subprocess state not available after Close")
	} else if code := state.ExitCode(); code != 0 {
		t.Errorf("subprocess exit code = %d, want 0", code)
	}
}
