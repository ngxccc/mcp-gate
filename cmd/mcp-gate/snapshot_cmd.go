package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"

	"mcp-gate/internal/snapshot"
)

func printSnapshotUsage(w io.Writer) {
	fmt.Fprint(w, `Usage: mcp-gate snapshot [options] [project-dir]

Emit a fast, compact project snapshot (stack, git state, top dirs, key scripts)
for agent session startup. In --format agy-hook mode, failures/timeouts fail
open to "{}" so session startup never hangs.

Options:
  --project <dir>           Project directory (default: current directory)
  --format <text|agy-hook>  Output format: plain Markdown (default) or Antigravity
                            SessionStart hook JSON envelope
  --max-bytes <n>           Maximum snapshot size in bytes (256-8192, default: 1800)
  --timeout-ms <ms>         Hard timeout in milliseconds (default: 250)
  -h, --help                Show this help message
`)
}

func runSnapshotSubcommand(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	var (
		projectDir string
		format     = snapshot.FormatText
		maxBytes   = snapshot.DefaultMaxBytes
		timeoutMS  = int(snapshot.DefaultTimeout / time.Millisecond)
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
			printSnapshotUsage(stdout)
			return 0
		case arg == "--project" || arg == "-p":
			v, err := nextVal(&i, arg)
			if err != nil {
				fmt.Fprintf(stderr, "Error: %v\n", err)
				return 2
			}
			projectDir = v
		case strings.HasPrefix(arg, "--project="):
			projectDir = strings.TrimPrefix(arg, "--project=")
		case arg == "--format" || arg == "-f":
			v, err := nextVal(&i, arg)
			if err != nil {
				fmt.Fprintf(stderr, "Error: %v\n", err)
				return 2
			}
			format = v
		case strings.HasPrefix(arg, "--format="):
			format = strings.TrimPrefix(arg, "--format=")
		case arg == "--max-bytes":
			v, err := nextVal(&i, arg)
			if err != nil {
				fmt.Fprintf(stderr, "Error: %v\n", err)
				return 2
			}
			n, err := strconv.Atoi(v)
			if err != nil || n <= 0 {
				fmt.Fprintf(stderr, "Error: invalid --max-bytes %q\n", v)
				return 2
			}
			maxBytes = n
		case strings.HasPrefix(arg, "--max-bytes="):
			v := strings.TrimPrefix(arg, "--max-bytes=")
			n, err := strconv.Atoi(v)
			if err != nil || n <= 0 {
				fmt.Fprintf(stderr, "Error: invalid --max-bytes %q\n", v)
				return 2
			}
			maxBytes = n
		case arg == "--timeout-ms":
			v, err := nextVal(&i, arg)
			if err != nil {
				fmt.Fprintf(stderr, "Error: %v\n", err)
				return 2
			}
			n, err := strconv.Atoi(v)
			if err != nil || n <= 0 {
				fmt.Fprintf(stderr, "Error: invalid --timeout-ms %q\n", v)
				return 2
			}
			timeoutMS = n
		case strings.HasPrefix(arg, "--timeout-ms="):
			v := strings.TrimPrefix(arg, "--timeout-ms=")
			n, err := strconv.Atoi(v)
			if err != nil || n <= 0 {
				fmt.Fprintf(stderr, "Error: invalid --timeout-ms %q\n", v)
				return 2
			}
			timeoutMS = n
		case strings.HasPrefix(arg, "-"):
			fmt.Fprintf(stderr, "Error: unknown flag %q for snapshot\n", arg)
			return 2
		default:
			if projectDir != "" {
				fmt.Fprintf(stderr, "Error: unexpected extra argument %q\n", arg)
				return 2
			}
			projectDir = arg
		}
	}

	normFmt := strings.ToLower(strings.TrimSpace(format))
	if normFmt != snapshot.FormatText && normFmt != snapshot.FormatAgyHook {
		fmt.Fprintf(stderr, "Error: unknown format %q (expected text or agy-hook)\n", format)
		return 2
	}

	if projectDir == "" && stdin != nil && !isTerminalReader(stdin) {
		if b, readErr := io.ReadAll(io.LimitReader(stdin, 64*1024)); readErr == nil && len(b) > 0 {
			var payload struct {
				Cwd           string `json:"cwd"`
				WorkspacePath string `json:"workspacePath"`
				WorkspaceDir  string `json:"workspace_path"`
				ProjectDir    string `json:"projectDir"`
				ProjectPath   string `json:"project_dir"`
				Workspace     string `json:"workspace"`
			}
			if json.Unmarshal(b, &payload) == nil {
				for _, cand := range []string{payload.Cwd, payload.WorkspacePath, payload.WorkspaceDir, payload.ProjectDir, payload.ProjectPath, payload.Workspace} {
					if s := strings.TrimSpace(cand); s != "" {
						projectDir = s
						break
					}
				}
			}
		}
	}

	text, err := snapshot.Build(context.Background(), snapshot.Options{
		ProjectDir: projectDir,
		MaxBytes:   maxBytes,
		Timeout:    time.Duration(timeoutMS) * time.Millisecond,
	})
	if err != nil {
		if normFmt == snapshot.FormatAgyHook {
			fmt.Fprintln(stdout, "{}")
			return 0
		}
		fmt.Fprintf(stderr, "Error: %v\n", err)
		return 1
	}

	formatted, err := snapshot.Format(normFmt, text)
	if err != nil {
		if normFmt == snapshot.FormatAgyHook {
			fmt.Fprintln(stdout, "{}")
			return 0
		}
		fmt.Fprintf(stderr, "Error: %v\n", err)
		return 1
	}
	fmt.Fprintln(stdout, formatted)
	return 0
}
