package service

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestStatusFormat(t *testing.T) {
	notInstalled := Status{Name: UnitName}
	out := notInstalled.Format()
	for _, want := range []string{
		"service: obsidian-mcp.service",
		"installed: no",
		"running: no",
		"state: not-installed",
		"start_type: -",
		"executable: -",
		"config: -",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("not-installed output missing %q:\n%s", want, out)
		}
	}

	installed := Status{
		Name:       UnitName,
		Installed:  true,
		Running:    true,
		State:      "running",
		StartType:  "automatic",
		Executable: `C:\Program Files\obsidian-mcp\obsidian-mcp.exe`,
		ConfigPath: `C:\ProgramData\obsidian-mcp\config.json`,
	}
	out = installed.Format()
	for _, want := range []string{
		"service: obsidian-mcp.service",
		"installed: yes",
		"running: yes",
		"state: running",
		"start_type: automatic",
		`executable: C:\Program Files\obsidian-mcp\obsidian-mcp.exe`,
		`config: C:\ProgramData\obsidian-mcp\config.json`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("installed output missing %q:\n%s", want, out)
		}
	}
}

func TestParseEnvFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "service.env")
	content := "# comment\n\nOBSIDIAN_MCP_TOKEN=\"secret=value\"\nOTHER='single quoted'\nPLAIN=plain\n"
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	entries, err := ParseEnvFile(path)
	if err != nil {
		t.Fatalf("ParseEnvFile: %v", err)
	}
	want := []string{"OBSIDIAN_MCP_TOKEN=secret=value", "OTHER=single quoted", "PLAIN=plain"}
	if len(entries) != len(want) {
		t.Fatalf("entries = %v, want %v", entries, want)
	}
	for i := range want {
		if entries[i] != want[i] {
			t.Errorf("entry %d = %q, want %q", i, entries[i], want[i])
		}
	}
}

func TestParseEnvFileRejectsInvalidLines(t *testing.T) {
	dir := t.TempDir()
	for name, content := range map[string]string{
		"missing-equals": "JUST_A_KEY\n",
		"bad-name":       "1BAD=value\n",
		"duplicate":      "A=1\nA=2\n",
	} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(dir, name+".env")
			if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
				t.Fatal(err)
			}
			if _, err := ParseEnvFile(path); err == nil {
				t.Errorf("ParseEnvFile accepted invalid content %q", content)
			}
		})
	}
}

func TestCheckEnvFileTokenRequirement(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "service.env")
	if err := os.WriteFile(path, []byte("OTHER=value\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := CheckEnvFile(path, "OBSIDIAN_MCP_TOKEN"); err == nil || !strings.Contains(err.Error(), "OBSIDIAN_MCP_TOKEN") {
		t.Errorf("missing token variable not reported: %v", err)
	}

	if err := os.WriteFile(path, []byte("OBSIDIAN_MCP_TOKEN=secret\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	entries, err := CheckEnvFile(path, "OBSIDIAN_MCP_TOKEN")
	if err != nil {
		t.Fatalf("CheckEnvFile: %v", err)
	}
	if len(entries) != 1 || entries[0] != "OBSIDIAN_MCP_TOKEN=secret" {
		t.Errorf("entries = %v", entries)
	}

	if err := os.WriteFile(path, []byte("OBSIDIAN_MCP_TOKEN_FILE=/run/secrets/token\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := CheckEnvFile(path, "OBSIDIAN_MCP_TOKEN"); err != nil {
		t.Errorf("token file convention rejected: %v", err)
	}
}

func TestNormalizeStartMode(t *testing.T) {
	for _, tc := range []struct {
		in           string
		allowDelayed bool
		want         string
		wantErr      bool
	}{
		{"", false, "auto", false},
		{"auto", false, "auto", false},
		{"automatic", true, "auto", false},
		{"manual", false, "manual", false},
		{"demand", true, "manual", false},
		{"delayed", true, "delayed", false},
		{"delayed", false, "", true},
		{"bogus", true, "", true},
	} {
		got, err := normalizeStartMode(tc.in, tc.allowDelayed)
		if tc.wantErr {
			if err == nil {
				t.Errorf("normalizeStartMode(%q, %v) accepted invalid mode", tc.in, tc.allowDelayed)
			}
			continue
		}
		if err != nil || got != tc.want {
			t.Errorf("normalizeStartMode(%q, %v) = %q, %v; want %q", tc.in, tc.allowDelayed, got, err, tc.want)
		}
	}
}
