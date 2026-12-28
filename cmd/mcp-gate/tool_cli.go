package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"mcp-gate/internal/config"
	"mcp-gate/internal/tools"
)

func printToolCLIUsage(w io.Writer) {
	fmt.Fprint(w, `Usage:
  mcp-gate cli [options] <tool> ['<json-args>']
  mcp-gate cli --list [--profile full|fast]

Invoke any mcp-gate tool directly without JSON-RPC / MCP handshake overhead
(ideal for /swarm workers, shell scripts, and quick terminal queries).

Options:
  --project <path|name=path>
                            Project directory to expose (repeatable; default: current directory)
  --profile <full|fast>     Tool profile filter (default: full)
  --shell                   Enable shell tools (e.g. run_checks) in allowlist mode
  --raw-shell               Enable /bin/sh -c for this invocation (implies --shell)
  --lsp                     Enable Tier 2 stdio LSP diagnostics
  --read-only               Block all file writes and git commits
  --skills-dir <path>       Additional read-only skills directory (repeatable)
  --telemetry-file <path>   Override JSONL telemetry log path
  --no-telemetry            Disable JSONL telemetry logging
  --json                    Emit structured JSON envelope {"ok":...,"tool":...,"output|error":...}
  --list                    List available tools and exit
  -h, --help                Show this help message

Arguments:
  <tool>                    Tool name (e.g. batch_search, read_slices, quick_outline, apply_edits)
  <json-args>               JSON object of tool arguments (default: stdin if piped, else "{}")

Examples:
  mcp-gate cli batch_search '{"queries":[{"type":"symbol","pattern":"NewRegistry"}]}'
  mcp-gate cli quick_outline '{"paths":["internal/tools/search.go"]}'
  mcp-gate cli --shell run_checks '{"commands":[{"name":"test","command":"go test ./..."}]}'
  echo '{"paths":["go.mod"]}' | mcp-gate cli quick_outline
`)
}

type cliJSONEnvelope struct {
	OK     bool   `json:"ok"`
	Tool   string `json:"tool,omitempty"`
	Output string `json:"output,omitempty"`
	Error  string `json:"error,omitempty"`
}

func runCLISubcommand(args []string, stdin io.Reader, stdout, stderr io.Writer, getenv func(string) string) int {
	var (
		profile       = "full"
		projects      []projectSpec
		skillsDirs    []string
		enableShell   bool
		allowRawShell bool
		enableLSP     bool
		readOnly      bool
		telemetryFile string
		noTelemetry   bool
		jsonOutput    bool
		listOnly      bool
		positionals   []string
		endOfFlags    bool
	)

	nextVal := func(i *int, flag string) (string, error) {
		if *i+1 >= len(args) {
			return "", fmt.Errorf("%s requires a value", flag)
		}
		*i++
		return args[*i], nil
	}

	for i := 0; i < len(args); i++ {
		arg := args[i]
		if endOfFlags {
			positionals = append(positionals, arg)
			continue
		}
		if arg == "--" {
			endOfFlags = true
			continue
		}
		if len(positionals) > 0 && !strings.HasPrefix(arg, "-") {
			positionals = append(positionals, arg)
			continue
		}
		switch {
		case arg == "-h" || arg == "--help":
			printToolCLIUsage(stdout)
			return 0
		case arg == "--list":
			listOnly = true
		case arg == "--json":
			jsonOutput = true
		case arg == "--profile":
			v, err := nextVal(&i, arg)
			if err != nil {
				fmt.Fprintf(stderr, "Error: %v\n", err)
				return 2
			}
			profile = v
		case strings.HasPrefix(arg, "--profile="):
			profile = strings.TrimPrefix(arg, "--profile=")
		case arg == "--project" || arg == "-p":
			v, err := nextVal(&i, arg)
			if err != nil {
				fmt.Fprintf(stderr, "Error: %v\n", err)
				return 2
			}
			spec, err := parseProjectSpec(v)
			if err != nil {
				fmt.Fprintf(stderr, "Error: %v\n", err)
				return 2
			}
			projects = append(projects, spec)
		case strings.HasPrefix(arg, "--project="):
			spec, err := parseProjectSpec(strings.TrimPrefix(arg, "--project="))
			if err != nil {
				fmt.Fprintf(stderr, "Error: %v\n", err)
				return 2
			}
			projects = append(projects, spec)
		case arg == "--shell":
			enableShell = true
		case arg == "--raw-shell":
			enableShell = true
			allowRawShell = true
		case arg == "--lsp":
			enableLSP = true
		case arg == "--read-only":
			readOnly = true
		case arg == "--skills-dir":
			v, err := nextVal(&i, arg)
			if err != nil {
				fmt.Fprintf(stderr, "Error: %v\n", err)
				return 2
			}
			skillsDirs = append(skillsDirs, v)
		case strings.HasPrefix(arg, "--skills-dir="):
			skillsDirs = append(skillsDirs, strings.TrimPrefix(arg, "--skills-dir="))
		case arg == "--telemetry-file":
			v, err := nextVal(&i, arg)
			if err != nil {
				fmt.Fprintf(stderr, "Error: %v\n", err)
				return 2
			}
			telemetryFile = v
		case strings.HasPrefix(arg, "--telemetry-file="):
			telemetryFile = strings.TrimPrefix(arg, "--telemetry-file=")
		case arg == "--no-telemetry":
			noTelemetry = true
		case strings.HasPrefix(arg, "-"):
			fmt.Fprintf(stderr, "Error: unknown flag %q for cli\n", arg)
			return 2
		default:
			positionals = append(positionals, arg)
		}
	}

	homeDir := config.DefaultHomeDirWithEnv(getenv)
	cfg, err := config.NewEphemeralState(homeDir)
	if err != nil {
		return emitCLIError(stdout, stderr, jsonOutput, "", err, 1)
	}

	for _, d := range skillsDirs {
		if _, err := cfg.AddSkillsDir(d); err != nil {
			return emitCLIError(stdout, stderr, jsonOutput, "", err, 1)
		}
	}
	for _, spec := range projects {
		if _, err := cfg.AddWorkspace(spec.Name, spec.Path, true); err != nil {
			return emitCLIError(stdout, stderr, jsonOutput, "", err, 1)
		}
	}
	if len(cfg.ListWorkspaces()) == 0 {
		cwd, err := os.Getwd()
		if err != nil {
			return emitCLIError(stdout, stderr, jsonOutput, "", fmt.Errorf("getwd: %w", err), 1)
		}
		if _, err := cfg.AddWorkspace("", cwd, false); err != nil {
			return emitCLIError(stdout, stderr, jsonOutput, "", err, 1)
		}
	}

	cfg.UpdateSettings(&readOnly, &enableShell, &allowRawShell, nil, nil)
	if enableLSP {
		cfg.SetLSPEnabled(true)
	}

	reg := tools.NewRegistry(cfg)
	if err := reg.SetToolFilter(profile, nil); err != nil {
		return emitCLIError(stdout, stderr, jsonOutput, "", err, 2)
	}

	if listOnly {
		metas := reg.List()
		if jsonOutput {
			enc := json.NewEncoder(stdout)
			enc.SetIndent("", "  ")
			_ = enc.Encode(metas)
			return 0
		}
		for _, m := range metas {
			fmt.Fprintf(stdout, "%-22s %s\n", m.Name, m.Description)
		}
		return 0
	}

	if len(positionals) == 0 {
		fmt.Fprintln(stderr, "Error: missing <tool> name (run 'mcp-gate cli --help' or 'mcp-gate cli --list')")
		return 2
	}
	toolName := strings.TrimSpace(positionals[0])
	if len(positionals) > 2 {
		fmt.Fprintf(stderr, "Error: unexpected extra argument %q\n", positionals[2])
		return 2
	}

	rawArgs, err := resolveToolCLIArgs(positionals[1:], stdin)
	if err != nil {
		return emitCLIError(stdout, stderr, jsonOutput, toolName, err, 2)
	}

	if !noTelemetry && (getenv == nil || strings.TrimSpace(getenv("MCP_GATE_NO_TELEMETRY")) != "1") {
		tPath := strings.TrimSpace(telemetryFile)
		if tPath == "" && getenv != nil {
			tPath = strings.TrimSpace(getenv("MCP_GATE_TELEMETRY_FILE"))
		}
		if tPath == "" {
			tPath = filepath.Join(homeDir, "telemetry.jsonl")
		}
		if tl, err := tools.NewTelemetryLogger(tools.TelemetryLogConfig{Path: tPath}); err == nil {
			reg.SetTelemetryLogger(tl)
		}
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	out, callErr := reg.Call(ctx, toolName, rawArgs)

	reg.StopAllLSP()
	flushCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	_ = reg.CloseTelemetry(flushCtx)

	if callErr != nil {
		return emitCLIError(stdout, stderr, jsonOutput, toolName, callErr, 1)
	}

	if jsonOutput {
		enc := json.NewEncoder(stdout)
		_ = enc.Encode(cliJSONEnvelope{
			OK:     true,
			Tool:   toolName,
			Output: out,
		})
		return 0
	}
	fmt.Fprint(stdout, out)
	if out != "" && !strings.HasSuffix(out, "\n") {
		fmt.Fprintln(stdout)
	}
	return 0
}

func resolveToolCLIArgs(rest []string, stdin io.Reader) (json.RawMessage, error) {
	var raw string
	if len(rest) == 1 {
		if rest[0] == "@-" {
			b, err := readLimitedStdin(stdin)
			if err != nil {
				return nil, err
			}
			raw = strings.TrimSpace(string(b))
		} else {
			raw = strings.TrimSpace(rest[0])
		}
	} else if stdin != nil && !isTerminalReader(stdin) {
		b, err := readLimitedStdin(stdin)
		if err != nil {
			return nil, err
		}
		raw = strings.TrimSpace(string(b))
	}
	if raw == "" {
		return json.RawMessage(`{}`), nil
	}
	if !json.Valid([]byte(raw)) {
		return nil, fmt.Errorf("invalid JSON arguments: %s", raw)
	}
	return json.RawMessage(raw), nil
}

func readLimitedStdin(r io.Reader) ([]byte, error) {
	const maxCLIStdinBytes = 4 * 1024 * 1024
	b, err := io.ReadAll(io.LimitReader(r, maxCLIStdinBytes+1))
	if err != nil {
		return nil, fmt.Errorf("read stdin: %w", err)
	}
	if len(b) > maxCLIStdinBytes {
		return nil, fmt.Errorf("stdin arguments exceed %d bytes", maxCLIStdinBytes)
	}
	return b, nil
}

func isTerminalReader(r io.Reader) bool {
	f, ok := r.(*os.File)
	if !ok {
		return false
	}
	info, err := f.Stat()
	if err != nil {
		return false
	}
	return (info.Mode() & os.ModeCharDevice) != 0
}

func emitCLIError(stdout, stderr io.Writer, jsonOutput bool, tool string, err error, code int) int {
	if jsonOutput {
		enc := json.NewEncoder(stdout)
		_ = enc.Encode(cliJSONEnvelope{
			OK:    false,
			Tool:  tool,
			Error: err.Error(),
		})
		return code
	}
	fmt.Fprintf(stderr, "Error: %v\n", err)
	return code
}
