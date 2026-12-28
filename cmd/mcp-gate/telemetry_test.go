package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"mcp-gate/internal/tools"
)

func TestParseCLITelemetryFlags(t *testing.T) {
	opts, err := parseCLI([]string{"--telemetry-file", "/tmp/custom.jsonl"})
	if err != nil {
		t.Fatalf("parseCLI --telemetry-file failed: %v", err)
	}
	if opts.TelemetryFile != "/tmp/custom.jsonl" || opts.NoTelemetry {
		t.Fatalf("unexpected opts: %+v", opts)
	}

	opts, err = parseCLI([]string{"--no-telemetry"})
	if err != nil {
		t.Fatalf("parseCLI --no-telemetry failed: %v", err)
	}
	if !opts.NoTelemetry {
		t.Fatalf("expected NoTelemetry=true")
	}

	if _, err := parseCLI([]string{"--no-telemetry", "--telemetry-file", "/tmp/a.jsonl"}); err == nil {
		t.Fatalf("expected error when combining --no-telemetry and --telemetry-file")
	}
}

func TestRunTelemetrySubcommand(t *testing.T) {
	dir := t.TempDir()
	logPath := filepath.Join(dir, "telemetry.jsonl")
	backupPath := logPath + ".1"

	if err := os.WriteFile(backupPath, []byte(`{"ts":"2026-12-28T04:00:00Z","tool":"git_status","ok":true,"ms":1,"us":800,"reqBytes":2,"respBytes":40}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(logPath, []byte(`{"ts":"2026-12-28T05:00:00Z","tool":"read_slices","ok":true,"ms":2,"us":1500,"reqBytes":50,"respBytes":1200}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	// Default text summary (active file only).
	var out, errBuf bytes.Buffer
	code := runTelemetrySubcommand([]string{logPath}, &out, &errBuf, nil)
	if code != 0 {
		t.Fatalf("exit code = %d, stderr = %s", code, errBuf.String())
	}
	if !strings.Contains(out.String(), "read_slices") || strings.Contains(out.String(), "git_status") {
		t.Fatalf("unexpected text output:\n%s", out.String())
	}

	// JSON output with --all must include rotated backup.
	out.Reset()
	errBuf.Reset()
	code = runTelemetrySubcommand([]string{logPath, "--all", "--json"}, &out, &errBuf, nil)
	if code != 0 {
		t.Fatalf("exit code = %d, stderr = %s", code, errBuf.String())
	}
	var sum tools.TelemetrySummary
	if err := json.Unmarshal(out.Bytes(), &sum); err != nil {
		t.Fatalf("invalid json output: %v\n%s", err, out.String())
	}
	if sum.TotalCalls != 2 || len(sum.Files) != 2 {
		t.Fatalf("expected 2 calls across 2 files, got %+v", sum)
	}

	// Missing file returns non-zero exit code cleanly.
	out.Reset()
	errBuf.Reset()
	code = runTelemetrySubcommand([]string{filepath.Join(dir, "missing.jsonl")}, &out, &errBuf, nil)
	if code == 0 {
		t.Fatalf("expected non-zero exit code for missing telemetry file")
	}
}
