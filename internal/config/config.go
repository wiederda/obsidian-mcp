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
	"path/filepath"
	"regexp"
	"strings"
)

// Defaults used when a value is missing from the configuration file.
const (
	DefaultServerAddress = "127.0.0.1"
	DefaultServerPort    = 49190
	DefaultStoragePath   = "data/feedback.db"
)

// EnvConfigPath is the environment variable that points to the configuration
// file when no -config flag is given.
const EnvConfigPath = "OBSIDIAN_MCP_CONFIG"

// Config is the central configuration document.
type Config struct {
	Vault   VaultConfig   `json:"vault"`
	Storage StorageConfig `json:"storage"`
	Server  ServerConfig  `json:"server"`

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
	Address string `json:"address"`
	Port    int    `json:"port"`
}

// hostnamePattern matches simple DNS host names. IP literals are validated
// with net.ParseIP instead.
var hostnamePattern = regexp.MustCompile(`^[a-zA-Z0-9]([a-zA-Z0-9.-]*[a-zA-Z0-9])?$`)

// Default returns a configuration with all defaults applied. Vault.Path has no
// default and must always be configured.
func Default() Config {
	return Config{
		Storage: StorageConfig{Path: DefaultStoragePath},
		Server:  ServerConfig{Address: DefaultServerAddress, Port: DefaultServerPort},
	}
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
	} else if info, err := os.Stat(c.Vault.Path); err != nil {
		problems = append(problems, fmt.Errorf("vault.path %q is not accessible: %w", c.Vault.Path, err))
	} else if !info.IsDir() {
		problems = append(problems, fmt.Errorf("vault.path %q is not a directory", c.Vault.Path))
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

	return errors.Join(problems...)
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
