package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"obsidian-mcp/internal/core"
)

// testLayout creates a temporary directory with a vault and a data directory
// and returns the directory, the vault path and the storage path.
func testLayout(t *testing.T) (dir, vault, storage string) {
	t.Helper()
	dir = t.TempDir()
	vault = filepath.Join(dir, "vault")
	if err := os.MkdirAll(vault, 0o755); err != nil {
		t.Fatalf("create vault: %v", err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "data"), 0o755); err != nil {
		t.Fatalf("create data directory: %v", err)
	}
	return dir, vault, filepath.Join(dir, "data", "feedback.db")
}

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

func TestParseAppliesDefaults(t *testing.T) {
	cfg, err := Parse([]byte(`{"vault":{"path":"C:/2Brain/MyNote"}}`))
	if err != nil {
		t.Fatalf("Parse returned error: %v", err)
	}
	if cfg.Storage.Path != DefaultStoragePath {
		t.Errorf("storage.path = %q, want %q", cfg.Storage.Path, DefaultStoragePath)
	}
	if cfg.Server.Address != DefaultServerAddress {
		t.Errorf("server.address = %q, want %q", cfg.Server.Address, DefaultServerAddress)
	}
	if cfg.Server.Port != DefaultServerPort {
		t.Errorf("server.port = %d, want %d", cfg.Server.Port, DefaultServerPort)
	}
	if cfg.Server.Path != DefaultServerPath {
		t.Errorf("server.path = %q, want %q", cfg.Server.Path, DefaultServerPath)
	}
	if cfg.Server.Auth.TokenEnv != "" {
		t.Errorf("server.auth.token_env = %q, want empty", cfg.Server.Auth.TokenEnv)
	}
}

func TestParseRejectsUnknownField(t *testing.T) {
	_, err := Parse([]byte(`{"vault":{"path":"C:/vault"},"server":{"prot":49190}}`))
	if err == nil {
		t.Fatal("Parse accepted an unknown field")
	}
	if !strings.Contains(err.Error(), "unknown field") {
		t.Errorf("error %q does not mention the unknown field", err)
	}
}

func TestParseRejectsTrailingData(t *testing.T) {
	if _, err := Parse([]byte(`{"vault":{"path":"C:/vault"}} {}`)); err == nil {
		t.Fatal("Parse accepted trailing data")
	}
}

func TestParseRejectsInvalidJSON(t *testing.T) {
	if _, err := Parse([]byte(`{"vault":`)); err == nil {
		t.Fatal("Parse accepted invalid JSON")
	}
}

func TestLoadValidRelativePaths(t *testing.T) {
	dir, vault, storage := testLayout(t)
	path := filepath.Join(dir, "config.json")
	writeFile(t, path, `{
  "vault": {"path": "./vault"},
  "storage": {"path": "./data/feedback.db"}
}`)

	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load returned error: %v", err)
	}
	if cfg.Vault.Path != vault {
		t.Errorf("vault.path = %q, want %q", cfg.Vault.Path, vault)
	}
	if cfg.Storage.Path != storage {
		t.Errorf("storage.path = %q, want %q", cfg.Storage.Path, storage)
	}
	if cfg.SourcePath != path {
		t.Errorf("source path = %q, want %q", cfg.SourcePath, path)
	}
}

func TestLoadMissingFile(t *testing.T) {
	_, err := Load(filepath.Join(t.TempDir(), "does-not-exist.json"))
	if err == nil {
		t.Fatal("Load accepted a missing file")
	}
	if !strings.Contains(err.Error(), "cannot read configuration file") {
		t.Errorf("unexpected error: %v", err)
	}
}

func TestLoadReportsInvalidValues(t *testing.T) {
	dir, _, _ := testLayout(t)
	path := filepath.Join(dir, "config.json")
	writeFile(t, path, `{"vault":{"path":"./vault"},"server":{"port":0}}`)

	_, err := Load(path)
	if err == nil {
		t.Fatal("Load accepted an invalid port")
	}
	if !strings.Contains(err.Error(), "server.port") {
		t.Errorf("error %q does not mention server.port", err)
	}
}

func TestValidateVault(t *testing.T) {
	dir, _, storage := testLayout(t)
	cfg := Default()
	cfg.Storage.Path = storage

	if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), "vault.path must be set") {
		t.Errorf("missing vault.path not reported, got %v", err)
	}

	// A missing or temporarily inaccessible vault directory is a runtime
	// availability state, not a configuration error: the server starts and
	// reports the vault as unavailable until it recovers.
	cfg.Vault.Path = filepath.Join(dir, "missing")
	if err := cfg.Validate(); err != nil {
		t.Errorf("temporarily missing vault directory rejected as configuration error: %v", err)
	}

	// An existing non-directory path and a path below a non-directory are
	// configuration errors, not availability problems.
	file := filepath.Join(dir, "note.md")
	writeFile(t, file, "content")
	cfg.Vault.Path = file
	if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), "not a directory") {
		t.Errorf("vault file not reported, got %v", err)
	}
	cfg.Vault.Path = filepath.Join(file, "child")
	if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), "non-directory ancestor") {
		t.Errorf("vault path below a file not reported, got %v", err)
	}
}

func TestValidateStorage(t *testing.T) {
	_, vault, _ := testLayout(t)
	cfg := Default()
	cfg.Vault.Path = vault

	cfg.Storage.Path = ""
	if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), "storage.path must be set") {
		t.Errorf("missing storage.path not reported, got %v", err)
	}

	cfg.Storage.Path = filepath.Join(t.TempDir(), "missing-dir", "feedback.db")
	if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), "parent directory") {
		t.Errorf("missing storage parent not reported, got %v", err)
	}

	cfg.Storage.Path = t.TempDir()
	if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), "is a directory") {
		t.Errorf("storage directory not reported, got %v", err)
	}

	cfg.Storage.Path = filepath.Join(vault, "feedback.db")
	if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), "must not be inside vault.path") {
		t.Errorf("storage inside vault not reported, got %v", err)
	}

	cfg.Storage.Path = filepath.Join(vault, "nested", "feedback.db")
	if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), "must not be inside vault.path") {
		t.Errorf("nested storage inside vault not reported, got %v", err)
	}
}

func TestValidateServer(t *testing.T) {
	_, vault, storage := testLayout(t)
	cfg := Default()
	cfg.Vault.Path = vault
	cfg.Storage.Path = storage

	for _, address := range []string{"", "not a host!", "127.0.0.1:49190"} {
		cfg.Server.Address = address
		if err := cfg.Validate(); err == nil {
			t.Errorf("address %q was accepted", address)
		}
	}

	for _, address := range []string{"127.0.0.1", "localhost", "::1"} {
		cfg.Server.Address = address
		if err := cfg.Validate(); err != nil {
			t.Errorf("address %q was rejected: %v", address, err)
		}
	}

	for _, port := range []int{-1, 0, 65536} {
		cfg.Server.Port = port
		if err := cfg.Validate(); err == nil {
			t.Errorf("port %d was accepted", port)
		}
	}
	cfg.Server.Port = DefaultServerPort

	for _, endpoint := range []string{"", "mcp", "/mcp/", "//mcp", "/mcp?x=1", "/mcp#frag", "/mcp/../other", "/mcp/./x", "/mcp\\x", "/mcp x", "/{wildcard}"} {
		cfg.Server.Path = endpoint
		if err := cfg.Validate(); err == nil {
			t.Errorf("endpoint path %q was accepted", endpoint)
		}
	}

	for _, endpoint := range []string{"/", "/mcp", "/custom/mcp", "/a-b_c"} {
		cfg.Server.Path = endpoint
		if err := cfg.Validate(); err != nil {
			t.Errorf("endpoint path %q was rejected: %v", endpoint, err)
		}
	}
	cfg.Server.Path = DefaultServerPath

	for _, name := range []string{"not a name", "1TOKEN", "BAD-NAME", "A=B"} {
		cfg.Server.Auth.TokenEnv = name
		if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), "token_env") {
			t.Errorf("token_env %q was accepted or error does not mention token_env: %v", name, err)
		}
	}
	for _, name := range []string{"", "OBSIDIAN_MCP_TOKEN", "_TOKEN2"} {
		cfg.Server.Auth.TokenEnv = name
		if err := cfg.Validate(); err != nil {
			t.Errorf("token_env %q was rejected: %v", name, err)
		}
	}
}

func TestValidateReportsAllProblems(t *testing.T) {
	cfg := Config{}
	cfg.Storage.Path = filepath.Join(t.TempDir(), "missing", "feedback.db")
	cfg.Server.Port = 70000

	err := cfg.Validate()
	if err == nil {
		t.Fatal("empty configuration was accepted")
	}
	for _, want := range []string{"vault.path", "parent directory", "server.address", "server.port"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error does not mention %q:\n%v", want, err)
		}
	}
}

func TestResolvePath(t *testing.T) {
	t.Setenv(EnvConfigPath, "")

	explicit, err := ResolvePath("/tmp/explicit.json")
	if err != nil {
		t.Fatalf("ResolvePath returned error: %v", err)
	}
	if explicit != "/tmp/explicit.json" {
		t.Errorf("explicit path = %q", explicit)
	}

	t.Setenv(EnvConfigPath, "/tmp/from-env.json")
	fromEnv, err := ResolvePath("")
	if err != nil {
		t.Fatalf("ResolvePath returned error: %v", err)
	}
	if fromEnv != "/tmp/from-env.json" {
		t.Errorf("environment path = %q", fromEnv)
	}

	t.Setenv(EnvConfigPath, "")
	fallback, err := ResolvePath("")
	if err != nil {
		t.Fatalf("ResolvePath returned error: %v", err)
	}
	want, err := DefaultPath()
	if err != nil {
		t.Fatalf("DefaultPath returned error: %v", err)
	}
	if fallback != want {
		t.Errorf("default path = %q, want %q", fallback, want)
	}
}

func TestDefaultPathIsAbsolute(t *testing.T) {
	path, err := DefaultPath()
	if err != nil {
		t.Fatalf("DefaultPath returned error: %v", err)
	}
	if !filepath.IsAbs(path) {
		t.Errorf("DefaultPath returned a relative path: %q", path)
	}
	if filepath.Base(path) != "config.json" {
		t.Errorf("DefaultPath does not end in config.json: %q", path)
	}
}

func TestParseAppliesShutdownTimeoutDefault(t *testing.T) {
	cfg, err := Parse([]byte(`{"vault":{"path":"C:/vault"}}`))
	if err != nil {
		t.Fatalf("Parse returned error: %v", err)
	}
	if cfg.Server.ShutdownTimeout != DefaultShutdownTimeout {
		t.Errorf("server.shutdown_timeout = %q, want %q", cfg.Server.ShutdownTimeout, DefaultShutdownTimeout)
	}
	if got := cfg.ShutdownTimeoutDuration(); got != 10*time.Second {
		t.Errorf("ShutdownTimeoutDuration = %v, want 10s", got)
	}
}

func TestValidateShutdownTimeout(t *testing.T) {
	_, vault, storage := testLayout(t)
	cfg := Default()
	cfg.Vault.Path = vault
	cfg.Storage.Path = storage

	for _, invalid := range []string{"soon", "0s", "-5s"} {
		cfg.Server.ShutdownTimeout = invalid
		if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), "shutdown_timeout") {
			t.Errorf("shutdown_timeout %q was accepted or error does not mention it: %v", invalid, err)
		}
	}
	cfg.Server.ShutdownTimeout = "25s"
	if err := cfg.Validate(); err != nil {
		t.Fatalf("valid shutdown_timeout rejected: %v", err)
	}
	if got := cfg.ShutdownTimeoutDuration(); got != 25*time.Second {
		t.Errorf("ShutdownTimeoutDuration = %v, want 25s", got)
	}
}

func TestValidateLoggingPath(t *testing.T) {
	dir, vault, storage := testLayout(t)
	cfg := Default()
	cfg.Vault.Path = vault
	cfg.Storage.Path = storage

	// Relative logging paths are resolved against the configuration directory.
	path := filepath.Join(dir, "config.json")
	writeFile(t, path, `{
  "vault": {"path": "./vault"},
  "storage": {"path": "./data/feedback.db"},
  "logging": {"path": "./data/service.log"}
}`)
	loaded, err := Load(path)
	if err != nil {
		t.Fatalf("Load with logging.path returned error: %v", err)
	}
	want := filepath.Join(dir, "data", "service.log")
	if loaded.Logging.Path != want {
		t.Errorf("logging.path = %q, want %q", loaded.Logging.Path, want)
	}

	cfg.Logging.Path = filepath.Join(dir, "missing", "service.log")
	if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), "parent directory") {
		t.Errorf("missing log parent directory was accepted or not explained: %v", err)
	}
	cfg.Logging.Path = filepath.Join(vault, "service.log")
	if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), "inside vault.path") {
		t.Errorf("log inside vault was accepted or not explained: %v", err)
	}
	cfg.Logging.Path = storage
	if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), "storage.path") {
		t.Errorf("log equal to storage.path was accepted or not explained: %v", err)
	}
	cfg.Logging.Path = filepath.Join(dir, "data")
	if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), "directory") {
		t.Errorf("directory as logging.path was accepted or not explained: %v", err)
	}
}

func TestValidateRejectsHealthPathAsMCPPath(t *testing.T) {
	_, vault, storage := testLayout(t)
	cfg := Default()
	cfg.Vault.Path = vault
	cfg.Storage.Path = storage
	cfg.Server.Path = core.HealthPath
	if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), "health") {
		t.Errorf("server.path /healthz was accepted or not explained: %v", err)
	}
}

func TestLoadRelativePathsIgnoreWorkingDirectory(t *testing.T) {
	dir, vault, storage := testLayout(t)
	path := filepath.Join(dir, "config.json")
	writeFile(t, path, `{
  "vault": {"path": "./vault"},
  "storage": {"path": "./data/feedback.db"},
  "logging": {"path": "./data/service.log"}
}`)

	previous, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	other := t.TempDir()
	if err := os.Chdir(other); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(previous) })

	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load from another working directory: %v", err)
	}
	if cfg.Vault.Path != vault || cfg.Storage.Path != storage {
		t.Errorf("paths resolved against working directory: vault=%q storage=%q", cfg.Vault.Path, cfg.Storage.Path)
	}
	if cfg.Logging.Path != filepath.Join(dir, "data", "service.log") {
		t.Errorf("logging.path = %q, want under configuration directory", cfg.Logging.Path)
	}
}
