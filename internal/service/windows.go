//go:build windows

package service

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
	"golang.org/x/sys/windows/svc"
	"golang.org/x/sys/windows/svc/mgr"
)

const (
	defaultStartTimeout = 30 * time.Second
	defaultStopTimeout  = 30 * time.Second
	defaultPollInterval = 250 * time.Millisecond
)

// WindowsManager manages the native Windows service through the Service
// Control Manager.
type WindowsManager struct {
	StartTimeout time.Duration
	StopTimeout  time.Duration
	PollInterval time.Duration
}

// NewWindowsManager returns a WindowsManager with production defaults.
func NewWindowsManager() *WindowsManager {
	return &WindowsManager{
		StartTimeout: defaultStartTimeout,
		StopTimeout:  defaultStopTimeout,
		PollInterval: defaultPollInterval,
	}
}

func (m *WindowsManager) startTimeout() time.Duration {
	if m.StartTimeout > 0 {
		return m.StartTimeout
	}
	return defaultStartTimeout
}

func (m *WindowsManager) stopTimeout() time.Duration {
	if m.StopTimeout > 0 {
		return m.StopTimeout
	}
	return defaultStopTimeout
}

func (m *WindowsManager) pollInterval() time.Duration {
	if m.PollInterval > 0 {
		return m.PollInterval
	}
	return defaultPollInterval
}

func wrapWindowsError(err error, action string) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, windows.ERROR_ACCESS_DENIED) {
		return fmt.Errorf("%s: %w: %v (run the service command as administrator)", action, errAccessDenied, err)
	}
	return fmt.Errorf("%s: %w", action, err)
}

// Install registers the native Windows service with the SCM, configures
// restart-on-failure recovery and starts it. The service command line is
// `"<exe>" serve -config "<absolute config path>"`.
func (m *WindowsManager) Install(ctx context.Context, opts InstallOptions) error {
	startMode, err := normalizeStartMode(opts.Start, true)
	if err != nil {
		return err
	}
	if err := validateServicePaths(opts); err != nil {
		return err
	}
	serviceUser := strings.TrimSpace(opts.User)
	if serviceUser == "" {
		serviceUser = DefaultWindowsUser
	}
	if !isPasswordlessBuiltinAccount(serviceUser) && opts.Password == "" {
		return fmt.Errorf("service account %q requires a password; set -password-env to the name of an environment variable containing the password", serviceUser)
	}

	var envEntries []string
	if opts.EnvFile != "" {
		if err := validateServicePathChars("environment file path", opts.EnvFile); err != nil {
			return err
		}
		absEnv, err := filepath.Abs(opts.EnvFile)
		if err != nil {
			return fmt.Errorf("cannot resolve environment file path %q: %w", opts.EnvFile, err)
		}
		envEntries, err = CheckEnvFile(absEnv, "")
		if err != nil {
			return err
		}
	}

	scm, err := mgr.Connect()
	if err != nil {
		return wrapWindowsError(err, "cannot connect to Windows Service Control Manager")
	}
	defer scm.Disconnect()

	if existing, err := scm.OpenService(Name); err == nil {
		_ = existing.Close()
		return fmt.Errorf("service %q is already installed; uninstall it first", Name)
	} else if !errors.Is(err, windows.ERROR_SERVICE_DOES_NOT_EXIST) {
		return wrapWindowsError(err, fmt.Sprintf("cannot check whether service %q is already installed", Name))
	}

	cfg := mgr.Config{
		DisplayName:      DisplayName,
		Description:      Description,
		ServiceStartName: serviceUser,
		Password:         opts.Password,
		ErrorControl:     mgr.ErrorNormal,
		StartType:        mgr.StartAutomatic,
	}
	switch startMode {
	case "manual":
		cfg.StartType = mgr.StartManual
	case "delayed":
		cfg.StartType = mgr.StartAutomatic
		cfg.DelayedAutoStart = true
	}

	svcHandle, err := scm.CreateService(Name, opts.Executable, cfg, "serve", "-config", opts.ConfigPath)
	if err != nil {
		if errors.Is(err, windows.ERROR_SERVICE_EXISTS) {
			// Another install won the race after the OpenService check above.
			return fmt.Errorf("service %q is already installed; uninstall it first", Name)
		}
		return wrapWindowsError(err, fmt.Sprintf("cannot create service %q", Name))
	}
	defer svcHandle.Close()

	// Restart automatically after unexpected exits or failed starts. The
	// recovery configuration is deterministic and documented.
	actions := []mgr.RecoveryAction{
		{Type: mgr.ServiceRestart, Delay: 5 * time.Second},
		{Type: mgr.ServiceRestart, Delay: 10 * time.Second},
		{Type: mgr.ServiceRestart, Delay: 30 * time.Second},
	}
	if err := svcHandle.SetRecoveryActions(actions, 86400); err != nil {
		_ = svcHandle.Delete()
		return wrapWindowsError(err, "cannot configure service recovery actions")
	}
	if err := svcHandle.SetRecoveryActionsOnNonCrashFailures(true); err != nil {
		_ = svcHandle.Delete()
		return wrapWindowsError(err, "cannot configure service recovery for failed starts")
	}

	if len(envEntries) > 0 {
		if err := setServiceEnvironment(Name, envEntries); err != nil {
			_ = svcHandle.Delete()
			return err
		}
	}

	if err := svcHandle.Start(); err != nil {
		return fmt.Errorf("service %q was installed but could not be started: %w; inspect `service status` and the configured log file", Name, wrapWindowsError(err, "start service"))
	}
	status, err := waitForRunning(ctx, svcHandle, m.startTimeout(), m.pollInterval())
	if err != nil {
		return fmt.Errorf("service %q was installed but did not reach the running state: %w (last state: %s)", Name, err, windowsStateName(status.State))
	}
	return nil
}

// Uninstall stops a running service, waits until the SCM reports Stopped and
// only then removes the service registration. Configuration, database, vault
// and logs are never touched.
func (m *WindowsManager) Uninstall(ctx context.Context) error {
	scm, err := mgr.Connect()
	if err != nil {
		return wrapWindowsError(err, "cannot connect to Windows Service Control Manager")
	}
	defer scm.Disconnect()

	svcHandle, err := scm.OpenService(Name)
	if err != nil {
		if errors.Is(err, windows.ERROR_SERVICE_DOES_NOT_EXIST) {
			return fmt.Errorf("service %q is not installed", Name)
		}
		return wrapWindowsError(err, fmt.Sprintf("cannot open service %q", Name))
	}
	defer svcHandle.Close()

	status, err := svcHandle.Query()
	if err != nil {
		return wrapWindowsError(err, fmt.Sprintf("cannot query service %q", Name))
	}
	if status.State != svc.Stopped {
		if _, err := svcHandle.Control(svc.Stop); err != nil && !errors.Is(err, windows.ERROR_SERVICE_NOT_ACTIVE) {
			return fmt.Errorf("cannot stop service %q: %w; service was not removed (actual state: %s)", Name, wrapWindowsError(err, "stop service"), windowsStateName(status.State))
		}
		status, err = waitForStopped(ctx, svcHandle, m.stopTimeout(), m.pollInterval())
		if err != nil {
			return fmt.Errorf("service %q did not stop: %w; service was not removed (actual state: %s)", Name, err, windowsStateName(status.State))
		}
	}

	if err := svcHandle.Delete(); err != nil {
		return wrapWindowsError(err, fmt.Sprintf("cannot delete service %q (actual state: %s)", Name, windowsStateName(status.State)))
	}
	return nil
}

// Status queries the SCM with minimal access rights so status inspection does
// not require administrator privileges.
func (m *WindowsManager) Status(ctx context.Context) (Status, error) {
	status, installed, err := queryWindowsService(Name)
	if err != nil {
		return Status{}, err
	}
	if !installed {
		return status, nil
	}
	return status, nil
}

func queryWindowsService(name string) (Status, bool, error) {
	namePtr, err := windows.UTF16PtrFromString(name)
	if err != nil {
		return Status{}, false, err
	}
	scmHandle, err := windows.OpenSCManager(nil, nil, windows.SC_MANAGER_CONNECT)
	if err != nil {
		return Status{}, false, wrapWindowsError(err, "cannot connect to Windows Service Control Manager")
	}
	defer windows.CloseServiceHandle(scmHandle)

	handle, err := windows.OpenService(scmHandle, namePtr, windows.SERVICE_QUERY_CONFIG|windows.SERVICE_QUERY_STATUS)
	if err != nil {
		if errors.Is(err, windows.ERROR_SERVICE_DOES_NOT_EXIST) {
			return Status{Name: Name, Installed: false, Running: false, State: "not-installed", StartType: "-"}, false, nil
		}
		return Status{}, false, wrapWindowsError(err, fmt.Sprintf("cannot open service %q", name))
	}
	defer windows.CloseServiceHandle(handle)

	var needed uint32
	bufSize := uint32(8192)
	var cfg *windows.QUERY_SERVICE_CONFIG
	for {
		buf := make([]byte, bufSize)
		cfg = (*windows.QUERY_SERVICE_CONFIG)(unsafe.Pointer(&buf[0]))
		err = windows.QueryServiceConfig(handle, cfg, bufSize, &needed)
		if err == nil {
			// Keep the buffer alive until the strings have been copied.
			binaryPath := windows.UTF16PtrToString(cfg.BinaryPathName)
			startType := cfg.StartType
			delayed := queryDelayedAutoStart(handle)
			statusProc := queryServiceStatusProcess(handle)
			state := svc.State(statusProc.CurrentState)

			executable, configPath := parseWindowsServiceCommandLine(binaryPath)
			return Status{
				Name:       Name,
				Installed:  true,
				Running:    state == svc.Running,
				State:      windowsStateName(state),
				StartType:  windowsStartTypeName(startType, delayed),
				Executable: executable,
				ConfigPath: configPath,
			}, true, nil
		}
		if errors.Is(err, windows.ERROR_INSUFFICIENT_BUFFER) && needed > bufSize {
			bufSize = needed
			continue
		}
		return Status{}, false, wrapWindowsError(err, fmt.Sprintf("cannot query configuration of service %q", name))
	}
}

func queryDelayedAutoStart(handle windows.Handle) bool {
	var info windows.SERVICE_DELAYED_AUTO_START_INFO
	var needed uint32
	err := windows.QueryServiceConfig2(handle, windows.SERVICE_CONFIG_DELAYED_AUTO_START_INFO,
		(*byte)(unsafe.Pointer(&info)), uint32(unsafe.Sizeof(info)), &needed)
	return err == nil && info.IsDelayedAutoStartUp != 0
}

func queryServiceStatusProcess(handle windows.Handle) windows.SERVICE_STATUS_PROCESS {
	var status windows.SERVICE_STATUS_PROCESS
	var needed uint32
	_ = windows.QueryServiceStatusEx(handle, windows.SC_STATUS_PROCESS_INFO,
		(*byte)(unsafe.Pointer(&status)), uint32(unsafe.Sizeof(status)), &needed)
	return status
}

func windowsStateName(state svc.State) string {
	switch state {
	case svc.Stopped:
		return "stopped"
	case svc.StartPending:
		return "start_pending"
	case svc.StopPending:
		return "stop_pending"
	case svc.Running:
		return "running"
	case svc.ContinuePending:
		return "continue_pending"
	case svc.PausePending:
		return "pause_pending"
	case svc.Paused:
		return "paused"
	default:
		return fmt.Sprintf("unknown(%d)", uint32(state))
	}
}

func windowsStartTypeName(startType uint32, delayed bool) string {
	switch startType {
	case windows.SERVICE_AUTO_START:
		if delayed {
			return "automatic (delayed)"
		}
		return "automatic"
	case windows.SERVICE_DEMAND_START:
		return "manual"
	case windows.SERVICE_DISABLED:
		return "disabled"
	case windows.SERVICE_BOOT_START:
		return "boot"
	case windows.SERVICE_SYSTEM_START:
		return "system"
	default:
		return fmt.Sprintf("unknown(%d)", startType)
	}
}

func isPasswordlessBuiltinAccount(account string) bool {
	switch strings.ToLower(strings.TrimSpace(account)) {
	case "nt authority\\localservice", "localservice",
		"nt authority\\networkservice", "networkservice",
		"localsystem", "nt authority\\system", "system":
		return true
	default:
		return false
	}
}

func setServiceEnvironment(name string, entries []string) error {
	key, err := registry.OpenKey(registry.LOCAL_MACHINE, `SYSTEM\CurrentControlSet\Services\`+name, registry.SET_VALUE)
	if err != nil {
		return wrapWindowsError(err, fmt.Sprintf("cannot open registry key for service %q environment", name))
	}
	defer key.Close()
	if err := key.SetStringsValue("Environment", entries); err != nil {
		return wrapWindowsError(err, fmt.Sprintf("cannot store environment for service %q", name))
	}
	return nil
}

func parseWindowsServiceCommandLine(binaryPath string) (executable, configPath string) {
	executable, configPath = "-", "-"
	if strings.TrimSpace(binaryPath) == "" {
		return executable, configPath
	}
	args, err := parseWindowsCommandLine(binaryPath)
	if err != nil || len(args) == 0 {
		return executable, configPath
	}
	executable = args[0]
	for i := 1; i < len(args); i++ {
		switch {
		case args[i] == "-config" && i+1 < len(args):
			configPath = args[i+1]
			return executable, configPath
		case strings.HasPrefix(args[i], "-config="):
			configPath = strings.TrimPrefix(args[i], "-config=")
			return executable, configPath
		}
	}
	return executable, configPath
}

func parseWindowsCommandLine(cmd string) ([]string, error) {
	cmdPtr, err := windows.UTF16PtrFromString(cmd)
	if err != nil {
		return nil, err
	}
	var argc int32
	argv, err := windows.CommandLineToArgv(cmdPtr, &argc)
	if err != nil {
		return nil, err
	}
	defer windows.LocalFree(windows.Handle(unsafe.Pointer(argv)))
	args := make([]string, 0, argc)
	for i := int32(0); i < argc; i++ {
		argPtr := (*uint16)(unsafe.Pointer(argv[i]))
		args = append(args, windows.UTF16PtrToString(argPtr))
	}
	return args, nil
}

func waitForRunning(ctx context.Context, s *mgr.Service, timeout, interval time.Duration) (svc.Status, error) {
	return waitForServiceState(ctx, s, timeout, interval, true)
}

func waitForStopped(ctx context.Context, s *mgr.Service, timeout, interval time.Duration) (svc.Status, error) {
	return waitForServiceState(ctx, s, timeout, interval, false)
}

func waitForServiceState(ctx context.Context, s *mgr.Service, timeout, interval time.Duration, wantRunning bool) (svc.Status, error) {
	if timeout <= 0 {
		timeout = defaultStartTimeout
	}
	if interval <= 0 {
		interval = defaultPollInterval
	}
	deadline := time.Now().Add(timeout)
	var last svc.Status
	for {
		status, err := s.Query()
		if err != nil {
			return last, wrapWindowsError(err, "cannot query service status")
		}
		last = status
		if wantRunning {
			if status.State == svc.Running {
				return status, nil
			}
			if status.State == svc.Stopped {
				return status, errors.New("service stopped during start")
			}
		} else if status.State == svc.Stopped {
			return status, nil
		}
		if time.Now().After(deadline) {
			return last, fmt.Errorf("timeout after %s waiting for state %s", timeout, map[bool]string{true: "running", false: "stopped"}[wantRunning])
		}
		select {
		case <-ctx.Done():
			return last, ctx.Err()
		case <-time.After(interval):
		}
	}
}
