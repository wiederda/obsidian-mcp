package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"obsidian-mcp/internal/config"
	"obsidian-mcp/internal/core"
	"obsidian-mcp/internal/feedback"
	"obsidian-mcp/internal/filesystem"
	"obsidian-mcp/internal/mcp"
	"obsidian-mcp/internal/service"
	"obsidian-mcp/internal/storage"
)

// Exit codes of the command line interface.
const (
	exitOK    = 0
	exitError = 1
	exitUsage = 2
)

// serviceManagerFactory creates the platform service manager. It is a
// variable so tests can substitute a fake manager without touching the real
// Windows SCM or systemd.
var serviceManagerFactory = func() service.Manager { return service.DefaultManager() }

// monitorInterval controls the low-frequency availability probe interval.
// It defaults to mcp.DefaultMonitorInterval and is a variable so tests can
// use a short interval without changing the production default.
var monitorInterval = mcp.DefaultMonitorInterval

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
		return runServe(ctx, args[1:], stderr)
	case "healthcheck":
		return runHealthcheck(args[1:], stdout, stderr)
	case "service":
		return runService(ctx, args[1:], stdout, stderr)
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

// openVault binds the configured vault path. Structural configuration errors
// (invalid paths, a non-directory path) fail startup; a temporarily missing
// or inaccessible directory is accepted as an unavailable vault so the MCP
// server can start, report the degraded status and recover later.
func openVault(cfg config.Config, stderr io.Writer) (*filesystem.Vault, int) {
	vault, err := filesystem.OpenConfigured(cfg.Vault.Path)
	if err != nil {
		fmt.Fprintf(stderr, "%s: %v\n", core.Name, err)
		return nil, exitError
	}
	return vault, exitOK
}

// newAppLogger creates the single shared slog logger used by all modes. When
// logging.path is configured, the same logger writes to STDERR and to the
// append-only log file; no second logging implementation exists.
func newAppLogger(stderr io.Writer, cfg config.Config, level slog.Level) (*slog.Logger, func(), error) {
	opts := &slog.HandlerOptions{Level: level}
	if cfg.Logging.Path == "" {
		return slog.New(slog.NewTextHandler(stderr, opts)), func() {}, nil
	}
	f, err := os.OpenFile(cfg.Logging.Path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o640)
	if err != nil {
		return nil, nil, fmt.Errorf("cannot open log file %q: %w", cfg.Logging.Path, err)
	}
	logger := slog.New(slog.NewTextHandler(io.MultiWriter(stderr, f), opts))
	closeFn := func() {
		if cerr := f.Close(); cerr != nil {
			fmt.Fprintf(stderr, "%s: cannot close log file %q: %v\n", core.Name, cfg.Logging.Path, cerr)
		}
	}
	return logger, closeFn, nil
}

// runStdio loads the configuration, opens the vault and serves the MCP
// protocol over STDIN/STDOUT until the client closes STDIN or ctx is
// cancelled. STDOUT is reserved for protocol messages; startup errors and
// logs go to STDERR (and optionally the configured log file). On a clean
// shutdown the exit code is 0.
func runStdio(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	fs, configPath := newFlagSet("stdio", stderr)
	if err := fs.Parse(args); err != nil {
		return exitUsage
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(stderr, "%s: unexpected argument %q\n", core.Name, fs.Arg(0))
		return exitUsage
	}
	// Only the real STDIO process belongs to a launching client. Injected
	// streams can be used by an embedding process with a different lifetime.
	if stdin == os.Stdin && stdout == os.Stdout {
		var stop context.CancelFunc
		ctx, stop = watchStdioParent(ctx)
		defer stop()
	}

	cfg, code := loadConfig(*configPath, stderr)
	if code != exitOK {
		return code
	}
	vault, code := openVault(cfg, stderr)
	if code != exitOK {
		return code
	}

	logger, closeLog, err := newAppLogger(stderr, cfg, slog.LevelWarn)
	if err != nil {
		fmt.Fprintf(stderr, "%s: %v\n", core.Name, err)
		return exitError
	}
	defer closeLog()

	// The SQLite database is opened and migrated at startup so an unusable or
	// corrupt storage location is reported before the MCP session begins.
	store, err := storage.Open(cfg.Storage.Path)
	if err != nil {
		fmt.Fprintf(stderr, "%s: %v\n", core.Name, err)
		logger.Error("start failed", "error", err)
		return exitError
	}
	defer func() {
		if cerr := store.Close(); cerr != nil {
			logger.Warn("cannot close storage cleanly", "error", cerr)
		}
	}()

	monitorCtx, stopMonitor := context.WithCancel(ctx)
	defer stopMonitor()
	srv := mcp.NewServer(vault, mcp.Options{
		Version:         core.Version,
		Logger:          logger,
		Feedback:        feedback.New(store),
		Context:         monitorCtx,
		MonitorInterval: monitorInterval,
	})
	if err := mcp.Serve(ctx, srv, stdin, stdout); err != nil {
		logger.Error("mcp stdio server stopped", "error", err)
		return exitError
	}
	return exitOK
}

// runServe loads the configuration, opens the vault and the central SQLite
// storage and serves the MCP protocol over Streamable HTTP on the configured
// address, port and path. It blocks until ctx is cancelled (for example by
// Ctrl+C or SIGTERM), then shuts the HTTP server and SQLite down cleanly.
//
// On Windows the same command is also the entry point used by the SCM: when
// the process was started by the Service Control Manager, it connects to the
// SCM and reports start, running and stop states there instead of relying on
// console signals. On Linux systemd stops the process with SIGTERM, which
// cancels ctx exactly like a manual serve.
//
// Non-loopback bind addresses require bearer-token authentication configured
// through server.auth.token_env; the token is read from the environment (or a
// protected file named by <token_env>_FILE) and never written to logs or error
// messages.
func runServe(ctx context.Context, args []string, stderr io.Writer) int {
	if handled, code := runServeAsPlatformService(args, stderr); handled {
		return code
	}
	fs, configPath := newFlagSet("serve", stderr)
	if err := fs.Parse(args); err != nil {
		return exitUsage
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(stderr, "%s: unexpected argument %q\n", core.Name, fs.Arg(0))
		return exitUsage
	}
	return runServeWithConfig(ctx, *configPath, stderr, false, nil)
}

// runServeWithConfig is the single HTTP serve implementation shared by manual
// `serve`, the Windows SCM handler and (through systemd ExecStart) Linux. It
// never changes tool logic or opens a second server runtime.
func runServeWithConfig(ctx context.Context, configPath string, stderr io.Writer, serviceMode bool, ready func(net.Addr)) int {
	cfg, code := loadConfig(configPath, stderr)
	if code != exitOK {
		return code
	}

	logger, closeLog, err := newAppLogger(stderr, cfg, slog.LevelInfo)
	if err != nil {
		fmt.Fprintf(stderr, "%s: %v\n", core.Name, err)
		return exitError
	}
	defer closeLog()

	if serviceMode {
		logger.Info("service starting", "service", service.Name, "config", cfg.SourcePath)
	} else {
		logger.Info("MCP HTTP server starting", "config", cfg.SourcePath)
	}

	startFailed := func(err error) int {
		fmt.Fprintf(stderr, "%s: %v\n", core.Name, err)
		logger.Error("start failed", "error", err)
		return exitError
	}

	authToken, err := resolveHTTPAuthToken(cfg)
	if err != nil {
		return startFailed(err)
	}
	if !mcp.IsLoopbackAddress(cfg.Server.Address) && authToken == "" {
		err := fmt.Errorf("refusing to bind HTTP server to non-loopback address %q without authentication", cfg.Server.Address)
		fmt.Fprintf(stderr, "%s: %v\n", core.Name, err)
		fmt.Fprintln(stderr, "Configure server.auth.token_env and export the bearer token, or bind to a loopback address such as 127.0.0.1.")
		logger.Error("start failed", "error", err)
		return exitError
	}

	vault, code := openVault(cfg, stderr)
	if code != exitOK {
		logger.Error("start failed", "error", "vault is not accessible")
		return code
	}
	store, err := storage.Open(cfg.Storage.Path)
	if err != nil {
		return startFailed(err)
	}
	defer func() {
		if cerr := store.Close(); cerr != nil {
			logger.Warn("cannot close storage cleanly", "error", cerr)
		}
	}()

	monitorCtx, stopMonitor := context.WithCancel(ctx)
	defer stopMonitor()
	srv := mcp.NewServer(vault, mcp.Options{
		Version:         core.Version,
		Logger:          logger,
		Feedback:        feedback.New(store),
		Context:         monitorCtx,
		MonitorInterval: monitorInterval,
	})
	readyWrapper := func(addr net.Addr) {
		if serviceMode {
			logger.Info("service started", "service", service.Name, "address", addr.String())
		}
		if ready != nil {
			ready(addr)
		}
	}
	if err := mcp.ServeHTTP(ctx, srv, mcp.HTTPOptions{
		Address:         cfg.Server.Address,
		Port:            cfg.Server.Port,
		Path:            cfg.Server.Path,
		AuthToken:       authToken,
		Logger:          logger,
		ShutdownTimeout: cfg.ShutdownTimeoutDuration(),
		Ready:           readyWrapper,
	}); err != nil {
		if serviceMode {
			logger.Error("service stopped unexpectedly", "service", service.Name, "error", err)
		} else {
			logger.Error("mcp http server stopped with error", "error", err)
		}
		fmt.Fprintf(stderr, "%s: %v\n", core.Name, err)
		return exitError
	}
	if serviceMode {
		logger.Info("service stopped", "service", service.Name)
	} else {
		logger.Info("MCP HTTP server stopped")
	}
	return exitOK
}

// resolveHTTPAuthToken reads the bearer token from the configured environment
// variable. If that variable is not set, the Docker-secret convention
// <name>_FILE is accepted: the variable contains the path to a file with the
// token. An empty configuration disables authentication (only allowed for
// loopback binds); a configured but unset variable is a startup error.
func resolveHTTPAuthToken(cfg config.Config) (string, error) {
	name := cfg.Server.Auth.TokenEnv
	if name == "" {
		return "", nil
	}
	if token := os.Getenv(name); token != "" {
		return token, nil
	}
	if file := os.Getenv(name + "_FILE"); file != "" {
		data, err := os.ReadFile(file)
		if err != nil {
			return "", fmt.Errorf("cannot read token file for server.auth.token_env %q: %w", name, err)
		}
		token := strings.TrimSpace(string(data))
		if token == "" {
			return "", fmt.Errorf("token file for server.auth.token_env %q is empty", name)
		}
		return token, nil
	}
	return "", fmt.Errorf("server.auth.token_env %q is not set or empty (set %s or %s_FILE)", name, name, name)
}

// parseServeServiceArgs parses the command line stored in the Windows service
// registration: "serve -config <absolute path>".
func parseServeServiceArgs(args []string) (string, error) {
	if len(args) == 0 || args[0] != "serve" {
		return "", fmt.Errorf("unexpected service command line %q; expected: serve -config <path>", strings.Join(args, " "))
	}
	fs := flag.NewFlagSet("serve", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	configPath := fs.String("config", "", "path to the JSON configuration file")
	if err := fs.Parse(args[1:]); err != nil {
		return "", err
	}
	if fs.NArg() > 0 {
		return "", fmt.Errorf("unexpected service argument %q", fs.Arg(0))
	}
	if *configPath == "" {
		return "", errors.New("service command line has no -config path")
	}
	return *configPath, nil
}

// runHealthcheck checks the local HTTP server through its /healthz endpoint.
// It is used by the Docker healthcheck and requires no MCP function. When
// bearer authentication is configured it sends the token from the same
// environment or token file as serve.
func runHealthcheck(args []string, stdout, stderr io.Writer) int {
	fs, configPath := newFlagSet("healthcheck", stderr)
	targetURL := fs.String("url", "", "health endpoint URL (default derived from the configuration)")
	timeout := fs.Duration("timeout", 5*time.Second, "HTTP timeout")
	if err := fs.Parse(args); err != nil {
		return exitUsage
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(stderr, "%s: unexpected argument %q\n", core.Name, fs.Arg(0))
		return exitUsage
	}
	if *timeout <= 0 {
		fmt.Fprintf(stderr, "%s: timeout must be greater than zero\n", core.Name)
		return exitUsage
	}

	cfg, code := loadConfig(*configPath, stderr)
	if code != exitOK {
		return code
	}
	target := *targetURL
	if target == "" {
		target = healthCheckURL(cfg)
	}
	token, err := resolveHTTPAuthToken(cfg)
	if err != nil {
		fmt.Fprintf(stderr, "%s: %v\n", core.Name, err)
		return exitError
	}

	req, err := http.NewRequest(http.MethodGet, target, nil)
	if err != nil {
		fmt.Fprintf(stderr, "%s: invalid healthcheck URL %q: %v\n", core.Name, target, err)
		return exitError
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	client := &http.Client{Timeout: *timeout}
	resp, err := client.Do(req)
	if err != nil {
		fmt.Fprintf(stderr, "%s: healthcheck failed: %v\n", core.Name, err)
		return exitError
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if err != nil {
		fmt.Fprintf(stderr, "%s: healthcheck failed: cannot read response: %v\n", core.Name, err)
		return exitError
	}
	if resp.StatusCode != http.StatusOK {
		fmt.Fprintf(stderr, "%s: healthcheck failed: HTTP status %d\n", core.Name, resp.StatusCode)
		return exitError
	}
	var health struct {
		Status     string `json:"status"`
		Components struct {
			MCP     string `json:"mcp"`
			Vault   string `json:"vault"`
			Storage string `json:"storage"`
		} `json:"components"`
	}
	if err := json.Unmarshal(body, &health); err != nil {
		fmt.Fprintf(stderr, "%s: healthcheck failed: invalid health status response: %v\n", core.Name, err)
		return exitError
	}
	switch health.Status {
	case "ok":
		fmt.Fprintln(stdout, "healthy")
		return exitOK
	case "degraded":
		// The HTTP server is alive and answering. A vault or storage outage is
		// reported explicitly but does not make the container unhealthy, so
		// Docker does not restart the process in a loop while a NAS is away.
		fmt.Fprintf(stdout, "degraded (mcp=%s, vault=%s, storage=%s)\n",
			health.Components.MCP, health.Components.Vault, health.Components.Storage)
		return exitOK
	default:
		fmt.Fprintf(stderr, "%s: healthcheck failed: unexpected health status %q\n", core.Name, health.Status)
		return exitError
	}
}

func healthCheckURL(cfg config.Config) string {
	host := cfg.Server.Address
	switch host {
	case "", "0.0.0.0":
		host = "127.0.0.1"
	case "::":
		host = "::1"
	}
	return "http://" + net.JoinHostPort(host, strconv.Itoa(cfg.Server.Port)) + core.HealthPath
}

// runService implements `service install|uninstall|status` using the native
// platform manager. No local status file is consulted; status and lifecycle
// operations are always delegated to Windows SCM or systemd.
func runService(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprintf(stderr, "%s: missing service subcommand\n\n", core.Name)
		printServiceUsage(stderr)
		return exitUsage
	}

	switch args[0] {
	case "help", "-h", "--help":
		printServiceUsage(stdout)
		return exitOK
	case "install":
		return runServiceInstall(ctx, args[1:], stdout, stderr)
	case "uninstall":
		return runServiceUninstall(ctx, args[1:], stdout, stderr)
	case "status":
		return runServiceStatus(ctx, args[1:], stdout, stderr)
	default:
		fmt.Fprintf(stderr, "%s: unknown service subcommand %q\n\n", core.Name, args[0])
		printServiceUsage(stderr)
		return exitUsage
	}
}

func runServiceInstall(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs, configPath := newFlagSet("service install", stderr)
	userFlag := fs.String("user", "", "service account (default: platform specific low-privilege account)")
	groupFlag := fs.String("group", "", "Linux service group (optional; defaults to the user's primary group)")
	passwordEnv := fs.String("password-env", "", "name of the environment variable containing the Windows service account password")
	startFlag := fs.String("start", "auto", "start mode: auto, manual (Windows also: delayed)")
	envFile := fs.String("env-file", "", "path to a protected KEY=VALUE environment file for the service")
	for _, arg := range args {
		if arg == "-h" || arg == "--help" {
			printServiceSubcommandUsage(stdout, "install")
			return exitOK
		}
	}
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
	logger, closeLog, err := newAppLogger(stderr, cfg, slog.LevelInfo)
	if err != nil {
		fmt.Fprintf(stderr, "%s: %v\n", core.Name, err)
		return exitError
	}
	defer closeLog()

	fail := func(err error) int {
		fmt.Fprintf(stderr, "%s: %v\n", core.Name, err)
		logger.Error("service install failed", "error", err)
		return exitError
	}

	if !mcp.IsLoopbackAddress(cfg.Server.Address) && cfg.Server.Auth.TokenEnv == "" {
		return fail(fmt.Errorf("refusing to install a service that binds to non-loopback address %q without authentication; configure server.auth.token_env first", cfg.Server.Address))
	}
	envPath := ""
	if *envFile != "" {
		abs, err := filepath.Abs(*envFile)
		if err != nil {
			return fail(fmt.Errorf("cannot resolve environment file path %q: %w", *envFile, err))
		}
		if _, err := service.CheckEnvFile(abs, cfg.Server.Auth.TokenEnv); err != nil {
			return fail(err)
		}
		envPath = abs
	} else if cfg.Server.Auth.TokenEnv != "" {
		return fail(fmt.Errorf("server.auth.token_env %q is configured; provide -env-file with a protected KEY=VALUE file defining %s or %s_FILE so the service can read the token", cfg.Server.Auth.TokenEnv, cfg.Server.Auth.TokenEnv, cfg.Server.Auth.TokenEnv))
	}

	executable, err := os.Executable()
	if err != nil {
		return fail(fmt.Errorf("cannot determine the running executable: %w", err))
	}
	if resolved, err := filepath.EvalSymlinks(executable); err == nil {
		executable = resolved
	}
	executable, err = filepath.Abs(executable)
	if err != nil {
		return fail(fmt.Errorf("cannot resolve the executable path: %w", err))
	}

	password := ""
	if *passwordEnv != "" {
		password = os.Getenv(*passwordEnv)
		if password == "" {
			return fail(fmt.Errorf("environment variable %q for -password-env is not set or empty", *passwordEnv))
		}
	}

	mgr := serviceManagerFactory()
	opts := service.InstallOptions{
		ConfigPath:      cfg.SourcePath,
		Executable:      executable,
		User:            *userFlag,
		Group:           *groupFlag,
		Password:        password,
		Start:           *startFlag,
		EnvFile:         envPath,
		ShutdownTimeout: cfg.ShutdownTimeoutDuration(),
	}
	if err := mgr.Install(ctx, opts); err != nil {
		return fail(err)
	}
	logger.Info("service installed",
		"service", service.Name,
		"executable", executable,
		"config", cfg.SourcePath,
		"start", *startFlag,
		"user", opts.User,
	)
	fmt.Fprintf(stdout, "service %q installed\n", service.Name)
	return exitOK
}

func runServiceUninstall(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs, _ := newFlagSet("service uninstall", stderr)
	for _, arg := range args {
		if arg == "-h" || arg == "--help" {
			printServiceSubcommandUsage(stdout, "uninstall")
			return exitOK
		}
	}
	if err := fs.Parse(args); err != nil {
		return exitUsage
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(stderr, "%s: unexpected argument %q\n", core.Name, fs.Arg(0))
		return exitUsage
	}

	mgr := serviceManagerFactory()
	logger := slog.New(slog.NewTextHandler(stderr, &slog.HandlerOptions{Level: slog.LevelInfo}))
	closeLog := func() {}
	if status, err := mgr.Status(ctx); err == nil && status.Installed && status.ConfigPath != "" && status.ConfigPath != "-" {
		if cfg, err := config.Load(status.ConfigPath); err == nil {
			if l, c, err := newAppLogger(stderr, cfg, slog.LevelInfo); err == nil {
				logger, closeLog = l, c
			}
		}
	}
	defer closeLog()

	fail := func(err error) int {
		fmt.Fprintf(stderr, "%s: %v\n", core.Name, err)
		logger.Error("service uninstall failed", "error", err)
		return exitError
	}
	if err := mgr.Uninstall(ctx); err != nil {
		return fail(err)
	}
	logger.Info("service uninstalled", "service", service.Name)
	fmt.Fprintf(stdout, "service %q uninstalled\n", service.Name)
	return exitOK
}

func runServiceStatus(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs, _ := newFlagSet("service status", stderr)
	for _, arg := range args {
		if arg == "-h" || arg == "--help" {
			printServiceSubcommandUsage(stdout, "status")
			return exitOK
		}
	}
	if err := fs.Parse(args); err != nil {
		return exitUsage
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(stderr, "%s: unexpected argument %q\n", core.Name, fs.Arg(0))
		return exitUsage
	}
	status, err := serviceManagerFactory().Status(ctx)
	if err != nil {
		fmt.Fprintf(stderr, "%s: %v\n", core.Name, err)
		return exitError
	}
	fmt.Fprint(stdout, status.Format())
	return exitOK
}

func printServiceUsage(w io.Writer) {
	fmt.Fprintf(w, `%s service - manage the operating system service

Usage:
  %s service <subcommand> [flags]

Subcommands:
  install     Install and start the service (Windows SCM or Linux systemd).
  uninstall   Stop and remove the service registration. Data is not deleted.
  status      Show the actual state reported by the service manager.
  help        Show this help.

Flags:
  -config <path>        Path to the JSON configuration file.
  -user <account>       Service account (platform specific; optional).
  -group <group>        Linux service group (optional).
  -password-env <var>   Environment variable with the Windows account password.
  -start <mode>         auto (default), manual; Windows also: delayed.
  -env-file <path>      Protected KEY=VALUE file for service environment/token.
`, core.Name, core.Name)
}

func printServiceSubcommandUsage(w io.Writer, sub string) {
	description := map[string]string{
		"install":   "Install and start the operating system service. The configuration is validated first and stored as an absolute path; configuration, database and vault are used by the existing serve implementation.",
		"uninstall": "Stop and remove the operating system service registration. Configuration, database, vault and logs are not deleted.",
		"status":    "Show the actual state reported by the operating system service manager.",
	}[sub]
	fmt.Fprintf(w, "Usage: %s service %s [flags]\n\n%s\n\nFlags:\n", core.Name, sub, description)
	switch sub {
	case "install":
		fmt.Fprint(w, `  -config <path>        Path to the JSON configuration file.
  -user <account>       Service account (Windows default: NT AUTHORITY\LocalService; Linux default: obsidian-mcp).
  -group <group>        Linux service group (optional).
  -password-env <var>   Name of the environment variable containing the Windows account password.
  -start <mode>         auto (default), manual; Windows also: delayed.
  -env-file <path>      Protected KEY=VALUE environment file; required when server.auth.token_env is set.
`)
	default:
		fmt.Fprint(w, "  -config <path>        Accepted for compatibility; the registered service is identified by its stable name.\n")
	}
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
  version      Print the program version.
  config       Load and validate the configuration and print the effective values.
  stdio        Run the MCP server over STDIO (STDIN/STDOUT).
  serve        Run the MCP server over HTTP (Streamable HTTP).
  healthcheck  Check the local HTTP server via /healthz (for Docker healthcheck).
  service      Manage the operating system service (install, uninstall, status).
  help         Show this help.

Flags:
  -config <path>   Path to the JSON configuration file.
                   Defaults to $%s or the platform specific user configuration directory.

Diagnostics are written to STDERR. STDOUT is reserved for command results and,
in stdio mode, exclusively for MCP protocol messages.
`, core.Name, core.Name, config.EnvConfigPath)
}
