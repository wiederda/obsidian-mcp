package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"obsidian-mcp/internal/core"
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

func TestServeModeReportsMissingImplementation(t *testing.T) {
	path := writeValidConfig(t)

	code, stdout, stderr := runCLI(t, "serve", "-config", path)
	if code != exitError {
		t.Errorf("exit code = %d, want %d", code, exitError)
	}
	if stdout != "" {
		t.Errorf("stdout = %q, want empty (HTTP transport must not be faked)", stdout)
	}
	if !strings.Contains(stderr, `mode "serve" is not implemented yet`) {
		t.Errorf("stderr does not state the missing implementation:\n%s", stderr)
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

func TestServiceSubcommandsReportMissingImplementation(t *testing.T) {
	for _, sub := range []string{"install", "uninstall", "status"} {
		t.Run(sub, func(t *testing.T) {
			code, stdout, stderr := runCLI(t, "service", sub)
			if code != exitError {
				t.Errorf("exit code = %d, want %d", code, exitError)
			}
			if stdout != "" {
				t.Errorf("stdout = %q, want empty (service management must not be faked)", stdout)
			}
			if !strings.Contains(stderr, `service "`+sub+`" is not implemented yet`) {
				t.Errorf("stderr does not state the missing implementation:\n%s", stderr)
			}
		})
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
