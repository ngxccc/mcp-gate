package main

import (
	"encoding/json"
	"fmt"
	"io"
	"mcp-gate/internal/tools"
	"strings"
	"time"
)

func runTelemetrySubcommand(args []string, stdout, stderr io.Writer, getenv func(string) string) int {
	return runTelemetrySubcommandAt(args, stdout, stderr, getenv, time.Now())
}

func runTelemetrySubcommandAt(args []string, stdout, stderr io.Writer, getenv func(string) string, now time.Time) int {
	var (
		asJSON     bool
		includeAll bool
		targetPath string
		sinceRaw   string
		compareRaw string
	)
	rest := args
	for len(rest) > 0 {
		arg := rest[0]
		rest = rest[1:]
		switch {
		case arg == "-h" || arg == "--help":
			fmt.Fprint(stdout, `Usage: mcp-gate telemetry [path] [--all] [--since <dur|ts>] [--compare <dur|ts>] [--json]

Summarize JSONL tool-call telemetry logs (latency p50/p95, bytes, truncation, per-tool breakdown).

Options:
  --all                 Include rotated backup files (telemetry.jsonl.1, .2, ...)
  --since <dur|ts>      Only include records at or after a duration (e.g. 24h, 7d) or timestamp (RFC3339 / YYYY-MM-DD)
  --compare <dur|ts>    Split logs at cutoff into Before (< cutoff) vs After (>= cutoff) with per-tool deltas
  --json                Output summary or comparison as JSON
  -h, --help            Show this help message

Default path:
  $MCP_GATE_TELEMETRY_FILE, or $XDG_CONFIG_HOME/mcp-gate/telemetry.jsonl,
  or ~/.config/mcp-gate/telemetry.jsonl
`)
			return 0
		case arg == "--json":
			asJSON = true
		case arg == "--all":
			includeAll = true
		case arg == "--since":
			if len(rest) == 0 {
				fmt.Fprintln(stderr, "Error: flag --since requires a duration or timestamp")
				return 2
			}
			sinceRaw = rest[0]
			rest = rest[1:]
		case strings.HasPrefix(arg, "--since="):
			sinceRaw = strings.TrimPrefix(arg, "--since=")
		case arg == "--compare":
			if len(rest) == 0 {
				fmt.Fprintln(stderr, "Error: flag --compare requires a duration or timestamp")
				return 2
			}
			compareRaw = rest[0]
			rest = rest[1:]
		case strings.HasPrefix(arg, "--compare="):
			compareRaw = strings.TrimPrefix(arg, "--compare=")
		default:
			if strings.HasPrefix(arg, "-") {
				fmt.Fprintf(stderr, "Error: unknown flag %q for telemetry\n", arg)
				return 2
			}
			if targetPath != "" {
				fmt.Fprintf(stderr, "Error: expected at most one telemetry file path, got extra %q\n", arg)
				return 2
			}
			targetPath = arg
		}
	}

	var sinceTime, compareTime time.Time
	if sinceRaw != "" {
		t, err := tools.ParseTelemetryTime(sinceRaw, now)
		if err != nil {
			fmt.Fprintf(stderr, "Error: --since: %v\n", err)
			return 2
		}
		sinceTime = t
	}
	if compareRaw != "" {
		t, err := tools.ParseTelemetryTime(compareRaw, now)
		if err != nil {
			fmt.Fprintf(stderr, "Error: --compare: %v\n", err)
			return 2
		}
		compareTime = t
	}

	if targetPath == "" && getenv != nil {
		targetPath = strings.TrimSpace(getenv("MCP_GATE_TELEMETRY_FILE"))
	}
	if targetPath == "" {
		p, err := tools.DefaultTelemetryPathWithEnv(getenv)
		if err != nil {
			fmt.Fprintf(stderr, "Error: %v\n", err)
			return 1
		}
		targetPath = p
	}

	files := tools.DiscoverTelemetryFiles(targetPath, includeAll)
	if len(files) == 0 {
		fmt.Fprintf(stderr, "No telemetry log found at %s\n", targetPath)
		return 1
	}

	if !compareTime.IsZero() {
		comp, err := tools.CompareTelemetryFiles(files, compareTime, sinceTime)
		if err != nil {
			fmt.Fprintf(stderr, "Error: %v\n", err)
			return 1
		}
		if asJSON {
			enc := json.NewEncoder(stdout)
			enc.SetIndent("", "  ")
			if err := enc.Encode(comp); err != nil {
				fmt.Fprintf(stderr, "Error: %v\n", err)
				return 1
			}
			return 0
		}
		fmt.Fprint(stdout, tools.FormatTelemetryComparison(comp))
		return 0
	}

	summary, err := tools.SummarizeTelemetryFilesFiltered(files, tools.TelemetryFilter{Since: sinceTime})
	if err != nil {
		fmt.Fprintf(stderr, "Error: %v\n", err)
		return 1
	}
	if asJSON {
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		if err := enc.Encode(summary); err != nil {
			fmt.Fprintf(stderr, "Error: %v\n", err)
			return 1
		}
		return 0
	}
	fmt.Fprint(stdout, tools.FormatTelemetrySummary(summary))
	return 0
}
