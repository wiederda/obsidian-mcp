package main

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// The intermediary exits while the server's input pipe remains open in the
// test process, reproducing a pipe inherited by another process.
func TestParentLifecycleHelper(t *testing.T) {
	mode := os.Getenv("OBSIDIAN_MCP_PARENT_TEST_MODE")
	if mode == "" {
		return
	}
	dir := os.Getenv("OBSIDIAN_MCP_PARENT_TEST_DIR")
	if mode == "parent" {
		child := exec.Command(os.Args[0], "-test.run=^TestParentLifecycleHelper$")
		child.Env = append(os.Environ(), "OBSIDIAN_MCP_PARENT_TEST_MODE=child")
		child.Stdin, child.Stdout, child.Stderr = os.Stdin, os.Stdout, os.Stderr
		if err := child.Start(); err != nil {
			os.Exit(2)
		}
		for {
			if _, err := os.Stat(filepath.Join(dir, "release")); err == nil {
				os.Exit(0)
			}
			time.Sleep(20 * time.Millisecond)
		}
	}
	ctx, cancel := watchStdioParent(context.Background())
	defer cancel()
	check, release := parentExitCheck()
	if check != nil {
		release()
	}
	if err := os.WriteFile(filepath.Join(dir, "ready"), []byte(strconv.Itoa(os.Getppid())+" check="+strconv.FormatBool(check != nil)), 0o600); err != nil {
		os.Exit(2)
	}
	code := run(ctx, []string{"stdio"}, os.Stdin, os.Stdout, os.Stderr)
	_ = os.WriteFile(filepath.Join(dir, "exit"), []byte(strconv.Itoa(code)), 0o600)
	os.Exit(code)
}

func TestStdioExitsWhenParentExitsWithInputStillOpen(t *testing.T) {
	configPath := writeValidConfig(t)
	dir := t.TempDir()
	cmd := exec.Command(os.Args[0], "-test.run=^TestParentLifecycleHelper$")
	cmd.Env = append(os.Environ(), "OBSIDIAN_MCP_PARENT_TEST_MODE=parent",
		"OBSIDIAN_MCP_PARENT_TEST_DIR="+dir, "OBSIDIAN_MCP_CONFIG="+configPath)
	reader, input, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	defer input.Close()
	cmd.Stdin = reader
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	_ = reader.Close()
	defer func() { _ = cmd.Process.Kill() }()
	waitFile := func(name string) []byte {
		t.Helper()
		deadline := time.Now().Add(15 * time.Second)
		for time.Now().Before(deadline) {
			if data, err := os.ReadFile(filepath.Join(dir, name)); err == nil {
				return data
			}
			time.Sleep(25 * time.Millisecond)
		}
		t.Fatalf("timed out waiting for %s", name)
		return nil
	}
	if ready := string(waitFile("ready")); !strings.HasSuffix(ready, "check=true") {
		t.Fatalf("parent monitoring unavailable: %s", ready)
	}
	if err := os.WriteFile(filepath.Join(dir, "release"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := cmd.Wait(); err != nil {
		t.Fatal(err)
	}
	// Keep input open until the child has exited.
	if code := string(waitFile("exit")); code != "0" {
		t.Fatalf("server exit code = %s, want 0", code)
	}
}
