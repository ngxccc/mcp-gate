package main

import (
	"fmt"
	"io"
	"mcp-gate/internal/config"
	"strconv"
	"strings"
)

type projectSpec struct {
	Name string
	Path string
}

type cliOptions struct {
	Port             int
	Token            string
	RotateToken      bool
	TunnelMode       string // "", "cloudflare", "funnel", "none"
	PublicURL        string
	CloudflareTunnel string
	NoOpen           bool
	ReadOnly         bool
	EnableShell      bool
	AllowRawShell    bool
	SkipJail         bool
	RemoteDashboard  bool
	ProjectDir       string
	Projects         []projectSpec
	SkillsDirs       []string
	TelemetryFile    string
	NoTelemetry      bool
	ShowHelp         bool
	ShowVersion      bool
}

func printUsage(w io.Writer) {
	fmt.Fprintf(w, `mcp-gate v%s — local MCP bridge over HTTPS tunnel with web dashboard

Usage:
  mcp-gate [command] [options] [project-dir]
  mcp-gate [options] [project-dir]
  mcp-gate [project-dir] [options]

Commands:
  start [options] [dir]     Run mcp-gate detached in the background (logs to ~/.config/mcp-gate/mcp-gate.log)
  stop                      Stop the background mcp-gate process
  restart [options] [dir]   Stop and restart mcp-gate in the background
  status                    Show daemon status, PID, config, and workspaces
  logs [-f] [-n <count>]    Show or follow background log output (default: last 50 lines)
  stdio [options] [dir]     Run MCP server over stdin/stdout (default --profile fast for local agents like agy/omp)
  cli [options] <tool> [json]
                            Invoke a tool directly without MCP handshake (ideal for /swarm workers & scripts)
  snapshot [options] [dir]  Emit compact project snapshot (--format text|agy-hook, 250ms fail-open)
  init <agy|omp> [options]  Install or --print host adapter files (plugin, hooks, MCP config, rules)
  telemetry [path] [--all] [--since <dur|ts>] [--compare <dur|ts>] [--json]
                            Summarize or compare JSONL tool-call telemetry logs

Arguments:
  project-dir               Project directory to expose (default: current directory,
                            or filesystem root when --dangerously-skip-jail is set)

Server options:
  -p, --port <port>         Local listen port on 127.0.0.1 (1-65535, default: 9494)
      --project <spec>      Register workspace (repeatable): name=/path or /path
      --skills-dir <dir>    Add global read-only skills directory (repeatable)
      --tunnel <mode>       Tunnel mode: cloudflare | funnel | none
      --no-tunnel           Local only (shortcut for --tunnel none)
      --public-url <url>    Fixed HTTPS origin (e.g. https://mcp.ngxc.io.vn) for
                            named tunnels or external reverse proxies
      --cf-tunnel <name>    Cloudflare Named Tunnel name/ID (requires --public-url)
      --no-open             Do not open the dashboard in a browser automatically
      --telemetry-file <path>
                            JSONL telemetry log path (default: ~/.config/mcp-gate/telemetry.jsonl)
      --no-telemetry        Disable JSONL telemetry file logging

Authentication options:
  -t, --token <token>       Explicit master token (min 16 chars; overrides MCP_GATE_TOKEN)
      --rotate-token        Generate and persist a new master token in ~/.config/mcp-gate/token

Security options:
      --read-only           Block all file writes and edits
      --enable-shell        Enable shell tools in allowlist mode (no /bin/sh -c)
      --allow-raw-shell     Allow arbitrary /bin/sh -c execution (requires --enable-shell)
      --dangerously-skip-jail
                            Disable project folder jail (full filesystem access)
      --remote-dashboard    Allow accessing /dashboard over the public domain (MCP token login)

General options:
  -v, --version             Print version and exit
  -h, --help                Show this help message and exit

Environment variables:
  MCP_GATE_TOKEN            Explicit master token
  MCP_GATE_TUNNEL           Default tunnel mode (cloudflare | funnel | none)
  MCP_GATE_PUBLIC_URL       Same as --public-url
  MCP_GATE_CF_TUNNEL        Same as --cf-tunnel
  MCP_GATE_FUNNEL_HOST      Override Tailscale Funnel DNS hostname
  MCP_GATE_READ_ONLY=1      Same as --read-only
  MCP_GATE_ENABLE_SHELL=1   Same as --enable-shell
  MCP_GATE_ALLOW_RAW_SHELL=1
                            Same as --allow-raw-shell
  MCP_GATE_SKIP_JAIL=1      Same as --dangerously-skip-jail
  MCP_GATE_REMOTE_DASHBOARD=1
                            Same as --remote-dashboard
  MCP_GATE_TELEMETRY_FILE   Same as --telemetry-file
  MCP_GATE_NO_TELEMETRY=1   Same as --no-telemetry

Examples:
  mcp-gate ./my-project
  mcp-gate start
  mcp-gate logs -f
  mcp-gate restart
  mcp-gate --project api=./api --project web=./web
  mcp-gate --no-tunnel --no-open -p 8080 ./my-project
  mcp-gate ./my-project --tunnel cloudflare --enable-shell
  mcp-gate --read-only --tunnel none
  mcp-gate --rotate-token ./my-project
`, version)
}

func parseCLI(args []string) (cliOptions, error) {
	return parseCLIWithEnv(args, nil)
}

func parseCLIWithEnv(args []string, getenv func(string) string) (cliOptions, error) {
	opts := cliOptions{Port: 9494}
	var (
		hasTunnel   bool
		hasNoTunnel bool
		positionals []string
		endOfFlags  bool
	)

	nextValue := func(i int, flagName, inline string, hasInline bool) (string, int, error) {
		if hasInline {
			if inline == "" {
				return "", i, fmt.Errorf("flag %s requires a value", flagName)
			}
			return inline, i, nil
		}
		if i+1 >= len(args) {
			return "", i, fmt.Errorf("flag %s requires a value", flagName)
		}
		return args[i+1], i + 1, nil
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
		if !strings.HasPrefix(arg, "-") || arg == "-" {
			positionals = append(positionals, arg)
			continue
		}

		name := arg
		inline := ""
		hasInline := false
		if eq := strings.IndexByte(arg, '='); eq >= 0 {
			name = arg[:eq]
			inline = arg[eq+1:]
			hasInline = true
		} else if len(arg) > 2 && arg[0] == '-' && arg[1] != '-' {
			// Support attached short flag value: -p8080, -tsecret...
			switch arg[:2] {
			case "-p", "-t":
				name = arg[:2]
				inline = arg[2:]
				hasInline = true
			}
		}

		switch name {
		case "-h", "--help":
			if hasInline {
				return opts, fmt.Errorf("flag %s does not accept a value", name)
			}
			opts.ShowHelp = true
			return opts, nil
		case "-v", "--version":
			if hasInline {
				return opts, fmt.Errorf("flag %s does not accept a value", name)
			}
			opts.ShowVersion = true
			return opts, nil
		case "-p", "--port":
			val, next, err := nextValue(i, name, inline, hasInline)
			if err != nil {
				return opts, err
			}
			i = next
			p, err := strconv.Atoi(val)
			if err != nil || p < 1 || p > 65535 {
				return opts, fmt.Errorf("invalid port %q (expected integer between 1 and 65535)", val)
			}
			opts.Port = p
		case "--project":
			val, next, err := nextValue(i, name, inline, hasInline)
			if err != nil {
				return opts, err
			}
			i = next
			spec, err := parseProjectSpec(val)
			if err != nil {
				return opts, err
			}
			opts.Projects = append(opts.Projects, spec)
		case "--skills-dir":
			val, next, err := nextValue(i, name, inline, hasInline)
			if err != nil {
				return opts, err
			}
			i = next
			p := strings.TrimSpace(val)
			if p == "" {
				return opts, fmt.Errorf("flag --skills-dir requires a directory path")
			}
			opts.SkillsDirs = append(opts.SkillsDirs, p)
		case "-t", "--token":
			val, next, err := nextValue(i, name, inline, hasInline)
			if err != nil {
				return opts, err
			}
			i = next
			opts.Token = val
		case "--rotate-token":
			if hasInline {
				return opts, fmt.Errorf("flag %s does not accept a value", name)
			}
			opts.RotateToken = true
		case "--tunnel":
			val, next, err := nextValue(i, name, inline, hasInline)
			if err != nil {
				return opts, err
			}
			i = next
			val = strings.ToLower(strings.TrimSpace(val))
			if val != "cloudflare" && val != "funnel" && val != "none" {
				return opts, fmt.Errorf("invalid tunnel mode %q (expected cloudflare, funnel, or none)", val)
			}
			if hasNoTunnel && val != "none" {
				return opts, fmt.Errorf("cannot combine --no-tunnel with --tunnel %s", val)
			}
			opts.TunnelMode = val
			hasTunnel = true
		case "--no-tunnel":
			if hasInline {
				return opts, fmt.Errorf("flag %s does not accept a value", name)
			}
			if hasTunnel && opts.TunnelMode != "none" {
				return opts, fmt.Errorf("cannot combine --no-tunnel with --tunnel %s", opts.TunnelMode)
			}
			opts.TunnelMode = "none"
			hasNoTunnel = true
		case "--public-url":
			val, next, err := nextValue(i, name, inline, hasInline)
			if err != nil {
				return opts, err
			}
			i = next
			clean, err := validatePublicURL(val)
			if err != nil {
				return opts, err
			}
			opts.PublicURL = clean
		case "--cf-tunnel":
			val, next, err := nextValue(i, name, inline, hasInline)
			if err != nil {
				return opts, err
			}
			i = next
			opts.CloudflareTunnel = strings.TrimSpace(val)
		case "--no-open":
			if hasInline {
				return opts, fmt.Errorf("flag %s does not accept a value", name)
			}
			opts.NoOpen = true
		case "--telemetry-file":
			val, next, err := nextValue(i, name, inline, hasInline)
			if err != nil {
				return opts, err
			}
			i = next
			p := strings.TrimSpace(val)
			if p == "" {
				return opts, fmt.Errorf("flag --telemetry-file requires a file path")
			}
			opts.TelemetryFile = p
		case "--no-telemetry":
			if hasInline {
				return opts, fmt.Errorf("flag %s does not accept a value", name)
			}
			opts.NoTelemetry = true
		case "--read-only":
			if hasInline {
				return opts, fmt.Errorf("flag %s does not accept a value", name)
			}
			opts.ReadOnly = true
		case "--enable-shell":
			if hasInline {
				return opts, fmt.Errorf("flag %s does not accept a value", name)
			}
			opts.EnableShell = true
		case "--allow-raw-shell":
			if hasInline {
				return opts, fmt.Errorf("flag %s does not accept a value", name)
			}
			opts.AllowRawShell = true
		case "--dangerously-skip-jail":
			if hasInline {
				return opts, fmt.Errorf("flag %s does not accept a value", name)
			}
			opts.SkipJail = true
		case "--remote-dashboard":
			if hasInline {
				return opts, fmt.Errorf("flag %s does not accept a value", name)
			}
			opts.RemoteDashboard = true
		default:
			return opts, fmt.Errorf("unknown flag %q", name)
		}
	}

	if len(positionals) > 1 {
		return opts, fmt.Errorf("expected at most 1 project directory, got %d (%s)", len(positionals), strings.Join(positionals, ", "))
	}
	if len(positionals) == 1 {
		opts.ProjectDir = positionals[0]
	}
	if opts.Token != "" && opts.RotateToken {
		return opts, fmt.Errorf("cannot combine --token with --rotate-token")
	}
	if opts.NoTelemetry && opts.TelemetryFile != "" {
		return opts, fmt.Errorf("cannot combine --no-telemetry with --telemetry-file")
	}
	enableShell := opts.EnableShell || (getenv != nil && getenv("MCP_GATE_ENABLE_SHELL") == "1")
	if opts.AllowRawShell && !enableShell {
		return opts, fmt.Errorf("--allow-raw-shell requires --enable-shell (or MCP_GATE_ENABLE_SHELL=1)")
	}
	if opts.CloudflareTunnel != "" {
		if opts.TunnelMode != "" && opts.TunnelMode != "cloudflare" {
			return opts, fmt.Errorf("--cf-tunnel requires --tunnel cloudflare (got %s)", opts.TunnelMode)
		}
		if opts.PublicURL == "" {
			return opts, fmt.Errorf("--cf-tunnel requires --public-url (e.g. https://mcp.ngxc.io.vn)")
		}
		if opts.TunnelMode == "" {
			opts.TunnelMode = "cloudflare"
		}
	}
	return opts, nil
}

func parseProjectSpec(raw string) (projectSpec, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return projectSpec{}, fmt.Errorf("invalid --project value (expected name=/path or /path)")
	}
	if eq := strings.IndexByte(s, '='); eq >= 0 {
		name := strings.TrimSpace(s[:eq])
		p := strings.TrimSpace(s[eq+1:])
		if name == "" || p == "" {
			return projectSpec{}, fmt.Errorf("invalid --project %q (expected name=/path)", raw)
		}
		return projectSpec{Name: name, Path: p}, nil
	}
	return projectSpec{Path: s}, nil
}

func validatePublicURL(raw string) (string, error) {
	return config.ValidatePublicURL(raw)
}
