package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRunStdioSubcommandHelpAndErrors(t *testing.T) {
	var out, errBuf bytes.Buffer
	code := runStdioSubcommand([]string{"--help"}, strings.NewReader(""), &out, &errBuf, func(string) string { return "" })
	if code != 0 || !strings.Contains(out.String(), "--profile <fast|full>") {
		t.Fatalf("unexpected --help result: code=%d out=%q err=%q", code, out.String(), errBuf.String())
	}

	out.Reset()
	errBuf.Reset()
	code = runStdioSubcommand([]string{"--profile", "bogus", "--project", t.TempDir(), "--no-telemetry"}, strings.NewReader(""), &out, &errBuf, func(string) string { return t.TempDir() })
	if code != 2 || !strings.Contains(errBuf.String(), "unknown tool profile") {
		t.Fatalf("expected exit 2 for unknown profile, got code=%d err=%q", code, errBuf.String())
	}
}

func TestRunStdioSubcommandEphemeralAndNoConfigMutation(t *testing.T) {
	proj := t.TempDir()
	xdg := t.TempDir()
	getenv := func(k string) string {
		if k == "XDG_CONFIG_HOME" {
			return xdg
		}
		return ""
	}

	in := strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}` + "\n")
	var out, errBuf bytes.Buffer
	code := runStdioSubcommand([]string{"--profile", "fast", "--project", proj, "--shell", "--no-telemetry"}, in, &out, &errBuf, getenv)
	if code != 0 {
		t.Fatalf("stdio exited %d: stderr=%s", code, errBuf.String())
	}
	if !strings.Contains(out.String(), `"batch_search"`) || !strings.Contains(out.String(), `"run_checks"`) {
		t.Fatalf("unexpected tools/list output: %s", out.String())
	}
	if strings.Contains(out.String(), `"read_file"`) {
		t.Fatalf("fast profile should exclude read_file: %s", out.String())
	}
	// Ephemeral mode must NOT create or mutate config.json in XDG_CONFIG_HOME.
	if _, err := os.Stat(filepath.Join(xdg, "mcp-gate", "config.json")); !os.IsNotExist(err) {
		t.Fatalf("expected stdio ephemeral state not to write config.json, stat err=%v", err)
	}
}
