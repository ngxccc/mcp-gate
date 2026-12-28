package main

import (
	"encoding/json"
	"fmt"
	"io"
	"strings"

	"mcp-gate/internal/tools"
)

func runTelemetrySubcommand(args []string, stdout, stderr io.Writer, getenv func(string) string) int {
	var (
		asJSON     bool
		includeAll bool
		targetPath string
	)
	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch arg {
		case "-h", "--help":
			fmt.Fprint(stdout, `Usage: mcp-gate telemetry [path] [--all] [--json]

Summarize JSONL tool-call telemetry logs (latency p50/p95, bytes, truncation, per-tool breakdown).

Options:
  --all       Include rotated backup files (telemetry.jsonl.1, .2, ...)
  --json      Output summary as JSON
  -h, --help  Show this help message

Default path:
  $MCP_GATE_TELEMETRY_FILE, or $XDG_CONFIG_HOME/mcp-gate/telemetry.jsonl,
  or ~/.config/mcp-gate/telemetry.jsonl
`)
			return 0
		case "--json":
			asJSON = true
		case "--all":
			includeAll = true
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

	summary, err := tools.SummarizeTelemetryFiles(files)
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
