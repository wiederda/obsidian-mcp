// Package service integrates obsidian-mcp with the native operating system
// service managers: Windows Service Control Manager (SCM) and Linux systemd.
//
// The package only registers, removes and queries the operating system
// service and renders/parses the native service definition. The HTTP server
// itself is always the existing `obsidian-mcp serve` implementation; there is
// no separate service runtime, daemon or MCP implementation.
package service

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"time"
)

// Stable service identity and account defaults.
const (
	// Name is the stable service name registered with Windows SCM and systemd.
	Name = "obsidian-mcp"
	// DisplayName is the human readable service name.
	DisplayName = "Obsidian MCP Server"
	// Description is the registered service description.
	Description = "Provides MCP access to an Obsidian vault over Streamable HTTP."

	// DefaultWindowsUser is the low-privilege built-in account used when no
	// explicit service account is selected on Windows.
	DefaultWindowsUser = `NT AUTHORITY\LocalService`
	// DefaultLinuxUser is the dedicated account used when no explicit user
	// is selected on Linux. It must exist before service install.
	DefaultLinuxUser = "obsidian-mcp"

	// UnitName is the systemd unit name on Linux.
	UnitName = "obsidian-mcp.service"
	// DefaultUnitDir is the systemd system unit directory.
	DefaultUnitDir = "/etc/systemd/system"
)

// InstallOptions describes the service installation request. The CLI fills
// ConfigPath with the absolute path of the validated configuration file and
// Executable with the absolute path of the running binary, so the service
// never depends on the working directory of a later process start.
type InstallOptions struct {
	ConfigPath      string
	Executable      string
	User            string
	Group           string
	Password        string
	Start           string // auto, manual (Windows also: delayed)
	EnvFile         string
	ShutdownTimeout time.Duration
}

// Status is the actual state reported by the operating system service
// manager. It is never derived from a local status file.
type Status struct {
	Name       string
	Installed  bool
	Running    bool
	State      string
	StartType  string
	Executable string
	ConfigPath string
}

// Format renders the status as stable key/value lines for `service status`.
func (s Status) Format() string {
	name := s.Name
	if name == "" {
		name = Name
	}
	installed := "no"
	if s.Installed {
		installed = "yes"
	}
	running := "no"
	if s.Running {
		running = "yes"
	}
	state := s.State
	if state == "" {
		if s.Installed {
			state = "unknown"
		} else {
			state = "not-installed"
		}
	}
	startType := s.StartType
	if startType == "" {
		startType = "-"
	}
	executable := s.Executable
	if executable == "" {
		executable = "-"
	}
	configPath := s.ConfigPath
	if configPath == "" {
		configPath = "-"
	}
	return fmt.Sprintf("service: %s\ninstalled: %s\nrunning: %s\nstate: %s\nstart_type: %s\nexecutable: %s\nconfig: %s\n",
		name, installed, running, state, startType, executable, configPath)
}

// Manager is implemented by the platform service managers.
type Manager interface {
	Install(ctx context.Context, opts InstallOptions) error
	Uninstall(ctx context.Context) error
	Status(ctx context.Context) (Status, error)
}

// errAccessDenied marks errors caused by missing administrator/root rights so
// callers can add an actionable hint.
var errAccessDenied = errors.New("insufficient permissions")

// envNamePattern matches portable environment variable names.
var envNamePattern = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// ParseEnvFile reads a simple KEY=VALUE environment file. Blank lines and
// lines starting with # are ignored; values may optionally be enclosed in
// matching single or double quotes. Only portable variable names are
// accepted. The returned entries are normalized as KEY=VALUE strings and
// contain secret values: callers must never log them.
func ParseEnvFile(path string) ([]string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("cannot read environment file %q: %w", path, err)
	}
	seen := make(map[string]bool)
	var entries []string
	for i, raw := range strings.Split(string(data), "\n") {
		line := strings.TrimSpace(strings.TrimSuffix(raw, "\r"))
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		eq := strings.IndexByte(line, '=')
		if eq <= 0 {
			return nil, fmt.Errorf("environment file %q line %d: expected KEY=VALUE", path, i+1)
		}
		key := strings.TrimSpace(line[:eq])
		if !envNamePattern.MatchString(key) {
			return nil, fmt.Errorf("environment file %q line %d: invalid variable name %q", path, i+1, key)
		}
		if seen[key] {
			return nil, fmt.Errorf("environment file %q line %d: duplicate variable %q", path, i+1, key)
		}
		seen[key] = true
		value := strings.TrimSpace(line[eq+1:])
		if len(value) >= 2 {
			if (value[0] == '"' && value[len(value)-1] == '"') || (value[0] == '\'' && value[len(value)-1] == '\'') {
				value = value[1 : len(value)-1]
			}
		}
		entries = append(entries, key+"="+value)
	}
	return entries, nil
}

// CheckEnvFile verifies that an environment file exists, is readable and
// provides the configured bearer-token variable either directly (NAME=...) or
// through the token-file convention (NAME_FILE=/path/to/secret). On Linux the
// file must not be readable by group or other users. It returns the parsed
// entries for the Windows service environment.
func CheckEnvFile(path, tokenEnv string) ([]string, error) {
	absPath, err := filepath.Abs(path)
	if err != nil {
		return nil, fmt.Errorf("cannot resolve environment file path %q: %w", path, err)
	}
	info, err := os.Stat(absPath)
	if err != nil {
		return nil, fmt.Errorf("cannot access environment file %q: %w", absPath, err)
	}
	if info.IsDir() {
		return nil, fmt.Errorf("environment file %q is a directory", absPath)
	}
	if runtime.GOOS == "linux" && info.Mode().Perm()&0o077 != 0 {
		return nil, fmt.Errorf("environment file %q is accessible by group or others (mode %04o); restrict it with chmod 600", absPath, info.Mode().Perm())
	}
	entries, err := ParseEnvFile(absPath)
	if err != nil {
		return nil, err
	}
	if tokenEnv != "" {
		keys := make(map[string]bool, len(entries))
		for _, entry := range entries {
			if eq := strings.IndexByte(entry, '='); eq > 0 {
				keys[entry[:eq]] = true
			}
		}
		if !keys[tokenEnv] && !keys[tokenEnv+"_FILE"] {
			return nil, fmt.Errorf("environment file %q must define %s or %s for server.auth.token_env", absPath, tokenEnv, tokenEnv+"_FILE")
		}
	}
	return entries, nil
}

// normalizeStartMode validates and normalizes the start mode. Windows also
// accepts "delayed"; Linux accepts "auto" and "manual".
func normalizeStartMode(mode string, allowDelayed bool) (string, error) {
	switch strings.ToLower(strings.TrimSpace(mode)) {
	case "", "auto", "automatic":
		return "auto", nil
	case "manual", "demand":
		return "manual", nil
	case "delayed":
		if allowDelayed {
			return "delayed", nil
		}
		return "", fmt.Errorf("start mode %q is only supported on Windows", mode)
	default:
		return "", fmt.Errorf("invalid start mode %q (expected auto or manual%s)", mode, map[bool]string{true: " or delayed", false: ""}[allowDelayed])
	}
}

// wrapPermissionError adds an actionable permission hint when the underlying
// error is an access-denied error.
func wrapPermissionError(err error, hint string) error {
	if err == nil {
		return nil
	}
	lower := strings.ToLower(err.Error())
	if errors.Is(err, os.ErrPermission) ||
		strings.Contains(lower, "access is denied") ||
		strings.Contains(lower, "permission denied") ||
		strings.Contains(lower, "access denied") ||
		strings.Contains(lower, "interactive authentication required") ||
		strings.Contains(lower, "must be root") {
		return fmt.Errorf("%w: %v (%s)", errAccessDenied, err, hint)
	}
	return err
}
