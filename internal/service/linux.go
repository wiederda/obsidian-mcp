package service

import (
	"context"
	"errors"
	"fmt"
	"math"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// LinuxManager manages the systemd unit on Linux. It is not build-tagged so
// its unit rendering, parsing and command orchestration can be unit-tested on
// any platform with an injected command runner and temporary unit directory.
type LinuxManager struct {
	// UnitDir is the systemd unit directory. Empty uses DefaultUnitDir.
	UnitDir string
	// Run executes a command and returns combined output. Nil uses exec.
	Run func(ctx context.Context, name string, args ...string) (string, error)
	// LookupUser reports whether a system user exists. Nil uses os/user.
	LookupUser func(name string) (bool, error)
	// LookupGroup reports whether a system group exists. Nil uses os/user.
	LookupGroup func(name string) (bool, error)
}

// NewLinuxManager returns a LinuxManager with production defaults.
func NewLinuxManager() *LinuxManager {
	return &LinuxManager{UnitDir: DefaultUnitDir}
}

func (m *LinuxManager) unitDir() string {
	if m.UnitDir != "" {
		return m.UnitDir
	}
	return DefaultUnitDir
}

func (m *LinuxManager) unitPath() string {
	return filepath.Join(m.unitDir(), UnitName)
}

func (m *LinuxManager) run(ctx context.Context, name string, args ...string) (string, error) {
	run := m.Run
	if run == nil {
		run = func(ctx context.Context, name string, args ...string) (string, error) {
			cmd := exec.CommandContext(ctx, name, args...)
			out, err := cmd.CombinedOutput()
			return string(out), err
		}
	}
	return run(ctx, name, args...)
}

func (m *LinuxManager) systemctl(ctx context.Context, args ...string) (string, error) {
	out, err := m.run(ctx, "systemctl", args...)
	if err == nil {
		return out, nil
	}
	if errors.Is(err, exec.ErrNotFound) {
		return "", fmt.Errorf("systemctl not found; systemd is required: %w", err)
	}
	trimmed := strings.TrimSpace(out)
	if trimmed != "" {
		trimmed = ": " + trimmed
	}
	return out, wrapPermissionError(fmt.Errorf("systemctl %s failed: %w%s", strings.Join(args, " "), err, trimmed), "run the service command as root")
}

func (m *LinuxManager) userExists(name string) (bool, error) {
	if m.LookupUser != nil {
		return m.LookupUser(name)
	}
	_, err := user.Lookup(name)
	if err == nil {
		return true, nil
	}
	var unknown user.UnknownUserError
	if errors.As(err, &unknown) {
		return false, nil
	}
	return false, err
}

func (m *LinuxManager) groupExists(name string) (bool, error) {
	if m.LookupGroup != nil {
		return m.LookupGroup(name)
	}
	_, err := user.LookupGroup(name)
	if err == nil {
		return true, nil
	}
	var unknown user.UnknownGroupError
	if errors.As(err, &unknown) {
		return false, nil
	}
	return false, err
}

// Install validates the request, writes the systemd unit, reloads systemd,
// enables it when the start mode is auto and starts the service.
func (m *LinuxManager) Install(ctx context.Context, opts InstallOptions) error {
	startMode, err := normalizeStartMode(opts.Start, false)
	if err != nil {
		return err
	}
	if err := validateServicePaths(opts); err != nil {
		return err
	}

	serviceUser := strings.TrimSpace(opts.User)
	if serviceUser == "" {
		serviceUser = DefaultLinuxUser
	}
	if serviceUser == "root" || serviceUser == "0" {
		return errors.New("refusing to run the service as root; choose a dedicated service user with -user")
	}
	exists, err := m.userExists(serviceUser)
	if err != nil {
		return fmt.Errorf("cannot look up service user %q: %w", serviceUser, err)
	}
	if !exists {
		return fmt.Errorf("service user %q does not exist; create a dedicated system user first (for example: useradd --system --no-create-home --shell /usr/sbin/nologin %s) and grant it access to config, data, logs and vault", serviceUser, serviceUser)
	}
	serviceGroup := strings.TrimSpace(opts.Group)
	if serviceGroup != "" {
		exists, err := m.groupExists(serviceGroup)
		if err != nil {
			return fmt.Errorf("cannot look up service group %q: %w", serviceGroup, err)
		}
		if !exists {
			return fmt.Errorf("service group %q does not exist", serviceGroup)
		}
	}

	envFile := ""
	if opts.EnvFile != "" {
		abs, err := filepath.Abs(opts.EnvFile)
		if err != nil {
			return fmt.Errorf("cannot resolve environment file path %q: %w", opts.EnvFile, err)
		}
		if _, err := CheckEnvFile(abs, ""); err != nil {
			return err
		}
		envFile = abs
	}

	dir := m.unitDir()
	if info, err := os.Stat(dir); err != nil {
		return fmt.Errorf("systemd unit directory %q is not accessible: %w", dir, err)
	} else if !info.IsDir() {
		return fmt.Errorf("systemd unit directory %q is not a directory", dir)
	}
	unitPath := m.unitPath()
	if _, err := os.Stat(unitPath); err == nil {
		return fmt.Errorf("service is already installed: unit file %q exists; uninstall it first", unitPath)
	} else if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("cannot check unit file %q: %w", unitPath, err)
	}

	unit := renderSystemdUnit(opts, serviceUser, serviceGroup, envFile)
	f, err := os.OpenFile(unitPath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		if errors.Is(err, os.ErrExist) {
			return fmt.Errorf("service is already installed: unit file %q exists; uninstall it first", unitPath)
		}
		return wrapPermissionError(fmt.Errorf("cannot create systemd unit %q: %w", unitPath, err), "run service install as root")
	}
	if _, err := f.WriteString(unit); err != nil {
		_ = f.Close()
		_ = os.Remove(unitPath)
		return fmt.Errorf("cannot write systemd unit %q: %w", unitPath, err)
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(unitPath)
		return fmt.Errorf("cannot close systemd unit %q: %w", unitPath, err)
	}

	if _, err := m.systemctl(ctx, "daemon-reload"); err != nil {
		_ = os.Remove(unitPath)
		_, _ = m.run(ctx, "systemctl", "daemon-reload")
		return fmt.Errorf("cannot reload systemd after writing %q: %w", unitPath, err)
	}
	if startMode == "auto" {
		if _, err := m.systemctl(ctx, "enable", UnitName); err != nil {
			_ = os.Remove(unitPath)
			_, _ = m.run(ctx, "systemctl", "daemon-reload")
			return fmt.Errorf("cannot enable %s: %w", UnitName, err)
		}
	}
	if _, err := m.systemctl(ctx, "start", UnitName); err != nil {
		return fmt.Errorf("service unit %q was installed but failed to start: %w; inspect with: systemctl status %s and journalctl -u %s", unitPath, err, UnitName, UnitName)
	}
	return nil
}

// Uninstall stops the service if necessary, disables it and removes only the
// systemd unit file. Configuration, database, vault and logs are untouched.
func (m *LinuxManager) Uninstall(ctx context.Context) error {
	unitPath := m.unitPath()
	if _, err := os.Stat(unitPath); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("service is not installed: unit file %q does not exist", unitPath)
		}
		return fmt.Errorf("cannot check unit file %q: %w", unitPath, err)
	}

	props, err := m.show(ctx)
	if err != nil {
		return fmt.Errorf("cannot query service state before uninstall: %w", err)
	}
	activeState := props["ActiveState"]
	if isSystemdActiveState(activeState) {
		if _, err := m.systemctl(ctx, "stop", UnitName); err != nil {
			return fmt.Errorf("cannot stop %s: %w; unit file %q was not removed", UnitName, err, unitPath)
		}
		props, err = m.show(ctx)
		if err != nil {
			return fmt.Errorf("cannot verify stopped state of %s: %w; unit file %q was not removed", UnitName, err, unitPath)
		}
		if isSystemdActiveState(props["ActiveState"]) {
			return fmt.Errorf("service %s is still %s after stop; unit file %q was not removed", UnitName, props["ActiveState"], unitPath)
		}
	}

	unitFileState := props["UnitFileState"]
	if unitFileState == "enabled" || unitFileState == "enabled-runtime" || unitFileState == "linked" || unitFileState == "linked-runtime" {
		if _, err := m.systemctl(ctx, "disable", UnitName); err != nil {
			return fmt.Errorf("cannot disable %s: %w; unit file %q was not removed", UnitName, err, unitPath)
		}
	}

	if err := os.Remove(unitPath); err != nil {
		return wrapPermissionError(fmt.Errorf("cannot remove systemd unit %q: %w", unitPath, err), "run service uninstall as root")
	}
	if _, err := m.systemctl(ctx, "daemon-reload"); err != nil {
		return fmt.Errorf("unit file %q was removed, but systemd could not be reloaded: %w", unitPath, err)
	}
	return nil
}

// Status queries the actual state from systemd.
func (m *LinuxManager) Status(ctx context.Context) (Status, error) {
	props, err := m.show(ctx)
	if err != nil {
		return Status{}, err
	}
	loadState := props["LoadState"]
	if loadState == "" || loadState == "not-found" {
		return Status{
			Name:      UnitName,
			Installed: false,
			Running:   false,
			State:     "not-installed",
			StartType: "-",
		}, nil
	}

	activeState := props["ActiveState"]
	subState := props["SubState"]
	state := activeState
	if state == "" {
		state = "unknown"
	} else if subState != "" && subState != activeState {
		state = activeState + " (" + subState + ")"
	}
	startType := props["UnitFileState"]
	if startType == "" {
		startType = "-"
	}
	executable, configPath := "-", "-"
	if data, err := os.ReadFile(m.unitPath()); err == nil {
		executable, configPath = parseUnitExecStart(string(data))
	}
	return Status{
		Name:       UnitName,
		Installed:  true,
		Running:    activeState == "active",
		State:      state,
		StartType:  startType,
		Executable: executable,
		ConfigPath: configPath,
	}, nil
}

func (m *LinuxManager) show(ctx context.Context) (map[string]string, error) {
	out, err := m.systemctl(ctx, "show", UnitName, "--no-pager",
		"--property=LoadState", "--property=ActiveState", "--property=SubState", "--property=UnitFileState")
	if err != nil {
		return nil, err
	}
	props := make(map[string]string)
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		if eq := strings.IndexByte(line, '='); eq > 0 {
			props[line[:eq]] = line[eq+1:]
		}
	}
	return props, nil
}

func isSystemdActiveState(state string) bool {
	switch state {
	case "active", "activating", "reloading", "deactivating", "refreshing":
		return true
	default:
		return false
	}
}

func validateServicePaths(opts InstallOptions) error {
	for name, p := range map[string]string{"configuration path": opts.ConfigPath, "executable path": opts.Executable} {
		if strings.TrimSpace(p) == "" {
			return fmt.Errorf("%s must be set", name)
		}
		if !filepath.IsAbs(p) {
			return fmt.Errorf("%s %q must be absolute", name, p)
		}
		if err := validateServicePathChars(name, p); err != nil {
			return err
		}
	}
	if opts.EnvFile != "" {
		if err := validateServicePathChars("environment file path", opts.EnvFile); err != nil {
			return err
		}
	}
	return nil
}

func validateServicePathChars(name, p string) error {
	if strings.ContainsAny(p, "\r\n\x00") {
		return fmt.Errorf("%s %q contains unsupported control characters", name, p)
	}
	return nil
}

// renderSystemdUnit renders the native systemd service unit. All paths are
// absolute and arguments are quoted so spaces and systemd specifier characters
// cannot break the unit file.
func renderSystemdUnit(opts InstallOptions, serviceUser, serviceGroup, envFile string) string {
	shutdown := opts.ShutdownTimeout
	if shutdown <= 0 {
		shutdown = 10 * time.Second
	}
	timeoutStop := int(math.Ceil((shutdown + 10*time.Second).Seconds()))
	if timeoutStop < 15 {
		timeoutStop = 15
	}

	var b strings.Builder
	b.WriteString("[Unit]\n")
	b.WriteString("Description=" + DisplayName + "\n")
	b.WriteString("After=network-online.target\n")
	b.WriteString("Wants=network-online.target\n")
	b.WriteString("StartLimitIntervalSec=60\n")
	b.WriteString("StartLimitBurst=5\n\n")
	b.WriteString("[Service]\n")
	b.WriteString("Type=simple\n")
	b.WriteString("User=" + serviceUser + "\n")
	if serviceGroup != "" {
		b.WriteString("Group=" + serviceGroup + "\n")
	}
	b.WriteString("ExecStart=" + quoteSystemdArg(opts.Executable) + " serve -config " + quoteSystemdArg(opts.ConfigPath) + "\n")
	if envFile != "" {
		b.WriteString("EnvironmentFile=" + quoteSystemdArg(envFile) + "\n")
	}
	b.WriteString("Restart=on-failure\n")
	b.WriteString("RestartSec=5s\n")
	b.WriteString("TimeoutStopSec=" + strconv.Itoa(timeoutStop) + "s\n")
	b.WriteString("KillSignal=SIGTERM\n")
	b.WriteString("NoNewPrivileges=true\n")
	b.WriteString("PrivateTmp=true\n\n")
	b.WriteString("[Install]\n")
	b.WriteString("WantedBy=multi-user.target\n")
	return b.String()
}

func escapeSystemdPath(p string) string {
	return strings.ReplaceAll(strings.ReplaceAll(p, "%", "%%"), "$", "$$")
}

func quoteSystemdArg(arg string) string {
	escaped := escapeSystemdPath(arg)
	if escaped == "" {
		return `""`
	}
	if !strings.ContainsAny(escaped, " \t\"'\\") {
		return escaped
	}
	escaped = strings.ReplaceAll(escaped, `\`, `\\`)
	escaped = strings.ReplaceAll(escaped, `"`, `\"`)
	return `"` + escaped + `"`
}

// parseUnitExecStart extracts the executable and -config value from the
// ExecStart line of a systemd unit file. It understands quoted arguments and
// the -config=path form.
func parseUnitExecStart(unit string) (executable, configPath string) {
	executable, configPath = "-", "-"
	for _, line := range strings.Split(unit, "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "ExecStart=") {
			continue
		}
		value := strings.TrimSpace(strings.TrimPrefix(line, "ExecStart="))
		value = strings.TrimPrefix(value, "-@") // ignore systemd exec prefixes
		value = strings.TrimPrefix(value, "-")
		args, ok := splitSystemdArgs(value)
		if !ok || len(args) == 0 {
			return executable, configPath
		}
		executable = unescapeSystemdArg(args[0])
		for i := 1; i < len(args); i++ {
			switch {
			case args[i] == "-config" && i+1 < len(args):
				configPath = unescapeSystemdArg(args[i+1])
				return executable, configPath
			case strings.HasPrefix(args[i], "-config="):
				configPath = unescapeSystemdArg(strings.TrimPrefix(args[i], "-config="))
				return executable, configPath
			}
		}
		return executable, configPath
	}
	return executable, configPath
}

func unescapeSystemdArg(s string) string {
	s = strings.ReplaceAll(s, "%%", "%")
	return strings.ReplaceAll(s, "$$", "$")
}

// splitSystemdArgs splits a systemd ExecStart command line into arguments,
// supporting single and double quotes and backslash escapes.
func splitSystemdArgs(s string) ([]string, bool) {
	var args []string
	var cur strings.Builder
	inArg := false
	quote := byte(0)
	for i := 0; i < len(s); i++ {
		c := s[i]
		if quote != 0 {
			if c == '\\' && quote == '"' && i+1 < len(s) {
				i++
				cur.WriteByte(s[i])
				continue
			}
			if c == quote {
				quote = 0
				continue
			}
			cur.WriteByte(c)
			continue
		}
		switch c {
		case ' ', '\t':
			if inArg {
				args = append(args, cur.String())
				cur.Reset()
				inArg = false
			}
		case '"', '\'':
			quote = c
			inArg = true
		case '\\':
			if i+1 < len(s) {
				i++
				cur.WriteByte(s[i])
				inArg = true
			}
		default:
			cur.WriteByte(c)
			inArg = true
		}
	}
	if quote != 0 {
		return nil, false
	}
	if inArg {
		args = append(args, cur.String())
	}
	return args, true
}
