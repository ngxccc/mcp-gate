package main

import (
	"fmt"
	"io"
	"strings"

	"mcp-gate/internal/adapters"
)

func printInitUsage(w io.Writer) {
	fmt.Fprint(w, `Usage: mcp-gate init <agy|omp> [options]

Install or print host adapter files (plugin manifest, MCP config, SessionStart hook,
and routing rules) for Antigravity (agy) or OMP without mutating project GEMINI.md.

Targets:
  agy                       Antigravity native plugin (plugin.json, mcp_config.json,
                            hooks.json, rules/AGENTS.md)
  omp                       OMP stdio MCP config and routing rules (mcp.json, AGENTS.md)

Options:
  --global                  Install to user global config dir (~/.gemini/config/plugins/mcp-gate for agy)
  --project <dir>           Install into <dir>/.agents/plugins/mcp-gate or <dir>/.omp/mcp-gate
  --dest <dir>              Install into an explicit destination directory
  --profile <fast|full>     MCP tool profile in generated config (default: fast)
  --binary <path>           Binary name or absolute path to embed (default: mcp-gate)
  --print                   Print rendered files to stdout without writing disk (chezmoi-friendly)
  --force                   Overwrite existing files in destination directory
  -h, --help                Show this help message

Examples:
  mcp-gate init agy
  mcp-gate init agy --print
  mcp-gate init omp --dest ~/.config/omp/mcp-gate --force
`)
}

func runInitSubcommand(args []string, stdout, stderr io.Writer, getenv func(string) string) int {
	var (
		target     string
		global     = true
		projectDir string
		destDir    string
		profile    = "fast"
		binary     = "mcp-gate"
		printOnly  bool
		force      bool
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
			printInitUsage(stdout)
			return 0
		case arg == "--global":
			global = true
		case arg == "--project" || arg == "-p":
			v, err := nextVal(&i, arg)
			if err != nil {
				fmt.Fprintf(stderr, "Error: %v\n", err)
				return 2
			}
			projectDir = v
			global = false
		case strings.HasPrefix(arg, "--project="):
			projectDir = strings.TrimPrefix(arg, "--project=")
			global = false
		case arg == "--dest":
			v, err := nextVal(&i, arg)
			if err != nil {
				fmt.Fprintf(stderr, "Error: %v\n", err)
				return 2
			}
			destDir = v
		case strings.HasPrefix(arg, "--dest="):
			destDir = strings.TrimPrefix(arg, "--dest=")
		case arg == "--profile":
			v, err := nextVal(&i, arg)
			if err != nil {
				fmt.Fprintf(stderr, "Error: %v\n", err)
				return 2
			}
			profile = v
		case strings.HasPrefix(arg, "--profile="):
			profile = strings.TrimPrefix(arg, "--profile=")
		case arg == "--binary":
			v, err := nextVal(&i, arg)
			if err != nil {
				fmt.Fprintf(stderr, "Error: %v\n", err)
				return 2
			}
			binary = v
		case strings.HasPrefix(arg, "--binary="):
			binary = strings.TrimPrefix(arg, "--binary=")
		case arg == "--print":
			printOnly = true
		case arg == "--force":
			force = true
		case strings.HasPrefix(arg, "-"):
			fmt.Fprintf(stderr, "Error: unknown flag %q for init\n", arg)
			return 2
		default:
			if target != "" {
				fmt.Fprintf(stderr, "Error: unexpected extra argument %q\n", arg)
				return 2
			}
			target = arg
		}
	}

	if target == "" {
		fmt.Fprintln(stderr, "Error: missing target (expected 'agy' or 'omp'; run 'mcp-gate init --help')")
		return 2
	}

	opts := adapters.Options{
		Profile: profile,
		Binary:  binary,
		Force:   force,
	}

	if printOnly {
		files, err := adapters.Render(target, opts)
		if err != nil {
			fmt.Fprintf(stderr, "Error: %v\n", err)
			return 2
		}
		for idx, f := range files {
			if idx > 0 {
				fmt.Fprintln(stdout)
			}
			fmt.Fprintf(stdout, "=== %s ===\n%s", f.RelPath, f.Content)
			if !strings.HasSuffix(f.Content, "\n") {
				fmt.Fprintln(stdout)
			}
		}
		return 0
	}

	if destDir == "" {
		home := ""
		if getenv != nil {
			home = getenv("HOME")
		}
		var err error
		destDir, err = adapters.DefaultDestDir(target, global, projectDir, home)
		if err != nil {
			fmt.Fprintf(stderr, "Error: %v\n", err)
			return 2
		}
	}

	res, err := adapters.Install(target, destDir, opts)
	if err != nil {
		fmt.Fprintf(stderr, "Error: %v\n", err)
		return 1
	}

	fmt.Fprintf(stdout, "Installed %s adapter in %s\n", res.Target, res.DestDir)
	for _, f := range res.Written {
		fmt.Fprintf(stdout, "  + %s\n", f)
	}
	for _, f := range res.Skipped {
		fmt.Fprintf(stdout, "  = %s (exists; pass --force to overwrite)\n", f)
	}
	return 0
}
