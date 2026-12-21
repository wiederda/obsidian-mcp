package service

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestRenderAndParseSystemdUnit(t *testing.T) {
	opts := InstallOptions{
		ConfigPath:      `/opt/obsidian mcp/config 100%.json`,
		Executable:      `/opt/my tools/obsidian-mcp`,
		ShutdownTimeout: 12 * time.Second,
	}
	unit := renderSystemdUnit(opts, "obsidian-mcp", "obsidian-mcp", `/etc/obsidian mcp/service.env`)

	for _, want := range []string{
		"[Unit]\n",
		"Description=Obsidian MCP Server\n",
		"[Service]\n",
		"Type=simple\n",
		"User=obsidian-mcp\n",
		"Group=obsidian-mcp\n",
		"ExecStart=\"/opt/my tools/obsidian-mcp\" serve -config \"/opt/obsidian mcp/config 100%%.json\"\n",
		`EnvironmentFile="/etc/obsidian mcp/service.env"` + "\n",
		"Restart=on-failure\n",
		"TimeoutStopSec=22s\n",
		"KillSignal=SIGTERM\n",
		"NoNewPrivileges=true\n",
		"PrivateTmp=true\n",
		"[Install]\n",
		"WantedBy=multi-user.target\n",
	} {
		if !strings.Contains(unit, want) {
			t.Errorf("unit file does not contain %q:\n%s", want, unit)
		}
	}

	executable, configPath := parseUnitExecStart(unit)
	if executable != opts.Executable {
		t.Errorf("parsed executable = %q, want %q", executable, opts.Executable)
	}
	if configPath != opts.ConfigPath {
		t.Errorf("parsed config = %q, want %q", configPath, opts.ConfigPath)
	}
}

func TestParseUnitExecStartVariants(t *testing.T) {
	for _, tc := range []struct {
		name       string
		unit       string
		executable string
		config     string
	}{
		{
			name:       "unquoted",
			unit:       "[Service]\nExecStart=/usr/bin/obsidian-mcp serve -config /etc/obsidian-mcp/config.json\n",
			executable: "/usr/bin/obsidian-mcp",
			config:     "/etc/obsidian-mcp/config.json",
		},
		{
			name:       "equals-form",
			unit:       "[Service]\nExecStart=/usr/bin/obsidian-mcp serve -config=/etc/obsidian-mcp/config.json\n",
			executable: "/usr/bin/obsidian-mcp",
			config:     "/etc/obsidian-mcp/config.json",
		},
		{
			name:       "missing-config",
			unit:       "[Service]\nExecStart=/usr/bin/obsidian-mcp serve\n",
			executable: "/usr/bin/obsidian-mcp",
			config:     "-",
		},
		{
			name:       "malformed-quote",
			unit:       "[Service]\nExecStart=\"/usr/bin/obsidian-mcp serve\n",
			executable: "-",
			config:     "-",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			executable, configPath := parseUnitExecStart(tc.unit)
			if executable != tc.executable || configPath != tc.config {
				t.Errorf("parseUnitExecStart = (%q, %q), want (%q, %q)", executable, configPath, tc.executable, tc.config)
			}
		})
	}
}

// fakeLinuxSystemd simulates the subset of systemctl used by LinuxManager.
type fakeLinuxSystemd struct {
	commands   []string
	installed  bool
	active     bool
	enabled    bool
	stopErr    error
	keepActive bool
	startErr   error
}

func (f *fakeLinuxSystemd) run(_ context.Context, name string, args ...string) (string, error) {
	cmd := name + " " + strings.Join(args, " ")
	f.commands = append(f.commands, cmd)
	if name != "systemctl" {
		return "", errors.New("unexpected command " + name)
	}
	switch args[0] {
	case "daemon-reload":
		return "", nil
	case "enable":
		f.enabled = true
		return "", nil
	case "disable":
		f.enabled = false
		return "", nil
	case "start":
		if f.startErr != nil {
			return "Job for obsidian-mcp.service failed.", f.startErr
		}
		f.active = true
		return "", nil
	case "stop":
		if f.stopErr != nil {
			return "Access denied", f.stopErr
		}
		if !f.keepActive {
			f.active = false
		}
		return "", nil
	case "show":
		loadState := "loaded"
		if !f.installed {
			loadState = "not-found"
		}
		activeState, subState := "inactive", "dead"
		if f.active {
			activeState, subState = "active", "running"
		}
		unitFileState := "disabled"
		if f.enabled {
			unitFileState = "enabled"
		}
		return "LoadState=" + loadState + "\nActiveState=" + activeState + "\nSubState=" + subState + "\nUnitFileState=" + unitFileState + "\n", nil
	default:
		return "", errors.New("unexpected systemctl subcommand " + args[0])
	}
}

func newTestLinuxManager(t *testing.T, fake *fakeLinuxSystemd) (*LinuxManager, string) {
	t.Helper()
	unitDir := t.TempDir()
	return &LinuxManager{
		UnitDir: unitDir,
		Run:     fake.run,
		LookupUser: func(name string) (bool, error) {
			return name == "obsidian-mcp" || name == "custom-user", nil
		},
		LookupGroup: func(name string) (bool, error) {
			return name == "obsidian-mcp", nil
		},
	}, unitDir
}

func testInstallOptions(t *testing.T) InstallOptions {
	t.Helper()
	dir := t.TempDir()
	envFile := filepath.Join(dir, "service.env")
	if err := os.WriteFile(envFile, []byte("OBSIDIAN_MCP_TOKEN=secret-token-value\n"), 0o600); err != nil {
		t.Fatalf("write env file: %v", err)
	}
	configPath := filepath.Join(dir, "config.json")
	if err := os.WriteFile(configPath, []byte(`{}`), 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}
	return InstallOptions{
		ConfigPath:      configPath,
		Executable:      filepath.Join(dir, "obsidian-mcp"),
		User:            "obsidian-mcp",
		Start:           "auto",
		EnvFile:         envFile,
		ShutdownTimeout: 10 * time.Second,
	}
}

func TestLinuxManagerInstallStatusUninstall(t *testing.T) {
	fake := &fakeLinuxSystemd{}
	m, unitDir := newTestLinuxManager(t, fake)
	opts := testInstallOptions(t)
	ctx := context.Background()

	if err := m.Install(ctx, opts); err != nil {
		t.Fatalf("Install: %v", err)
	}
	fake.installed = true
	unitPath := filepath.Join(unitDir, UnitName)
	unit, err := os.ReadFile(unitPath)
	if err != nil {
		t.Fatalf("read unit file: %v", err)
	}
	unitText := string(unit)
	if strings.Contains(unitText, "secret-token-value") {
		t.Error("unit file contains the bearer token; only the environment file path may be referenced")
	}
	for _, want := range []string{
		"ExecStart=" + quoteSystemdArg(opts.Executable) + " serve -config " + quoteSystemdArg(opts.ConfigPath),
		"User=obsidian-mcp",
		"EnvironmentFile=" + quoteSystemdArg(opts.EnvFile),
		"Restart=on-failure",
		"NoNewPrivileges=true",
	} {
		if !strings.Contains(unitText, want) {
			t.Errorf("unit file missing %q:\n%s", want, unitText)
		}
	}
	wantCommands := []string{
		"systemctl daemon-reload",
		"systemctl enable " + UnitName,
		"systemctl start " + UnitName,
	}
	if strings.Join(fake.commands, "|") != strings.Join(wantCommands, "|") {
		t.Errorf("commands = %v, want %v", fake.commands, wantCommands)
	}

	// A second install is rejected and leaves the existing unit untouched.
	before := len(fake.commands)
	if err := m.Install(ctx, opts); err == nil || !strings.Contains(err.Error(), "already installed") {
		t.Errorf("second Install error = %v, want already installed", err)
	}
	if len(fake.commands) != before {
		t.Errorf("second Install executed commands: %v", fake.commands[before:])
	}

	// Status reports the actual systemd state and the registered paths.
	status, err := m.Status(ctx)
	if err != nil {
		t.Fatalf("Status: %v", err)
	}
	if !status.Installed || !status.Running {
		t.Errorf("status installed=%v running=%v, want both true", status.Installed, status.Running)
	}
	if status.State != "active (running)" {
		t.Errorf("status state = %q, want active (running)", status.State)
	}
	if status.StartType != "enabled" {
		t.Errorf("status start_type = %q, want enabled", status.StartType)
	}
	if status.Executable != opts.Executable || status.ConfigPath != opts.ConfigPath {
		t.Errorf("status paths = (%q, %q), want (%q, %q)", status.Executable, status.ConfigPath, opts.Executable, opts.ConfigPath)
	}

	// Uninstall stops and disables the service first and removes only the unit.
	if err := m.Uninstall(ctx); err != nil {
		t.Fatalf("Uninstall: %v", err)
	}
	if fake.active {
		t.Error("service is still active after Uninstall")
	}
	if fake.enabled {
		t.Error("service is still enabled after Uninstall")
	}
	if _, err := os.Stat(unitPath); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("unit file still exists after Uninstall: %v", err)
	}
	if _, err := os.Stat(opts.ConfigPath); err != nil {
		t.Errorf("Uninstall removed the configuration file: %v", err)
	}
	if _, err := os.Stat(opts.EnvFile); err != nil {
		t.Errorf("Uninstall removed the environment file: %v", err)
	}
	last := fake.commands[len(fake.commands)-1]
	if last != "systemctl daemon-reload" {
		t.Errorf("last command = %q, want daemon-reload", last)
	}
	joined := strings.Join(fake.commands, "|")
	if !strings.Contains(joined, "systemctl stop "+UnitName) || !strings.Contains(joined, "systemctl disable "+UnitName) {
		t.Errorf("Uninstall commands missing stop/disable: %v", fake.commands)
	}
}

func TestLinuxManagerInstallManualStart(t *testing.T) {
	fake := &fakeLinuxSystemd{}
	m, unitDir := newTestLinuxManager(t, fake)
	opts := testInstallOptions(t)
	opts.Start = "manual"

	if err := m.Install(context.Background(), opts); err != nil {
		t.Fatalf("Install: %v", err)
	}
	for _, cmd := range fake.commands {
		if strings.HasPrefix(cmd, "systemctl enable") {
			t.Errorf("manual start must not enable autostart: %v", fake.commands)
		}
	}
	if _, err := os.Stat(filepath.Join(unitDir, UnitName)); err != nil {
		t.Errorf("unit file missing after manual install: %v", err)
	}
}

func TestLinuxManagerInstallRejectsInvalidRequests(t *testing.T) {
	fake := &fakeLinuxSystemd{}
	m, unitDir := newTestLinuxManager(t, fake)
	ctx := context.Background()

	cases := []struct {
		name    string
		mutate  func(*InstallOptions)
		wantErr string
	}{
		{"root-user", func(o *InstallOptions) { o.User = "root" }, "refusing to run the service as root"},
		{"root-id", func(o *InstallOptions) { o.User = "0" }, "refusing to run the service as root"},
		{"missing-user", func(o *InstallOptions) { o.User = "nobody-here" }, "does not exist"},
		{"missing-group", func(o *InstallOptions) { o.Group = "missing-group" }, "group"},
		{"relative-config", func(o *InstallOptions) { o.ConfigPath = "config.json" }, "must be absolute"},
		{"relative-executable", func(o *InstallOptions) { o.Executable = "obsidian-mcp" }, "must be absolute"},
		{"invalid-start", func(o *InstallOptions) { o.Start = "always" }, "invalid start mode"},
		{"delayed-start", func(o *InstallOptions) { o.Start = "delayed" }, "only supported on Windows"},
		{"missing-env-file", func(o *InstallOptions) { o.EnvFile = filepath.Join(t.TempDir(), "missing.env") }, "cannot access environment file"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			opts := testInstallOptions(t)
			tc.mutate(&opts)
			err := m.Install(ctx, opts)
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Errorf("Install error = %v, want containing %q", err, tc.wantErr)
			}
		})
	}
	if len(fake.commands) != 0 {
		t.Errorf("invalid install requests executed commands: %v", fake.commands)
	}
	if _, err := os.Stat(filepath.Join(unitDir, UnitName)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("invalid install requests created a unit file: %v", err)
	}
}

func TestLinuxManagerInstallStartFailureLeavesUnitInstalled(t *testing.T) {
	fake := &fakeLinuxSystemd{startErr: errors.New("exit status 1")}
	m, unitDir := newTestLinuxManager(t, fake)
	opts := testInstallOptions(t)

	err := m.Install(context.Background(), opts)
	if err == nil || !strings.Contains(err.Error(), "failed to start") {
		t.Fatalf("Install error = %v, want failed to start", err)
	}
	if _, statErr := os.Stat(filepath.Join(unitDir, UnitName)); statErr != nil {
		t.Errorf("failed start removed the unit file: %v", statErr)
	}
}

func TestLinuxManagerUninstallRefusesWhenStopFails(t *testing.T) {
	fake := &fakeLinuxSystemd{active: true, enabled: true, stopErr: errors.New("exit status 1")}
	m, unitDir := newTestLinuxManager(t, fake)
	opts := testInstallOptions(t)
	if err := m.Install(context.Background(), opts); err != nil {
		t.Fatalf("Install: %v", err)
	}
	fake.installed = true
	fake.active = true
	fake.enabled = true

	err := m.Uninstall(context.Background())
	if err == nil || !strings.Contains(err.Error(), "cannot stop") {
		t.Fatalf("Uninstall error = %v, want cannot stop", err)
	}
	if !strings.Contains(err.Error(), "insufficient permissions") {
		t.Errorf("Uninstall error does not include permission hint: %v", err)
	}
	if _, statErr := os.Stat(filepath.Join(unitDir, UnitName)); statErr != nil {
		t.Errorf("Uninstall removed the unit file even though stop failed: %v", statErr)
	}
}

func TestLinuxManagerUninstallRefusesWhenStillActive(t *testing.T) {
	fake := &fakeLinuxSystemd{active: true, enabled: true, keepActive: true}
	m, unitDir := newTestLinuxManager(t, fake)
	opts := testInstallOptions(t)
	if err := m.Install(context.Background(), opts); err != nil {
		t.Fatalf("Install: %v", err)
	}
	fake.installed = true
	fake.active = true
	fake.enabled = true

	err := m.Uninstall(context.Background())
	if err == nil || !strings.Contains(err.Error(), "still active") {
		t.Fatalf("Uninstall error = %v, want still active", err)
	}
	if _, statErr := os.Stat(filepath.Join(unitDir, UnitName)); statErr != nil {
		t.Errorf("Uninstall removed the unit file while service was active: %v", statErr)
	}
}

func TestLinuxManagerUninstallNotInstalled(t *testing.T) {
	fake := &fakeLinuxSystemd{}
	m, _ := newTestLinuxManager(t, fake)
	if err := m.Uninstall(context.Background()); err == nil || !strings.Contains(err.Error(), "not installed") {
		t.Errorf("Uninstall error = %v, want not installed", err)
	}
	if len(fake.commands) != 0 {
		t.Errorf("Uninstall of missing service ran commands: %v", fake.commands)
	}
}

func TestLinuxManagerStatusNotInstalled(t *testing.T) {
	fake := &fakeLinuxSystemd{installed: false}
	m, _ := newTestLinuxManager(t, fake)
	status, err := m.Status(context.Background())
	if err != nil {
		t.Fatalf("Status: %v", err)
	}
	if status.Installed || status.Running {
		t.Errorf("status = %+v, want not installed and not running", status)
	}
	if status.State != "not-installed" {
		t.Errorf("state = %q, want not-installed", status.State)
	}
}

func TestLinuxManagerConcurrentInstallOnlyOneSucceeds(t *testing.T) {
	fake := &fakeLinuxSystemd{}
	m, unitDir := newTestLinuxManager(t, fake)
	opts := testInstallOptions(t)

	const workers = 4
	results := make(chan error, workers)
	for i := 0; i < workers; i++ {
		go func() {
			results <- m.Install(context.Background(), opts)
		}()
	}
	successes, alreadyInstalled := 0, 0
	for i := 0; i < workers; i++ {
		err := <-results
		switch {
		case err == nil:
			successes++
		case strings.Contains(err.Error(), "already installed"):
			alreadyInstalled++
		default:
			t.Errorf("unexpected concurrent install error: %v", err)
		}
	}
	if successes != 1 {
		t.Errorf("successful concurrent installs = %d, want 1", successes)
	}
	if alreadyInstalled != workers-1 {
		t.Errorf("already-installed errors = %d, want %d", alreadyInstalled, workers-1)
	}
	if _, err := os.Stat(filepath.Join(unitDir, UnitName)); err != nil {
		t.Errorf("unit file missing after concurrent installs: %v", err)
	}
}
