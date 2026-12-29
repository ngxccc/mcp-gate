package main

import (
	"bytes"
	"encoding/json"
	"mcp-gate/internal/tools"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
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

func TestTelemetrySinceAndCompare(t *testing.T) {
	dir := t.TempDir()
	logPath := filepath.Join(dir, "telemetry.jsonl")
	lines := []string{
		`{"ts":"2026-12-27T09:00:00Z","tool":"read_slices","ok":true,"ms":5,"us":5000,"truncated":true,"respBytes":8800}`,
		`{"ts":"2026-12-28T10:00:00Z","tool":"read_slices","ok":true,"ms":5,"us":5000,"truncated":true,"respBytes":8800}`,
		`{"ts":"2026-12-28T11:00:00Z","tool":"apply_edits","ok":false,"ms":4,"us":4000,"detail":"target not found"}`,
		`{"ts":"2026-12-29T06:00:00Z","tool":"read_slices","ok":true,"ms":4,"us":4000,"truncated":false,"respBytes":14000}`,
		`{"ts":"2026-12-29T07:00:00Z","tool":"apply_edits","ok":true,"ms":3,"us":3000}`,
		`{"ts":"2026-12-29T08:00:00Z","tool":"read_skill","ok":true,"ms":1,"us":1000}`,
	}
	if err := os.WriteFile(logPath, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	now := time.Date(2026, 12, 29, 10, 0, 0, 0, time.UTC)

	// 1. --since with relative duration (6h -> >= 2026-12-29T04:00:00Z): only 3 newer records.
	var out, errBuf bytes.Buffer
	code := runTelemetrySubcommandAt([]string{logPath, "--since", "6h", "--json"}, &out, &errBuf, nil, now)
	if code != 0 {
		t.Fatalf("--since 6h failed: code=%d stderr=%s", code, errBuf.String())
	}
	var sum tools.TelemetrySummary
	if err := json.Unmarshal(out.Bytes(), &sum); err != nil {
		t.Fatalf("unmarshal --since json: %v", err)
	}
	if sum.TotalCalls != 3 || sum.TotalErrors != 0 || sum.TotalTruncated != 0 {
		t.Fatalf("unexpected --since summary: %+v", sum)
	}

	// 2. --compare with RFC3339 cutoff + --since 2d (excludes 2026-12-27 record).
	out.Reset()
	errBuf.Reset()
	code = runTelemetrySubcommandAt([]string{logPath, "--since=2d", "--compare=2026-12-29T00:00:00Z", "--json"}, &out, &errBuf, nil, now)
	if code != 0 {
		t.Fatalf("--compare json failed: code=%d stderr=%s", code, errBuf.String())
	}
	var comp tools.TelemetryComparison
	if err := json.Unmarshal(out.Bytes(), &comp); err != nil {
		t.Fatalf("unmarshal --compare json: %v", err)
	}
	if comp.Before.TotalCalls != 2 || comp.After.TotalCalls != 3 {
		t.Fatalf("expected before=2 after=3 (with 2d since), got before=%d after=%d", comp.Before.TotalCalls, comp.After.TotalCalls)
	}
	if comp.Before.AntiPatterns.TruncationRatioPct != 50.0 || comp.After.AntiPatterns.TruncationRatioPct != 0.0 {
		t.Fatalf("unexpected truncation ratios: before=%.1f after=%.1f",
			comp.Before.AntiPatterns.TruncationRatioPct, comp.After.AntiPatterns.TruncationRatioPct)
	}

	// 3. --compare human-readable text output contains header and per-tool deltas.
	out.Reset()
	errBuf.Reset()
	code = runTelemetrySubcommandAt([]string{logPath, "--compare", "2026-12-29"}, &out, &errBuf, nil, now)
	if code != 0 {
		t.Fatalf("--compare text failed: code=%d stderr=%s", code, errBuf.String())
	}
	txt := out.String()
	for _, want := range []string{"Telemetry Compare (cutoff: 2026-12-29T00:00:00Z)", "read_slices", "apply_edits", "read_skill", "-100.0pp"} {
		if !strings.Contains(txt, want) {
			t.Fatalf("expected %q in compare output:\n%s", want, txt)
		}
	}

	// 4. Invalid --since value returns exit code 2.
	out.Reset()
	errBuf.Reset()
	if code := runTelemetrySubcommandAt([]string{logPath, "--since", "-5h"}, &out, &errBuf, nil, now); code != 2 {
		t.Fatalf("expected exit code 2 for negative duration, got %d", code)
	}
}
