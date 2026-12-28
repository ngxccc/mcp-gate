package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCLISubcommandHelpAndList(t *testing.T) {
	var out, errBuf bytes.Buffer
	code := runCLISubcommand([]string{"--help"}, strings.NewReader(""), &out, &errBuf, func(string) string { return "" })
	if code != 0 {
		t.Fatalf("--help exit=%d stderr=%s", code, errBuf.String())
	}
	if !strings.Contains(out.String(), "mcp-gate cli") {
		t.Fatalf("unexpected help output: %s", out.String())
	}

	out.Reset()
	errBuf.Reset()
	code = runCLISubcommand([]string{"--list", "--profile", "fast", "--no-telemetry"}, strings.NewReader(""), &out, &errBuf, func(string) string { return "" })
	if code != 0 {
		t.Fatalf("--list exit=%d stderr=%s", code, errBuf.String())
	}
	if !strings.Contains(out.String(), "batch_search") || strings.Contains(out.String(), "fetch_url") {
		t.Fatalf("expected fast profile tools only, got:\n%s", out.String())
	}
}

func TestCLISubcommandDirectCallAndJSONEnvelope(t *testing.T) {
	projDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(projDir, "demo.go"), []byte("package demo\n\nfunc HelloCLI() {}\n"), 0o644); err != nil {
		t.Fatalf("write demo.go: %v", err)
	}
	tFile := filepath.Join(t.TempDir(), "telemetry.jsonl")

	var out, errBuf bytes.Buffer
	code := runCLISubcommand(
		[]string{
			"--project", projDir,
			"--telemetry-file", tFile,
			"--json",
			"batch_search",
			`{"queries":[{"type":"symbol","pattern":"HelloCLI"}]}`,
		},
		strings.NewReader(""),
		&out,
		&errBuf,
		func(string) string { return "" },
	)
	if code != 0 {
		t.Fatalf("cli batch_search exit=%d stdout=%s stderr=%s", code, out.String(), errBuf.String())
	}
	var env cliJSONEnvelope
	if err := json.Unmarshal(out.Bytes(), &env); err != nil {
		t.Fatalf("unmarshal envelope: %v (raw=%s)", err, out.String())
	}
	if !env.OK || env.Tool != "batch_search" || !strings.Contains(env.Output, "Definitions:") || !strings.Contains(env.Output, "demo.go:3") {
		t.Fatalf("unexpected envelope: %+v", env)
	}

	// Verify telemetry was written to unified JSONL log.
	tBytes, err := os.ReadFile(tFile)
	if err != nil {
		t.Fatalf("read telemetry file: %v", err)
	}
	if !strings.Contains(string(tBytes), `"tool":"batch_search"`) {
		t.Fatalf("expected telemetry entry for batch_search, got:\n%s", string(tBytes))
	}
}

func TestCLISubcommandStdinArgsAndReadOnly(t *testing.T) {
	projDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(projDir, "a.txt"), []byte("hello\n"), 0o644); err != nil {
		t.Fatalf("write a.txt: %v", err)
	}

	// Piped stdin JSON args.
	var out, errBuf bytes.Buffer
	code := runCLISubcommand(
		[]string{"--project", projDir, "--no-telemetry", "quick_outline"},
		strings.NewReader(`{"paths":["a.txt"]}`),
		&out,
		&errBuf,
		func(string) string { return "" },
	)
	if code != 0 {
		t.Fatalf("stdin quick_outline exit=%d stderr=%s", code, errBuf.String())
	}
	if !strings.Contains(out.String(), "### a.txt") {
		t.Fatalf("expected outline for a.txt, got:\n%s", out.String())
	}

	// Read-only enforcement blocks apply_edits.
	out.Reset()
	errBuf.Reset()
	code = runCLISubcommand(
		[]string{"--project", projDir, "--read-only", "--no-telemetry", "apply_edits", `{"edits":[{"path":"b.txt","create":"x"}]}`},
		strings.NewReader(""),
		&out,
		&errBuf,
		func(string) string { return "" },
	)
	if code == 0 {
		t.Fatalf("expected non-zero exit in --read-only mode, got stdout=%s", out.String())
	}
}
