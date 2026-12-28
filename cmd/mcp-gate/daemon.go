package main

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"mcp-gate/internal/config"
	"mcp-gate/internal/tools"
)

const maxLogRotateBytes = 5 * 1024 * 1024

func isDaemonSubcommand(arg string) bool {
	switch arg {
	case "start", "stop", "restart", "status", "logs":
		return true
	}
	return false
}

func runDaemonSubcommand(cmdName string, args []string) int {
	cfg, err := config.NewState("")
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		return 1
	}
	switch cmdName {
	case "start":
		return cmdStart(cfg, args)
	case "stop":
		return cmdStop(cfg)
	case "restart":
		return cmdRestart(cfg, args)
	case "status":
		return cmdStatus(cfg, args)
	case "logs":
		return cmdLogs(cfg, args)
	default:
		fmt.Fprintf(os.Stderr, "Error: unknown command %q\n", cmdName)
		return 2
	}
}

func cmdStart(cfg *config.State, args []string) int {
	opts, err := parseCLIWithEnv(args, os.Getenv)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n\nRun 'mcp-gate --help' for usage.\n", err)
		return 2
	}
	if opts.ShowHelp {
		printUsage(os.Stdout)
		return 0
	}
	if opts.ShowVersion {
		printVersion()
		return 0
	}

	if pid, alive := readLivePID(cfg.PIDFile); alive {
		fmt.Fprintf(os.Stderr, "mcp-gate is already running (pid %d).\nUse 'mcp-gate restart' or 'mcp-gate stop'.\n", pid)
		return 1
	}
	if err := spawnDaemon(cfg, args); err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		return 1
	}
	return 0
}

func cmdRestart(cfg *config.State, args []string) int {
	// Validate flags before stopping the running instance.
	opts, err := parseCLIWithEnv(args, os.Getenv)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n\nRun 'mcp-gate --help' for usage.\n", err)
		return 2
	}
	if opts.ShowHelp {
		printUsage(os.Stdout)
		return 0
	}
	if opts.ShowVersion {
		printVersion()
		return 0
	}

	if pid, alive := readLivePID(cfg.PIDFile); alive {
		if err := terminatePID(pid, cfg.PIDFile, 5*time.Second); err != nil {
			fmt.Fprintf(os.Stderr, "Error stopping pid %d: %v\n", pid, err)
			return 1
		}
		fmt.Printf("Stopped previous mcp-gate (pid %d).\n", pid)
	}
	if err := spawnDaemon(cfg, args); err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		return 1
	}
	return 0
}

func cmdStop(cfg *config.State) int {
	pid, alive := readLivePID(cfg.PIDFile)
	if !alive {
		_ = os.Remove(cfg.PIDFile)
		fmt.Println("mcp-gate is not running.")
		return 0
	}
	if err := terminatePID(pid, cfg.PIDFile, 5*time.Second); err != nil {
		fmt.Fprintf(os.Stderr, "Error stopping pid %d: %v\n", pid, err)
		return 1
	}
	fmt.Printf("Stopped mcp-gate (pid %d).\n", pid)
	return 0
}

func cmdStatus(cfg *config.State, args []string) int {
	for _, a := range args {
		if a == "-h" || a == "--help" {
			fmt.Println("Usage: mcp-gate status")
			return 0
		}
		fmt.Fprintf(os.Stderr, "Error: unknown argument %q for status\n", a)
		return 2
	}
	snap := cfg.Snapshot()
	pid, alive := readLivePID(cfg.PIDFile)
	if alive {
		fmt.Printf("Status:     running (pid %d)\n", pid)
	} else {
		fmt.Println("Status:     stopped")
	}
	fmt.Printf("Config:     %s\n", cfg.ConfigFile)
	fmt.Printf("Log:        %s\n", cfg.LogFile)
	fmt.Printf("Tunnel:     %s\n", snap.TunnelMode)
	if snap.StaticPublicURL != "" {
		fmt.Printf("Public URL: %s\n", snap.StaticPublicURL)
	}
	if snap.CloudflareTunnel != "" {
		fmt.Printf("CF Tunnel:  %s\n", snap.CloudflareTunnel)
	}
	if len(snap.Workspaces) == 0 {
		fmt.Println("Workspaces: (none configured yet)")
	} else {
		fmt.Printf("Workspaces: %d\n", len(snap.Workspaces))
		for _, ws := range snap.Workspaces {
			fmt.Printf("  - %s: %s\n", ws.Name, ws.Path)
		}
	}
	if tip := tools.FormatMissingOptionalToolsTip(); tip != "" {
		fmt.Printf("Tip:        %s\n", tip)
	}
	if !alive {
		return 1
	}
	return 0
}

func cmdLogs(cfg *config.State, args []string) int {
	follow := false
	lines := 50
	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch {
		case arg == "-h" || arg == "--help":
			fmt.Println("Usage: mcp-gate logs [-f|--follow] [-n|--lines <count>]")
			return 0
		case arg == "-f" || arg == "--follow":
			follow = true
		case arg == "-n" || arg == "--lines":
			if i+1 >= len(args) {
				fmt.Fprintf(os.Stderr, "Error: flag %s requires a number\n", arg)
				return 2
			}
			i++
			n, err := strconv.Atoi(args[i])
			if err != nil || n < 0 {
				fmt.Fprintf(os.Stderr, "Error: invalid line count %q\n", args[i])
				return 2
			}
			lines = n
		case strings.HasPrefix(arg, "--lines="):
			val := strings.TrimPrefix(arg, "--lines=")
			n, err := strconv.Atoi(val)
			if err != nil || n < 0 {
				fmt.Fprintf(os.Stderr, "Error: invalid line count %q\n", val)
				return 2
			}
			lines = n
		case strings.HasPrefix(arg, "-n") && len(arg) > 2:
			val := arg[2:]
			n, err := strconv.Atoi(val)
			if err != nil || n < 0 {
				fmt.Fprintf(os.Stderr, "Error: invalid line count %q\n", val)
				return 2
			}
			lines = n
		default:
			fmt.Fprintf(os.Stderr, "Error: unknown flag %q for logs\n", arg)
			return 2
		}
	}

	return tailLogFile(cfg.LogFile, lines, follow, os.Stdout, os.Stderr)
}

func spawnDaemon(cfg *config.State, args []string) error {
	exe, err := os.Executable()
	if err != nil {
		return fmt.Errorf("resolve executable: %w", err)
	}
	if resolved, err := filepath.EvalSymlinks(exe); err == nil {
		exe = resolved
	}

	rotateLogIfLarge(cfg.LogFile, maxLogRotateBytes)
	logFile, err := os.OpenFile(cfg.LogFile, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return fmt.Errorf("open log file %s: %w", cfg.LogFile, err)
	}
	_, _ = fmt.Fprintf(logFile, "\n--- mcp-gate starting at %s ---\n", time.Now().Format(time.RFC3339))

	childArgs := append([]string{"--no-open"}, args...)
	cmd := exec.Command(exe, childArgs...)
	cmd.Stdin = nil
	cmd.Stdout = logFile
	cmd.Stderr = logFile
	setDetachedProcAttr(cmd)

	if err := cmd.Start(); err != nil {
		_ = logFile.Close()
		return fmt.Errorf("start background process: %w", err)
	}
	childPID := cmd.Process.Pid
	_ = logFile.Close()

	// Wait briefly to detect immediate startup failures (invalid path/flags/tunnel config).
	done := make(chan error, 1)
	go func() {
		done <- cmd.Wait()
	}()
	select {
	case err := <-done:
		tail := readLastLines(cfg.LogFile, 20)
		if tail != "" {
			return fmt.Errorf("mcp-gate exited immediately (%v):\n%s", err, tail)
		}
		return fmt.Errorf("mcp-gate exited immediately: %v", err)
	case <-time.After(600 * time.Millisecond):
		// Confirm child wrote its PID file or is still alive.
		if _, alive := readLivePID(cfg.PIDFile); !alive && !processAlive(childPID) {
			return errors.New("mcp-gate failed to stay running; check 'mcp-gate logs'")
		}
	}

	snap := cfg.Snapshot()
	fmt.Printf("Started mcp-gate in background (pid %d).\n", childPID)
	fmt.Printf("Config: %s\n", cfg.ConfigFile)
	fmt.Printf("Logs:   %s (follow: mcp-gate logs -f)\n", cfg.LogFile)
	if snap.StaticPublicURL != "" {
		fmt.Printf("Public: %s\n", snap.StaticPublicURL)
	}
	return nil
}

func rotateLogIfLarge(path string, maxBytes int64) {
	info, err := os.Stat(path)
	if err != nil || info.Size() < maxBytes {
		return
	}
	_ = os.Rename(path, path+".1")
}

func readLivePID(pidFile string) (int, bool) {
	raw, err := os.ReadFile(pidFile)
	if err != nil {
		return 0, false
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(raw)))
	if err != nil || pid <= 0 || pid == os.Getpid() {
		return 0, false
	}
	if !isMCPGateProcess(pid) {
		return pid, false
	}
	return pid, processAlive(pid)
}

func readLastLines(path string, n int) string {
	data, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	return lastNLines(data, n)
}

func lastNLines(data []byte, n int) string {
	if n <= 0 || len(data) == 0 {
		return ""
	}
	trimmed := bytes.TrimRight(data, "\n")
	if len(trimmed) == 0 {
		return ""
	}
	lines := bytes.Split(trimmed, []byte("\n"))
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return string(bytes.Join(lines, []byte("\n"))) + "\n"
}

func tailLogFile(path string, lines int, follow bool, stdout, stderr io.Writer) int {
	f, err := os.Open(path)
	if err != nil {
		if os.IsNotExist(err) {
			fmt.Fprintf(stderr, "No log file yet at %s (start with 'mcp-gate start').\n", path)
			return 1
		}
		fmt.Fprintf(stderr, "Error reading log file: %v\n", err)
		return 1
	}
	defer f.Close()

	data, err := io.ReadAll(f)
	if err != nil {
		fmt.Fprintf(stderr, "Error reading log file: %v\n", err)
		return 1
	}
	if lines > 0 {
		_, _ = io.WriteString(stdout, lastNLines(data, lines))
	}
	if !follow {
		return 0
	}

	offset := int64(len(data))
	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, os.Interrupt, syscall.SIGTERM)
	defer signal.Stop(sigCh)

	ticker := time.NewTicker(250 * time.Millisecond)
	defer ticker.Stop()

	for {
		select {
		case <-sigCh:
			return 0
		case <-ticker.C:
			info, err := os.Stat(path)
			if err != nil {
				continue
			}
			if info.Size() < offset {
				// File was truncated or rotated.
				_ = f.Close()
				nf, err := os.Open(path)
				if err != nil {
					continue
				}
				f = nf
				offset = 0
			}
			if info.Size() == offset {
				continue
			}
			if _, err := f.Seek(offset, io.SeekStart); err != nil {
				continue
			}
			n, _ := io.Copy(stdout, f)
			offset += n
		}
	}
}
