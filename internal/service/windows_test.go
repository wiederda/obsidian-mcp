//go:build windows

package service

import (
	"testing"

	"golang.org/x/sys/windows/svc"
)

func TestParseWindowsServiceCommandLine(t *testing.T) {
	for _, tc := range []struct {
		name       string
		cmd        string
		executable string
		config     string
	}{
		{
			name:       "quoted paths with spaces",
			cmd:        `"C:\Program Files\obsidian-mcp\obsidian-mcp.exe" serve -config "C:\ProgramData\obsidian-mcp\config.json"`,
			executable: `C:\Program Files\obsidian-mcp\obsidian-mcp.exe`,
			config:     `C:\ProgramData\obsidian-mcp\config.json`,
		},
		{
			name:       "equals form",
			cmd:        `C:\obsidian-mcp.exe serve -config=C:\data\config.json`,
			executable: `C:\obsidian-mcp.exe`,
			config:     `C:\data\config.json`,
		},
		{
			name:       "missing config",
			cmd:        `C:\obsidian-mcp.exe serve`,
			executable: `C:\obsidian-mcp.exe`,
			config:     "-",
		},
		{
			name:       "empty",
			cmd:        ``,
			executable: "-",
			config:     "-",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			executable, configPath := parseWindowsServiceCommandLine(tc.cmd)
			if executable != tc.executable || configPath != tc.config {
				t.Errorf("parseWindowsServiceCommandLine(%q) = (%q, %q), want (%q, %q)", tc.cmd, executable, configPath, tc.executable, tc.config)
			}
		})
	}
}

func TestWindowsNames(t *testing.T) {
	for state, want := range map[svc.State]string{
		svc.Stopped:      "stopped",
		svc.StartPending: "start_pending",
		svc.StopPending:  "stop_pending",
		svc.Running:      "running",
	} {
		if got := windowsStateName(state); got != want {
			t.Errorf("windowsStateName(%d) = %q, want %q", state, got, want)
		}
	}
	if got := windowsStartTypeName(0x2, false); got != "automatic" {
		t.Errorf("auto start type = %q", got)
	}
	if got := windowsStartTypeName(0x2, true); got != "automatic (delayed)" {
		t.Errorf("delayed start type = %q", got)
	}
	if got := windowsStartTypeName(0x3, false); got != "manual" {
		t.Errorf("manual start type = %q", got)
	}
}

func TestIsPasswordlessBuiltinAccount(t *testing.T) {
	for _, account := range []string{`NT AUTHORITY\LocalService`, "LocalService", `NT AUTHORITY\NetworkService`, "NetworkService", "LocalSystem", `NT AUTHORITY\System`, "System"} {
		if !isPasswordlessBuiltinAccount(account) {
			t.Errorf("isPasswordlessBuiltinAccount(%q) = false, want true", account)
		}
	}
	for _, account := range []string{"", `.\svc-user`, `DOMAIN\user`, "Administrator"} {
		if isPasswordlessBuiltinAccount(account) {
			t.Errorf("isPasswordlessBuiltinAccount(%q) = true, want false", account)
		}
	}
}
