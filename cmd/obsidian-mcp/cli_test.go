package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"obsidian-mcp/internal/core"
	"obsidian-mcp/internal/service"
	"obsidian-mcp/internal/storage"
)

func runCLI(t *testing.T, args ...string) (code int, stdout, stderr string) {
	t.Helper()
	t.Setenv("OBSIDIAN_MCP_CONFIG", "")

	var out, errOut bytes.Buffer
	code = run(context.Background(), args, strings.NewReader(""), &out, &errOut)
	return code, out.String(), errOut.String()
}

// writeValidConfig creates a configuration file with an existing vault and an
// existing data directory and returns its path.
func writeValidConfig(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "vault"), 0o755); err != nil {
		t.Fatalf("create vault: %v", err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "data"), 0o755); err != nil {
		t.Fatalf("create data directory: %v", err)
	}
	path := filepath.Join(dir, "config.json")
	content := `{"vault":{"path":"./vault"},"storage":{"path":"./data/feedback.db"}}`
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("write config: %v", err)
	}
	return path
}

func TestVersion(t *testing.T) {
	code, stdout, stderr := runCLI(t, "version")
	if code != exitOK {
		t.Fatalf("exit code = %d, want %d (stderr: %s)", code, exitOK, stderr)
	}
	if stdout != core.VersionLine()+"\n" {
		t.Errorf("stdout = %q, want %q", stdout, core.VersionLine()+"\n")
	}
	if stderr != "" {
		t.Errorf("stderr = %q, want empty", stderr)
	}
}

func TestNoCommandIsUsageError(t *testing.T) {
	code, stdout, stderr := runCLI(t)
	if code != exitUsage {
		t.Errorf("exit code = %d, want %d", code, exitUsage)
	}
	if stdout != "" {
		t.Errorf("stdout = %q, want empty", stdout)
	}
	if !strings.Contains(stderr, "no command given") || !strings.Contains(stderr, "Usage:") {
		t.Errorf("stderr does not contain usage information:\n%s", stderr)
	}
}

func TestUnknownCommand(t *testing.T) {
	code, _, stderr := runCLI(t, "unknown")
	if code != exitUsage {
		t.Errorf("exit code = %d, want %d", code, exitUsage)
	}
	if !strings.Contains(stderr, `unknown command "unknown"`) {
		t.Errorf("stderr does not name the unknown command:\n%s", stderr)
	}
}

func TestHelp(t *testing.T) {
	code, stdout, _ := runCLI(t, "help")
	if code != exitOK {
		t.Errorf("exit code = %d, want %d", code, exitOK)
	}
	for _, want := range []string{"version", "config", "stdio", "serve", "service"} {
		if !strings.Contains(stdout, want) {
			t.Errorf("help does not mention %q:\n%s", want, stdout)
		}
	}
}

func TestConfigCommandPrintsEffectiveValues(t *testing.T) {
	path := writeValidConfig(t)

	code, stdout, stderr := runCLI(t, "config", "-config", path)
	if code != exitOK {
		t.Fatalf("exit code = %d, want %d (stderr: %s)", code, exitOK, stderr)
	}
	if !strings.Contains(stdout, "configuration file: "+path) {
		t.Errorf("stdout does not contain the configuration path:\n%s", stdout)
	}
	if !strings.Contains(stdout, "vault root: "+filepath.Join(filepath.Dir(path), "vault")) {
		t.Errorf("stdout does not contain the resolved vault root:\n%s", stdout)
	}
	if !strings.Contains(stdout, `"address": "127.0.0.1"`) {
		t.Errorf("stdout does not contain the default address:\n%s", stdout)
	}
	if !strings.Contains(stdout, `"port": 49190`) {
		t.Errorf("stdout does not contain the default port:\n%s", stdout)
	}
	if !strings.Contains(stdout, `"path": "/mcp"`) {
		t.Errorf("stdout does not contain the default HTTP path:\n%s", stdout)
	}
}

func TestConfigCommandRejectsInvalidConfig(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(path, []byte(`{"vault":{}}`), 0o644); err != nil {
		t.Fatalf("write config: %v", err)
	}

	code, stdout, stderr := runCLI(t, "config", "-config", path)
	if code != exitError {
		t.Errorf("exit code = %d, want %d", code, exitError)
	}
	if stdout != "" {
		t.Errorf("stdout = %q, want empty", stdout)
	}
	if !strings.Contains(stderr, "vault.path must be set") {
		t.Errorf("stderr does not explain the problem:\n%s", stderr)
	}
}

func TestConfigCommandRejectsUnknownFlag(t *testing.T) {
	code, _, stderr := runCLI(t, "config", "-unknown")
	if code != exitUsage {
		t.Errorf("exit code = %d, want %d", code, exitUsage)
	}
	if !strings.Contains(stderr, "flag provided but not defined") {
		t.Errorf("stderr does not explain the flag problem:\n%s", stderr)
	}
}

// writeServeConfig creates a configuration with the given server settings and
// returns its path and directory. The vault and data directories exist.
func writeServeConfig(t *testing.T, address string, port int, endpointPath, tokenEnv string) (configPath, dir string) {
	t.Helper()
	dir = t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "vault"), 0o755); err != nil {
		t.Fatalf("create vault: %v", err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "data"), 0o755); err != nil {
		t.Fatalf("create data directory: %v", err)
	}
	server := map[string]any{"address": address, "port": port, "path": endpointPath}
	if tokenEnv != "" {
		server["auth"] = map[string]any{"token_env": tokenEnv}
	}
	cfg := map[string]any{
		"vault":   map[string]any{"path": "./vault"},
		"storage": map[string]any{"path": "./data/feedback.db"},
		"server":  server,
	}
	data, err := json.Marshal(cfg)
	if err != nil {
		t.Fatalf("marshal config: %v", err)
	}
	configPath = filepath.Join(dir, "config.json")
	if err := os.WriteFile(configPath, data, 0o644); err != nil {
		t.Fatalf("write config: %v", err)
	}
	return configPath, dir
}

// freePort reserves and releases a loopback port for a short-lived test server.
func freePort(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("reserve port: %v", err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	ln.Close()
	return port
}

func waitForTCP(t *testing.T, address string, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		conn, err := net.DialTimeout("tcp", address, 100*time.Millisecond)
		if err == nil {
			conn.Close()
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("server at %s did not start within %v: %v", address, timeout, err)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func initializeOverHTTP(t *testing.T, endpoint, token string) (status int, body string, sessionID string) {
	t.Helper()
	payload := `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-11-25","capabilities":{},"clientInfo":{"name":"cli-test","version":"1.0.0"}}}`
	req, err := http.NewRequest(http.MethodPost, endpoint, strings.NewReader(payload))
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
		t.Fatalf("initialize request: %v", err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read initialize response: %v", err)
	}
	return resp.StatusCode, string(data), resp.Header.Get("Mcp-Session-Id")
}

func TestServeStartsServesAndShutsDown(t *testing.T) {
	port := freePort(t)
	configPath, dir := writeServeConfig(t, "127.0.0.1", port, "/mcp", "")
	addr := fmt.Sprintf("127.0.0.1:%d", port)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var stdout, stderr bytes.Buffer
	done := make(chan int, 1)
	go func() {
		done <- run(ctx, []string{"serve", "-config", configPath}, strings.NewReader(""), &stdout, &stderr)
	}()

	waitForTCP(t, addr, 10*time.Second)
	status, body, sessionID := initializeOverHTTP(t, "http://"+addr+"/mcp", "")
	if status != http.StatusOK {
		t.Fatalf("initialize over serve HTTP status = %d, want 200 (body %s)", status, body)
	}
	if sessionID == "" || !strings.Contains(body, "serverInfo") {
		t.Errorf("initialize response missing session or server info: session=%q body=%s", sessionID, body)
	}

	cancel()
	select {
	case code := <-done:
		if code != exitOK {
			t.Errorf("serve exit code = %d, want %d (stderr: %s)", code, exitOK, stderr.String())
		}
	case <-time.After(15 * time.Second):
		t.Fatal("serve did not shut down after context cancellation")
	}
	if stdout.Len() != 0 {
		t.Errorf("serve wrote to STDOUT: %q", stdout.String())
	}
	if !strings.Contains(stderr.String(), "MCP Streamable HTTP server listening") {
		t.Errorf("STDERR does not report the listening server:\n%s", stderr.String())
	}

	// The database was created and its connection was released cleanly.
	dbPath := filepath.Join(dir, "data", "feedback.db")
	if _, err := os.Stat(dbPath); err != nil {
		t.Errorf("feedback database was not created: %v", err)
	}
	db, err := storage.Open(dbPath)
	if err != nil {
		t.Fatalf("reopen database after shutdown: %v", err)
	}
	if err := db.Close(); err != nil {
		t.Errorf("close reopened database: %v", err)
	}
}

func TestServeRejectsOccupiedPort(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("reserve port: %v", err)
	}
	defer ln.Close()
	port := ln.Addr().(*net.TCPAddr).Port
	configPath, _ := writeServeConfig(t, "127.0.0.1", port, "/mcp", "")

	code, stdout, stderr := runCLI(t, "serve", "-config", configPath)
	if code != exitError {
		t.Errorf("exit code = %d, want %d", code, exitError)
	}
	if stdout != "" {
		t.Errorf("stdout = %q, want empty", stdout)
	}
	if !strings.Contains(stderr, "cannot listen") && !strings.Contains(stderr, "address already in use") {
		t.Errorf("stderr does not describe the occupied port:\n%s", stderr)
	}
}

func TestServeRejectsNonLoopbackWithoutAuthentication(t *testing.T) {
	configPath, _ := writeServeConfig(t, "0.0.0.0", 49190, "/mcp", "")

	code, stdout, stderr := runCLI(t, "serve", "-config", configPath)
	if code != exitError {
		t.Errorf("exit code = %d, want %d", code, exitError)
	}
	if stdout != "" {
		t.Errorf("stdout = %q, want empty", stdout)
	}
	if !strings.Contains(stderr, "non-loopback") || !strings.Contains(stderr, "authentication") {
		t.Errorf("stderr does not explain the refused non-loopback bind:\n%s", stderr)
	}
}

func TestServeRejectsMissingAuthToken(t *testing.T) {
	t.Setenv("OBSIDIAN_MCP_TEST_TOKEN", "")
	configPath, _ := writeServeConfig(t, "0.0.0.0", 49190, "/mcp", "OBSIDIAN_MCP_TEST_TOKEN")

	code, stdout, stderr := runCLI(t, "serve", "-config", configPath)
	if code != exitError {
		t.Errorf("exit code = %d, want %d", code, exitError)
	}
	if stdout != "" {
		t.Errorf("stdout = %q, want empty", stdout)
	}
	if !strings.Contains(stderr, "OBSIDIAN_MCP_TEST_TOKEN") || !strings.Contains(stderr, "not set") {
		t.Errorf("stderr does not explain the missing token variable:\n%s", stderr)
	}
}

func TestServeUsesBearerTokenFromEnvironment(t *testing.T) {
	const token = "serve-secret-token"
	t.Setenv("OBSIDIAN_MCP_TEST_TOKEN", token)
	port := freePort(t)
	configPath, _ := writeServeConfig(t, "127.0.0.1", port, "/custom-mcp", "OBSIDIAN_MCP_TEST_TOKEN")
	addr := fmt.Sprintf("127.0.0.1:%d", port)
	endpoint := "http://" + addr + "/custom-mcp"

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var stdout, stderr bytes.Buffer
	done := make(chan int, 1)
	go func() {
		done <- run(ctx, []string{"serve", "-config", configPath}, strings.NewReader(""), &stdout, &stderr)
	}()
	waitForTCP(t, addr, 10*time.Second)

	status, body, _ := initializeOverHTTP(t, endpoint, "")
	if status != http.StatusUnauthorized {
		t.Errorf("initialize without token status = %d, want 401 (body %s)", status, body)
	}
	status, body, sessionID := initializeOverHTTP(t, endpoint, "wrong-token")
	if status != http.StatusUnauthorized {
		t.Errorf("initialize with wrong token status = %d, want 401 (body %s)", status, body)
	}
	status, body, sessionID = initializeOverHTTP(t, endpoint, token)
	if status != http.StatusOK || sessionID == "" {
		t.Fatalf("initialize with valid token status = %d, session = %q, want 200 with session (body %s)", status, sessionID, body)
	}
	// Default endpoint path must not be served when a custom path is set.
	if status, _, _ := initializeOverHTTP(t, "http://"+addr+"/mcp", token); status != http.StatusNotFound {
		t.Errorf("initialize on /mcp with custom path status = %d, want 404", status)
	}

	cancel()
	select {
	case code := <-done:
		if code != exitOK {
			t.Errorf("serve exit code = %d, want %d (stderr: %s)", code, exitOK, stderr.String())
		}
	case <-time.After(15 * time.Second):
		t.Fatal("serve did not shut down after context cancellation")
	}
	if strings.Contains(stderr.String(), token) || strings.Contains(stdout.String(), token) {
		t.Errorf("serve output leaked the bearer token:\nSTDOUT: %s\nSTDERR: %s", stdout.String(), stderr.String())
	}
}

func TestServeRejectsUnexpectedArguments(t *testing.T) {
	path := writeValidConfig(t)
	code, stdout, stderr := runCLI(t, "serve", "-config", path, "extra")
	if code != exitUsage {
		t.Errorf("exit code = %d, want %d", code, exitUsage)
	}
	if stdout != "" {
		t.Errorf("stdout = %q, want empty", stdout)
	}
	if !strings.Contains(stderr, `unexpected argument "extra"`) {
		t.Errorf("stderr does not name the unexpected argument:\n%s", stderr)
	}
}

func TestStdioValidatesConfigFirst(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(path, []byte(`{}`), 0o644); err != nil {
		t.Fatalf("write config: %v", err)
	}

	code, stdout, stderr := runCLI(t, "stdio", "-config", path)
	if code != exitError {
		t.Errorf("exit code = %d, want %d", code, exitError)
	}
	if stdout != "" {
		t.Errorf("stdout = %q, want empty (no protocol output before a valid configuration)", stdout)
	}
	if !strings.Contains(stderr, "vault.path must be set") {
		t.Errorf("stderr does not report the configuration problem:\n%s", stderr)
	}
}

func TestStdioRejectsUnexpectedArguments(t *testing.T) {
	path := writeValidConfig(t)

	code, stdout, stderr := runCLI(t, "stdio", "-config", path, "extra")
	if code != exitUsage {
		t.Errorf("exit code = %d, want %d", code, exitUsage)
	}
	if stdout != "" {
		t.Errorf("stdout = %q, want empty", stdout)
	}
	if !strings.Contains(stderr, `unexpected argument "extra"`) {
		t.Errorf("stderr does not name the unexpected argument:\n%s", stderr)
	}
}

func TestServiceHelpListsSubcommands(t *testing.T) {
	code, stdout, stderr := runCLI(t, "service", "-h")
	if code != exitOK {
		t.Fatalf("exit code = %d, want %d (stderr: %s)", code, exitOK, stderr)
	}
	for _, want := range []string{"install", "uninstall", "status"} {
		if !strings.Contains(stdout, want) {
			t.Errorf("service help does not mention %q:\n%s", want, stdout)
		}
	}
	if stderr != "" {
		t.Errorf("stderr = %q, want empty", stderr)
	}
}

type fakeServiceManager struct {
	calls        []string
	installOpts  service.InstallOptions
	installErr   error
	uninstallErr error
	status       service.Status
	statusErr    error
}

func (f *fakeServiceManager) Install(_ context.Context, opts service.InstallOptions) error {
	f.calls = append(f.calls, "install")
	f.installOpts = opts
	return f.installErr
}

func (f *fakeServiceManager) Uninstall(context.Context) error {
	f.calls = append(f.calls, "uninstall")
	return f.uninstallErr
}

func (f *fakeServiceManager) Status(context.Context) (service.Status, error) {
	f.calls = append(f.calls, "status")
	return f.status, f.statusErr
}

func withFakeServiceManager(t *testing.T, fake *fakeServiceManager) {
	t.Helper()
	previous := serviceManagerFactory
	serviceManagerFactory = func() service.Manager { return fake }
	t.Cleanup(func() { serviceManagerFactory = previous })
}

func TestServiceInstallPassesValidatedOptions(t *testing.T) {
	fake := &fakeServiceManager{}
	withFakeServiceManager(t, fake)
	configPath, _ := writeServeConfig(t, "127.0.0.1", 49190, "/mcp", "")
	t.Setenv("OBSIDIAN_MCP_TEST_PASSWORD", "very-secret-password")

	code, stdout, stderr := runCLI(t, "service", "install", "-config", configPath, "-user", `DOMAIN\svc-user`, "-start", "manual", "-password-env", "OBSIDIAN_MCP_TEST_PASSWORD")
	if code != exitOK {
		t.Fatalf("exit code = %d, want %d (stderr: %s)", code, exitOK, stderr)
	}
	if !strings.Contains(stdout, `service "obsidian-mcp" installed`) {
		t.Errorf("stdout = %q, want installed confirmation", stdout)
	}
	if len(fake.calls) != 1 || fake.calls[0] != "install" {
		t.Fatalf("manager calls = %v, want [install]", fake.calls)
	}
	opts := fake.installOpts
	if opts.ConfigPath != configPath {
		t.Errorf("ConfigPath = %q, want %q", opts.ConfigPath, configPath)
	}
	if !filepath.IsAbs(opts.Executable) {
		t.Errorf("Executable = %q, want absolute path", opts.Executable)
	}
	if opts.User != `DOMAIN\svc-user` || opts.Start != "manual" {
		t.Errorf("User/Start = (%q, %q), want (DOMAIN\\svc-user, manual)", opts.User, opts.Start)
	}
	if opts.Password != "very-secret-password" {
		t.Errorf("Password was not passed from -password-env")
	}
	if opts.ShutdownTimeout != 10*time.Second {
		t.Errorf("ShutdownTimeout = %v, want 10s", opts.ShutdownTimeout)
	}
	if strings.Contains(stdout+stderr, "very-secret-password") {
		t.Errorf("service install output leaked the account password:\nSTDOUT: %s\nSTDERR: %s", stdout, stderr)
	}
	if !strings.Contains(stderr, "service installed") {
		t.Errorf("stderr does not contain the service installed log:\n%s", stderr)
	}
}

func TestServiceInstallRejectsNonLoopbackWithoutAuth(t *testing.T) {
	fake := &fakeServiceManager{}
	withFakeServiceManager(t, fake)
	configPath, _ := writeServeConfig(t, "0.0.0.0", 49190, "/mcp", "")

	code, stdout, stderr := runCLI(t, "service", "install", "-config", configPath)
	if code != exitError {
		t.Errorf("exit code = %d, want %d", code, exitError)
	}
	if stdout != "" {
		t.Errorf("stdout = %q, want empty", stdout)
	}
	if len(fake.calls) != 0 {
		t.Errorf("manager was called despite refused configuration: %v", fake.calls)
	}
	if !strings.Contains(stderr, "non-loopback") || !strings.Contains(stderr, "authentication") {
		t.Errorf("stderr does not explain the refused non-loopback bind:\n%s", stderr)
	}
}

func TestServiceInstallRequiresProtectedEnvFileForToken(t *testing.T) {
	const token = "service-secret-token"
	fake := &fakeServiceManager{}
	withFakeServiceManager(t, fake)
	configPath, dir := writeServeConfig(t, "0.0.0.0", 49190, "/mcp", "OBSIDIAN_MCP_TEST_TOKEN")

	// Without -env-file the install is refused before touching the manager.
	code, _, stderr := runCLI(t, "service", "install", "-config", configPath)
	if code != exitError || !strings.Contains(stderr, "-env-file") {
		t.Errorf("install without env-file: code=%d stderr=%s", code, stderr)
	}
	if len(fake.calls) != 0 {
		t.Fatalf("manager called without env-file: %v", fake.calls)
	}

	// An env file without the token variable is refused.
	badEnv := filepath.Join(dir, "bad.env")
	if err := os.WriteFile(badEnv, []byte("OTHER=value\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	code, _, stderr = runCLI(t, "service", "install", "-config", configPath, "-env-file", badEnv)
	if code != exitError || !strings.Contains(stderr, "OBSIDIAN_MCP_TEST_TOKEN") {
		t.Errorf("install with incomplete env-file: code=%d stderr=%s", code, stderr)
	}

	// A valid env file is passed as an absolute path and its secret is not logged.
	goodEnv := filepath.Join(dir, "service.env")
	if err := os.WriteFile(goodEnv, []byte("OBSIDIAN_MCP_TEST_TOKEN="+token+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	code, stdout, stderr := runCLI(t, "service", "install", "-config", configPath, "-env-file", goodEnv)
	if code != exitOK {
		t.Fatalf("valid install: code=%d stderr=%s", code, stderr)
	}
	if fake.installOpts.EnvFile != goodEnv {
		t.Errorf("EnvFile = %q, want %q", fake.installOpts.EnvFile, goodEnv)
	}
	if strings.Contains(stdout+stderr, token) {
		t.Errorf("install output leaked the bearer token:\nSTDOUT: %s\nSTDERR: %s", stdout, stderr)
	}
}

func TestServiceInstallMissingPasswordEnv(t *testing.T) {
	fake := &fakeServiceManager{}
	withFakeServiceManager(t, fake)
	configPath, _ := writeServeConfig(t, "127.0.0.1", 49190, "/mcp", "")
	t.Setenv("OBSIDIAN_MCP_MISSING_PASSWORD", "")

	code, _, stderr := runCLI(t, "service", "install", "-config", configPath, "-password-env", "OBSIDIAN_MCP_MISSING_PASSWORD")
	if code != exitError || !strings.Contains(stderr, "OBSIDIAN_MCP_MISSING_PASSWORD") {
		t.Errorf("install with missing password env: code=%d stderr=%s", code, stderr)
	}
	if len(fake.calls) != 0 {
		t.Errorf("manager called with missing password env: %v", fake.calls)
	}
}

func TestServiceInstallManagerError(t *testing.T) {
	fake := &fakeServiceManager{installErr: fmt.Errorf("boom")}
	withFakeServiceManager(t, fake)
	configPath, _ := writeServeConfig(t, "127.0.0.1", 49190, "/mcp", "")

	code, stdout, stderr := runCLI(t, "service", "install", "-config", configPath)
	if code != exitError {
		t.Errorf("exit code = %d, want %d", code, exitError)
	}
	if stdout != "" {
		t.Errorf("stdout = %q, want empty", stdout)
	}
	if !strings.Contains(stderr, "boom") || !strings.Contains(stderr, "service install failed") {
		t.Errorf("stderr does not report the manager failure:\n%s", stderr)
	}
}

func TestServiceInstallLogsToConfiguredFile(t *testing.T) {
	fake := &fakeServiceManager{}
	withFakeServiceManager(t, fake)
	configPath, dir := writeServeConfig(t, "127.0.0.1", 49190, "/mcp", "")
	// Add logging.path to the existing configuration document.
	data, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if err := json.Unmarshal(data, &doc); err != nil {
		t.Fatal(err)
	}
	doc["logging"] = map[string]any{"path": "./data/service.log"}
	data, _ = json.Marshal(doc)
	if err := os.WriteFile(configPath, data, 0o644); err != nil {
		t.Fatal(err)
	}

	code, _, stderr := runCLI(t, "service", "install", "-config", configPath)
	if code != exitOK {
		t.Fatalf("exit code = %d, want %d (stderr: %s)", code, exitOK, stderr)
	}
	logData, err := os.ReadFile(filepath.Join(dir, "data", "service.log"))
	if err != nil {
		t.Fatalf("read log file: %v", err)
	}
	if !strings.Contains(string(logData), "service installed") {
		t.Errorf("log file does not contain the install event:\n%s", logData)
	}
	if !strings.Contains(stderr, "service installed") {
		t.Errorf("stderr does not contain the install event:\n%s", stderr)
	}
}

func TestServiceStatusUsesManagerStatus(t *testing.T) {
	fake := &fakeServiceManager{status: service.Status{
		Name:       "obsidian-mcp",
		Installed:  true,
		Running:    true,
		State:      "running",
		StartType:  "automatic",
		Executable: "/usr/local/bin/obsidian-mcp",
		ConfigPath: "/etc/obsidian-mcp/config.json",
	}}
	withFakeServiceManager(t, fake)

	code, stdout, stderr := runCLI(t, "service", "status")
	if code != exitOK {
		t.Fatalf("exit code = %d, want %d (stderr: %s)", code, exitOK, stderr)
	}
	for _, want := range []string{
		"service: obsidian-mcp",
		"installed: yes",
		"running: yes",
		"state: running",
		"start_type: automatic",
		"executable: /usr/local/bin/obsidian-mcp",
		"config: /etc/obsidian-mcp/config.json",
	} {
		if !strings.Contains(stdout, want) {
			t.Errorf("status output missing %q:\n%s", want, stdout)
		}
	}
	if len(fake.calls) != 1 || fake.calls[0] != "status" {
		t.Errorf("manager calls = %v, want [status]", fake.calls)
	}
}

func TestServiceStatusManagerError(t *testing.T) {
	fake := &fakeServiceManager{statusErr: fmt.Errorf("SCM unavailable")}
	withFakeServiceManager(t, fake)
	code, stdout, stderr := runCLI(t, "service", "status")
	if code != exitError || stdout != "" || !strings.Contains(stderr, "SCM unavailable") {
		t.Errorf("status error: code=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
}

func TestServiceUninstallUsesManager(t *testing.T) {
	fake := &fakeServiceManager{}
	withFakeServiceManager(t, fake)

	code, stdout, stderr := runCLI(t, "service", "uninstall")
	if code != exitOK {
		t.Fatalf("exit code = %d, want %d (stderr: %s)", code, exitOK, stderr)
	}
	if !strings.Contains(stdout, `service "obsidian-mcp" uninstalled`) {
		t.Errorf("stdout = %q, want uninstall confirmation", stdout)
	}
	if len(fake.calls) != 2 || fake.calls[1] != "uninstall" {
		t.Errorf("manager calls = %v, want status then uninstall", fake.calls)
	}
	if !strings.Contains(stderr, "service uninstalled") {
		t.Errorf("stderr does not log the uninstall event:\n%s", stderr)
	}
}

func TestServiceUninstallManagerError(t *testing.T) {
	fake := &fakeServiceManager{uninstallErr: fmt.Errorf("stop failed")}
	withFakeServiceManager(t, fake)
	code, stdout, stderr := runCLI(t, "service", "uninstall")
	if code != exitError {
		t.Errorf("exit code = %d, want %d", code, exitError)
	}
	if stdout != "" {
		t.Errorf("stdout = %q, want empty", stdout)
	}
	if !strings.Contains(stderr, "stop failed") || !strings.Contains(stderr, "service uninstall failed") {
		t.Errorf("stderr does not report the uninstall failure:\n%s", stderr)
	}
}

func TestHealthcheckAgainstServe(t *testing.T) {
	const token = "healthcheck-secret-token"
	port := freePort(t)
	configPath, _ := writeServeConfig(t, "127.0.0.1", port, "/mcp", "OBSIDIAN_MCP_TEST_TOKEN")
	addr := fmt.Sprintf("127.0.0.1:%d", port)
	t.Setenv("OBSIDIAN_MCP_TEST_TOKEN", token)
	t.Setenv("OBSIDIAN_MCP_TEST_TOKEN_FILE", "")

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var serveOut, serveErr bytes.Buffer
	done := make(chan int, 1)
	go func() {
		done <- run(ctx, []string{"serve", "-config", configPath}, strings.NewReader(""), &serveOut, &serveErr)
	}()
	waitForTCP(t, addr, 10*time.Second)

	code, stdout, stderr := runCLI(t, "healthcheck", "-config", configPath)
	if code != exitOK || strings.TrimSpace(stdout) != "healthy" {
		t.Errorf("healthcheck with valid token: code=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
	if strings.Contains(stdout+stderr, token) {
		t.Errorf("healthcheck output leaked the token: stdout=%q stderr=%q", stdout, stderr)
	}

	t.Setenv("OBSIDIAN_MCP_TEST_TOKEN", "wrong-token")
	code, stdout, stderr = runCLI(t, "healthcheck", "-config", configPath)
	if code != exitError || stdout != "" || !strings.Contains(stderr, "HTTP status 401") {
		t.Errorf("healthcheck with wrong token: code=%d stdout=%q stderr=%q", code, stdout, stderr)
	}

	t.Setenv("OBSIDIAN_MCP_TEST_TOKEN", "")
	t.Setenv("OBSIDIAN_MCP_TEST_TOKEN_FILE", "")
	code, _, stderr = runCLI(t, "healthcheck", "-config", configPath)
	if code != exitError || !strings.Contains(stderr, "not set") {
		t.Errorf("healthcheck without token: code=%d stderr=%q", code, stderr)
	}

	cancel()
	select {
	case code := <-done:
		if code != exitOK {
			t.Errorf("serve exit code = %d, want %d (stderr: %s)", code, exitOK, serveErr.String())
		}
	case <-time.After(15 * time.Second):
		t.Fatal("serve did not shut down")
	}
}

func TestServeAndHealthcheckUseTokenFile(t *testing.T) {
	const token = "file-secret-token"
	port := freePort(t)
	configPath, dir := writeServeConfig(t, "127.0.0.1", port, "/mcp", "OBSIDIAN_MCP_TEST_TOKEN")
	tokenFile := filepath.Join(dir, "token.txt")
	if err := os.WriteFile(tokenFile, []byte(token+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	addr := fmt.Sprintf("127.0.0.1:%d", port)
	t.Setenv("OBSIDIAN_MCP_TEST_TOKEN", "")
	t.Setenv("OBSIDIAN_MCP_TEST_TOKEN_FILE", tokenFile)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var serveOut, serveErr bytes.Buffer
	done := make(chan int, 1)
	go func() {
		done <- run(ctx, []string{"serve", "-config", configPath}, strings.NewReader(""), &serveOut, &serveErr)
	}()
	waitForTCP(t, addr, 10*time.Second)

	code, stdout, stderr := runCLI(t, "healthcheck", "-config", configPath)
	if code != exitOK || strings.TrimSpace(stdout) != "healthy" {
		t.Errorf("healthcheck with token file: code=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
	if strings.Contains(serveOut.String()+serveErr.String()+stdout+stderr, token) {
		t.Errorf("serve/healthcheck output leaked the token file content")
	}

	cancel()
	select {
	case code := <-done:
		if code != exitOK {
			t.Errorf("serve exit code = %d, want %d (stderr: %s)", code, exitOK, serveErr.String())
		}
	case <-time.After(15 * time.Second):
		t.Fatal("serve did not shut down")
	}
}

func TestServeLogsToConfiguredFile(t *testing.T) {
	port := freePort(t)
	configPath, dir := writeServeConfig(t, "127.0.0.1", port, "/mcp", "")
	data, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if err := json.Unmarshal(data, &doc); err != nil {
		t.Fatal(err)
	}
	doc["logging"] = map[string]any{"path": "./data/service.log"}
	data, _ = json.Marshal(doc)
	if err := os.WriteFile(configPath, data, 0o644); err != nil {
		t.Fatal(err)
	}
	addr := fmt.Sprintf("127.0.0.1:%d", port)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var stdout, stderr bytes.Buffer
	done := make(chan int, 1)
	go func() {
		done <- run(ctx, []string{"serve", "-config", configPath}, strings.NewReader(""), &stdout, &stderr)
	}()
	waitForTCP(t, addr, 10*time.Second)
	cancel()
	select {
	case code := <-done:
		if code != exitOK {
			t.Errorf("serve exit code = %d, want %d (stderr: %s)", code, exitOK, stderr.String())
		}
	case <-time.After(15 * time.Second):
		t.Fatal("serve did not shut down")
	}

	logData, err := os.ReadFile(filepath.Join(dir, "data", "service.log"))
	if err != nil {
		t.Fatalf("read log file: %v", err)
	}
	for _, want := range []string{"MCP Streamable HTTP server listening", "MCP HTTP server stopped"} {
		if !strings.Contains(string(logData), want) {
			t.Errorf("log file missing %q:\n%s", want, logData)
		}
		if !strings.Contains(stderr.String(), want) {
			t.Errorf("stderr missing %q:\n%s", want, stderr.String())
		}
	}
}

func TestParseServeServiceArgs(t *testing.T) {
	configPath, err := parseServeServiceArgs([]string{"serve", "-config", `C:\ProgramData\obsidian-mcp\config.json`})
	if err != nil {
		t.Fatalf("parseServeServiceArgs: %v", err)
	}
	if configPath != `C:\ProgramData\obsidian-mcp\config.json` {
		t.Errorf("config path = %q", configPath)
	}
	for _, args := range [][]string{
		nil,
		{"stdio"},
		{"serve"},
		{"serve", "-config", "x", "extra"},
	} {
		if _, err := parseServeServiceArgs(args); err == nil {
			t.Errorf("parseServeServiceArgs(%v) accepted invalid service arguments", args)
		}
	}
}

func TestServiceSubcommandHelp(t *testing.T) {
	code, stdout, stderr := runCLI(t, "service", "install", "-h")
	if code != exitOK {
		t.Fatalf("exit code = %d, want %d (stderr: %s)", code, exitOK, stderr)
	}
	if !strings.Contains(stdout, "service install") {
		t.Errorf("subcommand help does not show the install usage:\n%s", stdout)
	}
	if stderr != "" {
		t.Errorf("stderr = %q, want empty", stderr)
	}
}

func TestServiceRejectsUnknownSubcommand(t *testing.T) {
	code, stdout, stderr := runCLI(t, "service", "bogus")
	if code != exitUsage {
		t.Errorf("exit code = %d, want %d", code, exitUsage)
	}
	if stdout != "" {
		t.Errorf("stdout = %q, want empty", stdout)
	}
	if !strings.Contains(stderr, `unknown service subcommand "bogus"`) {
		t.Errorf("stderr does not name the unknown subcommand:\n%s", stderr)
	}
}

func TestServiceRejectsUnexpectedArguments(t *testing.T) {
	code, stdout, stderr := runCLI(t, "service", "install", "extra")
	if code != exitUsage {
		t.Errorf("exit code = %d, want %d", code, exitUsage)
	}
	if stdout != "" {
		t.Errorf("stdout = %q, want empty", stdout)
	}
	if !strings.Contains(stderr, `unexpected argument "extra"`) {
		t.Errorf("stderr does not name the unexpected argument:\n%s", stderr)
	}
}

func TestServiceRejectsUnknownFlag(t *testing.T) {
	code, _, stderr := runCLI(t, "service", "status", "-unknown")
	if code != exitUsage {
		t.Errorf("exit code = %d, want %d", code, exitUsage)
	}
	if !strings.Contains(stderr, "flag provided but not defined") {
		t.Errorf("stderr does not explain the flag problem:\n%s", stderr)
	}
}

func TestServiceRequiresSubcommand(t *testing.T) {
	code, stdout, stderr := runCLI(t, "service")
	if code != exitUsage {
		t.Errorf("exit code = %d, want %d", code, exitUsage)
	}
	if stdout != "" {
		t.Errorf("stdout = %q, want empty", stdout)
	}
	if !strings.Contains(stderr, "missing service subcommand") {
		t.Errorf("stderr does not explain the missing subcommand:\n%s", stderr)
	}
}
