// Package config loads and validates the JSON configuration of obsidian-mcp.
//
// The configuration file is the single source of truth for the vault location,
// the future SQLite storage and the HTTP server address. Relative paths in the
// file are resolved against the directory that contains the configuration file,
// so a configuration can be moved together with its data directory.
package config

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"syscall"
	"time"

	"obsidian-mcp/internal/core"
)

// Defaults used when a value is missing from the configuration file.
const (
	DefaultServerAddress   = "127.0.0.1"
	DefaultServerPort      = 49190
	DefaultServerPath      = "/mcp"
	DefaultShutdownTimeout = "10s"
	DefaultStoragePath     = "data/feedback.db"
)

// EnvConfigPath is the environment variable that points to the configuration
// file when no -config flag is given.
const EnvConfigPath = "OBSIDIAN_MCP_CONFIG"

// Config is the central configuration document.
type Config struct {
	Vault   VaultConfig   `json:"vault"`
	Storage StorageConfig `json:"storage"`
	Server  ServerConfig  `json:"server"`
	Logging LoggingConfig `json:"logging"`

	// SourcePath is the absolute path of the configuration file the values
	// were read from. It is not part of the JSON document.
	SourcePath string `json:"-"`
}

// VaultConfig describes the Obsidian vault that is served later.
type VaultConfig struct {
	Path string `json:"path"`
}

// StorageConfig describes the SQLite database used for additional
// application data. It never replaces the Markdown files.
type StorageConfig struct {
	Path string `json:"path"`
}

// ServerConfig describes the HTTP listener used by the serve mode.
type ServerConfig struct {
	Address string     `json:"address"`
	Port    int        `json:"port"`
	Path    string     `json:"path"`
	Auth    AuthConfig `json:"auth"`
	// ShutdownTimeout is a Go duration string such as "10s" that bounds the
	// graceful HTTP shutdown. Empty in a manually built Config means the
	// default; Parse always applies DefaultShutdownTimeout.
	ShutdownTimeout string `json:"shutdown_timeout,omitempty"`
}

// LoggingConfig configures the optional shared log file. When Path is empty,
// diagnostics go to STDERR only (and to the journal or container log driver
// when the process is managed by systemd or Docker). The log file is written
// with the same slog logger as STDERR, never through a separate logging stack.
type LoggingConfig struct {
	Path string `json:"path,omitempty"`
}

// AuthConfig configures bearer-token authentication for the HTTP transport.
// The token itself is never stored in the configuration file; only the name of
// the environment variable that contains it is configured.
type AuthConfig struct {
	TokenEnv string `json:"token_env,omitempty"`
}

// hostnamePattern matches simple DNS host names. IP literals are validated
// with net.ParseIP instead.
var hostnamePattern = regexp.MustCompile(`^[a-zA-Z0-9]([a-zA-Z0-9.-]*[a-zA-Z0-9])?$`)

// envNamePattern matches portable environment variable names.
var envNamePattern = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// Default returns a configuration with all defaults applied. Vault.Path has no
// default and must always be configured.
func Default() Config {
	return Config{
		Storage: StorageConfig{Path: DefaultStoragePath},
		Server: ServerConfig{
			Address:         DefaultServerAddress,
			Port:            DefaultServerPort,
			Path:            DefaultServerPath,
			ShutdownTimeout: DefaultShutdownTimeout,
		},
	}
}

// ShutdownTimeoutDuration returns the parsed graceful HTTP shutdown timeout.
// An empty or invalid value falls back to 10 seconds; Load and Parse report
// invalid values during validation.
func (c Config) ShutdownTimeoutDuration() time.Duration {
	if c.Server.ShutdownTimeout == "" {
		return 10 * time.Second
	}
	d, err := time.ParseDuration(c.Server.ShutdownTimeout)
	if err != nil || d <= 0 {
		return 10 * time.Second
	}
	return d
}

// DefaultPath returns the platform specific location of the configuration
// file:
//
//   - Windows: %AppData%\obsidian-mcp\config.json
//   - Linux:   $XDG_CONFIG_HOME/obsidian-mcp/config.json or ~/.config/obsidian-mcp/config.json
func DefaultPath() (string, error) {
	dir, err := os.UserConfigDir()
	if err != nil {
		return "", fmt.Errorf("cannot determine user configuration directory: %w", err)
	}
	return filepath.Join(dir, "obsidian-mcp", "config.json"), nil
}

// ResolvePath determines the configuration file to use. An explicit path (for
// example from -config) wins, then the OBSIDIAN_MCP_CONFIG environment
// variable, then DefaultPath.
func ResolvePath(explicit string) (string, error) {
	if explicit != "" {
		return explicit, nil
	}
	if fromEnv := os.Getenv(EnvConfigPath); fromEnv != "" {
		return fromEnv, nil
	}
	return DefaultPath()
}

// Load reads, normalizes and validates the configuration file at path.
func Load(path string) (Config, error) {
	absPath, err := filepath.Abs(path)
	if err != nil {
		return Config{}, fmt.Errorf("cannot resolve configuration file path %q: %w", path, err)
	}

	data, err := os.ReadFile(absPath)
	if err != nil {
		return Config{}, fmt.Errorf("cannot read configuration file %q: %w", path, err)
	}

	cfg, err := Parse(data)
	if err != nil {
		return Config{}, fmt.Errorf("configuration file %q: %w", path, err)
	}

	cfg.SourcePath = absPath
	cfg.resolvePaths(filepath.Dir(absPath))

	if err := cfg.Validate(); err != nil {
		return Config{}, fmt.Errorf("configuration file %q is invalid:\n%w", path, err)
	}
	return cfg, nil
}

// Parse decodes a JSON configuration document and applies defaults. It does
// not touch the file system and does not validate the values.
func Parse(data []byte) (Config, error) {
	cfg := Default()

	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&cfg); err != nil {
		return Config{}, fmt.Errorf("invalid JSON: %w", err)
	}
	if err := dec.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		return Config{}, errors.New("invalid JSON: unexpected data after the configuration object")
	}
	return cfg, nil
}

// resolvePaths makes all configured paths absolute. Relative paths are
// resolved against baseDir, the directory of the configuration file.
func (c *Config) resolvePaths(baseDir string) {
	c.Vault.Path = resolvePath(baseDir, c.Vault.Path)
	c.Storage.Path = resolvePath(baseDir, c.Storage.Path)
	c.Logging.Path = resolvePath(baseDir, c.Logging.Path)
}

func resolvePath(baseDir, path string) string {
	if path == "" {
		return ""
	}
	if filepath.IsAbs(path) {
		return filepath.Clean(path)
	}
	return filepath.Clean(filepath.Join(baseDir, path))
}

// Validate checks the configuration values and reports all problems at once,
// so a user does not have to fix them one error message at a time.
func (c Config) Validate() error {
	var problems []error

	if c.Vault.Path == "" {
		problems = append(problems, errors.New("vault.path must be set"))
	} else if err := validateVaultPathSetting(c.Vault.Path); err != nil {
		problems = append(problems, err)
	}

	switch {
	case c.Storage.Path == "":
		problems = append(problems, errors.New("storage.path must be set"))
	default:
		if info, err := os.Stat(c.Storage.Path); err == nil {
			if info.IsDir() {
				problems = append(problems, fmt.Errorf("storage.path %q is a directory, a database file is expected", c.Storage.Path))
			}
		} else if !errors.Is(err, fs.ErrNotExist) {
			problems = append(problems, fmt.Errorf("storage.path %q is not accessible: %w", c.Storage.Path, err))
		} else if parent := filepath.Dir(c.Storage.Path); !isDirectory(parent) {
			problems = append(problems, fmt.Errorf("storage.path %q: parent directory %q does not exist", c.Storage.Path, parent))
		}
		if c.Vault.Path != "" && pathInside(c.Vault.Path, c.Storage.Path) {
			problems = append(problems, fmt.Errorf("storage.path %q must not be inside vault.path %q", c.Storage.Path, c.Vault.Path))
		}
	}

	switch {
	case c.Server.Address == "":
		problems = append(problems, errors.New("server.address must be set"))
	case net.ParseIP(c.Server.Address) == nil && !hostnamePattern.MatchString(c.Server.Address):
		problems = append(problems, fmt.Errorf("server.address %q is neither an IP address nor a host name", c.Server.Address))
	}

	if c.Server.Port < 1 || c.Server.Port > 65535 {
		problems = append(problems, fmt.Errorf("server.port %d is outside the valid range 1-65535", c.Server.Port))
	}

	if err := validateEndpointPath(c.Server.Path); err != nil {
		problems = append(problems, err)
	}

	if c.Server.Auth.TokenEnv != "" && !envNamePattern.MatchString(c.Server.Auth.TokenEnv) {
		problems = append(problems, fmt.Errorf("server.auth.token_env %q is not a valid environment variable name", c.Server.Auth.TokenEnv))
	}

	if c.Server.ShutdownTimeout != "" {
		d, err := time.ParseDuration(c.Server.ShutdownTimeout)
		if err != nil {
			problems = append(problems, fmt.Errorf("server.shutdown_timeout %q is not a valid duration: %w", c.Server.ShutdownTimeout, err))
		} else if d <= 0 {
			problems = append(problems, fmt.Errorf("server.shutdown_timeout %q must be greater than zero", c.Server.ShutdownTimeout))
		}
	}

	if c.Logging.Path != "" {
		if info, err := os.Stat(c.Logging.Path); err == nil {
			if info.IsDir() {
				problems = append(problems, fmt.Errorf("logging.path %q is a directory, a log file is expected", c.Logging.Path))
			}
		} else if !errors.Is(err, fs.ErrNotExist) {
			problems = append(problems, fmt.Errorf("logging.path %q is not accessible: %w", c.Logging.Path, err))
		} else if parent := filepath.Dir(c.Logging.Path); !isDirectory(parent) {
			problems = append(problems, fmt.Errorf("logging.path %q: parent directory %q does not exist", c.Logging.Path, parent))
		}
		if c.Storage.Path != "" && filepath.Clean(c.Logging.Path) == filepath.Clean(c.Storage.Path) {
			problems = append(problems, fmt.Errorf("logging.path %q must not be the same file as storage.path", c.Logging.Path))
		}
		if c.Vault.Path != "" && pathInside(c.Vault.Path, c.Logging.Path) {
			problems = append(problems, fmt.Errorf("logging.path %q must not be inside vault.path %q", c.Logging.Path, c.Vault.Path))
		}
	}

	return errors.Join(problems...)
}

// validateEndpointPath accepts only a clean, absolute URL path without query,
// fragment, backslashes or ServeMux wildcard syntax.
func validateEndpointPath(p string) error {
	if p == "" {
		return errors.New("server.path must be set")
	}
	if !strings.HasPrefix(p, "/") {
		return fmt.Errorf("server.path %q must start with '/'", p)
	}
	if strings.ContainsAny(p, "?#\\{}") || strings.ContainsAny(p, " \t\r\n") || strings.ContainsRune(p, 0) {
		return fmt.Errorf("server.path %q contains unsupported characters", p)
	}
	if path.Clean(p) != p {
		return fmt.Errorf("server.path %q must not contain duplicate or trailing slashes", p)
	}
	if p == core.HealthPath {
		return fmt.Errorf("server.path %q is reserved for the HTTP health endpoint", p)
	}
	return nil
}

// validateVaultPathSetting separates configuration errors from temporary
// vault unavailability. Empty/invalid paths and paths that exist as a
// non-directory (or whose existing ancestor is a non-directory) are
// configuration errors. A missing, permission-denied or transport-unreachable
// directory is accepted here because the server starts in degraded mode and
// reports vault availability separately.
func validateVaultPathSetting(path string) error {
	if strings.TrimSpace(path) == "" {
		return errors.New("vault.path must be set")
	}
	if strings.ContainsRune(path, 0) {
		return fmt.Errorf("vault.path %q contains a NUL byte", path)
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return fmt.Errorf("vault.path %q is invalid: %w", path, err)
	}
	if info, err := os.Stat(abs); err == nil {
		if !info.IsDir() {
			return fmt.Errorf("vault.path %q is not a directory", path)
		}
		return nil
	} else if isInvalidPathError(err) {
		return fmt.Errorf("vault.path %q is invalid: %w", path, err)
	}
	for dir := filepath.Dir(abs); ; dir = filepath.Dir(dir) {
		info, err := os.Stat(dir)
		if err == nil {
			if !info.IsDir() {
				return fmt.Errorf("vault.path %q has non-directory ancestor %q", path, dir)
			}
			break
		}
		if errors.Is(err, fs.ErrNotExist) ||
			errors.Is(err, syscall.ENOTDIR) {
			parent := filepath.Dir(dir)
			if parent == dir {
				break
			}
			continue
		}
		if isInvalidPathError(err) {
			return fmt.Errorf("vault.path %q is invalid: %w", path, err)
		}
		// Permission and transport errors are runtime availability problems.
		break
	}
	return nil
}

func isInvalidPathError(err error) bool {
	if errors.Is(err, fs.ErrInvalid) || errors.Is(err, syscall.EINVAL) {
		return true
	}
	// On Windows an invalid file name character (for example <, >, |, *)
	// is reported as ERROR_INVALID_NAME rather than fs.ErrInvalid.
	return runtime.GOOS == "windows" && errors.Is(err, syscall.Errno(123))
}

func isDirectory(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.IsDir()
}

// pathInside reports whether target is equal to or below base. Both paths are
// expected to be absolute; filesystem errors are treated as "not inside".
func pathInside(base, target string) bool {
	rel, err := filepath.Rel(base, target)
	if err != nil {
		return false
	}
	if rel == "." {
		return true
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}
