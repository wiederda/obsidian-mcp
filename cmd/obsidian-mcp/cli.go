package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"log/slog"

	"obsidian-mcp/internal/config"
	"obsidian-mcp/internal/core"
	"obsidian-mcp/internal/feedback"
	"obsidian-mcp/internal/filesystem"
	"obsidian-mcp/internal/mcp"
	"obsidian-mcp/internal/storage"
)

// Exit codes of the command line interface.
const (
	exitOK    = 0
	exitError = 1
	exitUsage = 2
)

// run executes one command line invocation and returns the process exit code.
// stdin is only read in stdio mode. stdout carries command results and, in
// stdio mode, exclusively MCP protocol messages; all diagnostics go to stderr.
func run(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprintf(stderr, "%s: no command given\n\n", core.Name)
		printUsage(stderr)
		return exitUsage
	}

	switch args[0] {
	case "version", "-v", "--version":
		fmt.Fprintln(stdout, core.VersionLine())
		return exitOK
	case "config":
		return runConfig(args[1:], stdout, stderr)
	case "stdio":
		return runStdio(ctx, args[1:], stdin, stdout, stderr)
	case "serve":
		return runPendingMode("serve", args[1:], stderr)
	case "service":
		return runService(args[1:], stdout, stderr)
	case "help", "-h", "--help":
		printUsage(stdout)
		return exitOK
	default:
		fmt.Fprintf(stderr, "%s: unknown command %q\n\n", core.Name, args[0])
		printUsage(stderr)
		return exitUsage
	}
}

// runConfig loads and validates the configuration and prints the effective
// values with all paths resolved to absolute paths.
func runConfig(args []string, stdout, stderr io.Writer) int {
	fs, configPath := newFlagSet("config", stderr)
	if err := fs.Parse(args); err != nil {
		return exitUsage
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(stderr, "%s: unexpected argument %q\n", core.Name, fs.Arg(0))
		return exitUsage
	}

	cfg, code := loadConfig(*configPath, stderr)
	if code != exitOK {
		return code
	}
	vault, code := openVault(cfg, stderr)
	if code != exitOK {
		return code
	}

	effective, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		fmt.Fprintf(stderr, "%s: cannot print configuration: %v\n", core.Name, err)
		return exitError
	}
	fmt.Fprintf(stdout, "configuration file: %s\nvault root: %s\n%s\n", cfg.SourcePath, vault.Root(), effective)
	return exitOK
}

// openVault opens the configured vault at program start. It validates that
// the directory exists and is readable and returns a handle bound to its
// normalized, absolute path.
func openVault(cfg config.Config, stderr io.Writer) (*filesystem.Vault, int) {
	vault, err := filesystem.Open(cfg.Vault.Path)
	if err != nil {
		fmt.Fprintf(stderr, "%s: %v\n", core.Name, err)
		return nil, exitError
	}
	return vault, exitOK
}

// runStdio loads the configuration, opens the vault and serves the MCP
// protocol over STDIN/STDOUT until the client closes STDIN or ctx is
// cancelled. STDOUT is reserved for protocol messages; startup errors and
// logs go to STDERR. On a clean shutdown the exit code is 0.
func runStdio(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	fs, configPath := newFlagSet("stdio", stderr)
	if err := fs.Parse(args); err != nil {
		return exitUsage
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(stderr, "%s: unexpected argument %q\n", core.Name, fs.Arg(0))
		return exitUsage
	}

	cfg, code := loadConfig(*configPath, stderr)
	if code != exitOK {
		return code
	}
	vault, code := openVault(cfg, stderr)
	if code != exitOK {
		return code
	}

	logger := slog.New(slog.NewTextHandler(stderr, &slog.HandlerOptions{Level: slog.LevelWarn}))

	// The SQLite database is opened and migrated at startup so an unusable or
	// corrupt storage location is reported before the MCP session begins.
	store, err := storage.Open(cfg.Storage.Path)
	if err != nil {
		fmt.Fprintf(stderr, "%s: %v\n", core.Name, err)
		return exitError
	}
	defer func() {
		if cerr := store.Close(); cerr != nil {
			logger.Warn("cannot close storage cleanly", "error", cerr)
		}
	}()

	srv := mcp.NewServer(vault, mcp.Options{
		Version:  core.Version,
		Logger:   logger,
		Feedback: feedback.New(store),
	})
	if err := mcp.Serve(ctx, srv, stdin, stdout); err != nil {
		logger.Error("mcp stdio server stopped", "error", err)
		return exitError
	}
	return exitOK
}

// runService prepares the CLI for the later operating system service
// management. The service command group and its subcommands are registered and
// documented, but they do not install, remove or query a real service yet
// (that is part of Auftrag 8).
func runService(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprintf(stderr, "%s: missing service subcommand\n\n", core.Name)
		printServiceUsage(stderr)
		return exitUsage
	}

	switch args[0] {
	case "help", "-h", "--help":
		printServiceUsage(stdout)
		return exitOK
	case "install", "uninstall", "status":
		sub := args[0]
		rest := args[1:]
		for _, arg := range rest {
			if arg == "-h" || arg == "--help" {
				printServiceSubcommandUsage(stdout, sub)
				return exitOK
			}
		}

		fs, _ := newFlagSet("service "+sub, stderr)
		if err := fs.Parse(rest); err != nil {
			return exitUsage
		}
		if fs.NArg() > 0 {
			fmt.Fprintf(stderr, "%s: unexpected argument %q\n", core.Name, fs.Arg(0))
			return exitUsage
		}

		fmt.Fprintf(stderr, "%s: service %q is not implemented yet.\n", core.Name, sub)
		fmt.Fprintln(stderr, "Service management for Windows SCM and Linux systemd will be added in Auftrag 8.")
		return exitError
	default:
		fmt.Fprintf(stderr, "%s: unknown service subcommand %q\n\n", core.Name, args[0])
		printServiceUsage(stderr)
		return exitUsage
	}
}

func printServiceUsage(w io.Writer) {
	fmt.Fprintf(w, `%s service - manage the operating system service (not implemented yet)

Usage:
  %s service <subcommand> [flags]

Subcommands:
  install     Install the operating system service. Not implemented yet.
  uninstall   Remove the operating system service. Not implemented yet.
  status      Show installation and running status. Not implemented yet.
  help        Show this help.

Flags:
  -config <path>   Path to the JSON configuration file.
`, core.Name, core.Name)
}

func printServiceSubcommandUsage(w io.Writer, sub string) {
	description := map[string]string{
		"install":   "Install the operating system service.",
		"uninstall": "Remove the operating system service.",
		"status":    "Show installation and running status.",
	}[sub]
	fmt.Fprintf(w, "Usage: %s service %s [flags]\n\n%s\n\nFlags:\n  -config <path>   Path to the JSON configuration file.\n\nNot implemented yet; service management will be added in Auftrag 8.\n", core.Name, sub, description)
}

// runPendingMode handles the serve command. It validates the configuration,
// but the HTTP transport is reserved for a later milestone. Nothing pretends
// to speak MCP.
func runPendingMode(mode string, args []string, stderr io.Writer) int {
	fs, configPath := newFlagSet(mode, stderr)
	if err := fs.Parse(args); err != nil {
		return exitUsage
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(stderr, "%s: unexpected argument %q\n", core.Name, fs.Arg(0))
		return exitUsage
	}

	cfg, code := loadConfig(*configPath, stderr)
	if code != exitOK {
		return code
	}
	// The vault is opened at startup so an inaccessible vault is reported
	// before any transport would start.
	if _, code := openVault(cfg, stderr); code != exitOK {
		return code
	}

	fmt.Fprintf(stderr, "%s: mode %q is not implemented yet.\n", core.Name, mode)
	fmt.Fprintln(stderr, "The MCP server is currently available over STDIO only (command \"stdio\").")
	fmt.Fprintln(stderr, "The HTTP transport will be added in a later milestone.")
	return exitError
}

func loadConfig(explicitPath string, stderr io.Writer) (config.Config, int) {
	path, err := config.ResolvePath(explicitPath)
	if err != nil {
		fmt.Fprintf(stderr, "%s: %v\n", core.Name, err)
		return config.Config{}, exitError
	}

	cfg, err := config.Load(path)
	if err != nil {
		fmt.Fprintf(stderr, "%s: %v\n", core.Name, err)
		if explicitPath == "" {
			fmt.Fprintf(stderr, "Set -config <path> or %s to use a different configuration file.\n", config.EnvConfigPath)
		}
		return config.Config{}, exitError
	}
	return cfg, exitOK
}

func newFlagSet(command string, stderr io.Writer) (*flag.FlagSet, *string) {
	fs := flag.NewFlagSet(core.Name+" "+command, flag.ContinueOnError)
	fs.SetOutput(stderr)
	configPath := fs.String("config", "", "path to the JSON configuration file")
	fs.Usage = func() {
		fmt.Fprintf(stderr, "Usage: %s %s [flags]\n\nFlags:\n", core.Name, command)
		fs.PrintDefaults()
	}
	return fs, configPath
}

func printUsage(w io.Writer) {
	fmt.Fprintf(w, `%s - local Obsidian vault access for MCP clients

Usage:
  %s <command> [flags]

Commands:
  version   Print the program version.
  config    Load and validate the configuration and print the effective values.
  stdio     Run the MCP server over STDIO (STDIN/STDOUT).
  serve     Run the MCP server over HTTP. Not implemented yet.
  service   Manage the operating system service (install, uninstall, status).
            Not implemented yet.
  help      Show this help.

Flags:
  -config <path>   Path to the JSON configuration file.
                   Defaults to $%s or the platform specific user configuration directory.

Diagnostics are written to STDERR. STDOUT is reserved for command results and,
in stdio mode, exclusively for MCP protocol messages.
`, core.Name, core.Name, config.EnvConfigPath)
}
