package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"mcp-gate/internal/config"
	"mcp-gate/internal/server"
	"mcp-gate/internal/tools"
)

func printStdioUsage(w io.Writer) {
	fmt.Fprint(w, `Usage: mcp-gate stdio [options] [project-dir]

Run mcp-gate as a local stdio MCP server (ideal for Antigravity/agy, OMP, Claude Code, OpenCode).
Uses an ephemeral in-memory state so parallel agent sessions never conflict with the HTTP daemon.

Options:
  --profile <fast|full>     Tool profile: fast (default, 7-8 high-leverage tools, ~5 KB schema)
                            or full (all 22 tools)
  --tools <a,b,c>           Explicit comma-separated tool allowlist (overrides --profile)
  --project <path|name=path>
                            Project directory to expose (repeatable; default: current directory)
  --shell                   Enable shell tools (e.g. run_checks) in allowlist mode
  --raw-shell               Enable /bin/sh -c for this stdio session (implies --shell)
  --allow-any-cwd           Accept per-call cwd/directory paths dynamically (for local plugins like agy/omp)
  --lsp                     Enable Tier 2 stdio LSP diagnostics for this session
  --read-only               Block all file writes and git commits
  --skills-dir <path>       Additional read-only skills directory (repeatable)
  --telemetry-file <path>   Override JSONL telemetry log path
  --no-telemetry            Disable JSONL telemetry logging
  -h, --help                Show this help message
`)
}

func runStdioSubcommand(args []string, stdin io.Reader, stdout, stderr io.Writer, getenv func(string) string) int {
	var (
		profile       = "fast"
		explicitTools []string
		projects      []projectSpec
		projectDir    string
		skillsDirs    []string
		enableShell   bool
		allowRawShell bool
		allowAnyCwd   bool
		enableLSP     bool
		readOnly      bool
		telemetryFile string
		noTelemetry   bool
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
		switch {
		case arg == "-h" || arg == "--help":
			printStdioUsage(stdout)
			return 0
		case arg == "--profile":
			v, err := nextVal(&i, arg)
			if err != nil {
				fmt.Fprintf(stderr, "Error: %v\n", err)
				return 2
			}
			profile = v
		case strings.HasPrefix(arg, "--profile="):
			profile = strings.TrimPrefix(arg, "--profile=")
		case arg == "--tools":
			v, err := nextVal(&i, arg)
			if err != nil {
				fmt.Fprintf(stderr, "Error: %v\n", err)
				return 2
			}
			explicitTools = append(explicitTools, strings.Split(v, ",")...)
		case strings.HasPrefix(arg, "--tools="):
			explicitTools = append(explicitTools, strings.Split(strings.TrimPrefix(arg, "--tools="), ",")...)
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
		case arg == "--allow-any-cwd":
			allowAnyCwd = true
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
			fmt.Fprintf(stderr, "Error: unknown flag %q for stdio\n", arg)
			return 2
		default:
			if projectDir != "" {
				fmt.Fprintf(stderr, "Error: unexpected extra argument %q\n", arg)
				return 2
			}
			projectDir = arg
		}
	}

	homeDir := config.DefaultHomeDirWithEnv(getenv)
	cfg, err := config.NewEphemeralState(homeDir)
	if err != nil {
		fmt.Fprintf(stderr, "Error: %v\n", err)
		return 1
	}

	for _, d := range skillsDirs {
		if _, err := cfg.AddSkillsDir(d); err != nil {
			fmt.Fprintf(stderr, "Error: %v\n", err)
			return 1
		}
	}
	for _, spec := range projects {
		if _, err := cfg.AddWorkspace(spec.Name, spec.Path, true); err != nil {
			fmt.Fprintf(stderr, "Error: %v\n", err)
			return 1
		}
	}
	if projectDir != "" {
		if _, err := cfg.AddWorkspace("", projectDir, false); err != nil {
			fmt.Fprintf(stderr, "Error: %v\n", err)
			return 1
		}
	} else if len(cfg.ListWorkspaces()) == 0 {
		cwd, err := os.Getwd()
		if err != nil {
			fmt.Fprintf(stderr, "Error: getwd: %v\n", err)
			return 1
		}
		if _, err := cfg.AddWorkspace("", cwd, false); err != nil {
			fmt.Fprintf(stderr, "Error: %v\n", err)
			return 1
		}
	}

	cfg.UpdateSettings(&readOnly, &enableShell, &allowRawShell, nil, nil)
	if enableLSP {
		cfg.SetLSPEnabled(true)
	}

	reg := tools.NewRegistry(cfg)
	if allowAnyCwd {
		reg.SetAllowAnyCwd(true)
	}
	if err := reg.SetToolFilter(profile, explicitTools); err != nil {
		fmt.Fprintf(stderr, "Error: %v\n", err)
		return 2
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

	srv := server.New(cfg, reg, nil, nil)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	serveErr := srv.ServeStdio(ctx, stdin, stdout)

	reg.StopAllLSP()
	flushCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	_ = reg.CloseTelemetry(flushCtx)

	if serveErr != nil {
		fmt.Fprintf(stderr, "Error: %v\n", serveErr)
		return 1
	}
	return 0
}
