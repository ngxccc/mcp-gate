package main

import (
	"context"
	"fmt"
	"mcp-gate/internal/config"
	"mcp-gate/internal/security"
	"mcp-gate/internal/server"
	"mcp-gate/internal/tools"
	"mcp-gate/internal/tunnel"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"
)

var version = config.Version

func printVersion() {
	fmt.Printf("mcp-gate %s (%s/%s)\n", version, runtime.GOOS, runtime.GOARCH)
}

func main() {
	if len(os.Args) > 1 && os.Args[1] == "stdio" {
		os.Exit(runStdioSubcommand(os.Args[2:], os.Stdin, os.Stdout, os.Stderr, os.Getenv))
	}
	if len(os.Args) > 1 && os.Args[1] == "cli" {
		os.Exit(runCLISubcommand(os.Args[2:], os.Stdin, os.Stdout, os.Stderr, os.Getenv))
	}
	if len(os.Args) > 1 && os.Args[1] == "snapshot" {
		os.Exit(runSnapshotSubcommand(os.Args[2:], os.Stdin, os.Stdout, os.Stderr))
	}
	if len(os.Args) > 1 && os.Args[1] == "init" {
		os.Exit(runInitSubcommand(os.Args[2:], os.Stdout, os.Stderr, os.Getenv))
	}
	if len(os.Args) > 1 && os.Args[1] == "telemetry" {
		os.Exit(runTelemetrySubcommand(os.Args[2:], os.Stdout, os.Stderr, os.Getenv))
	}
	if len(os.Args) > 1 && isDaemonSubcommand(os.Args[1]) {
		os.Exit(runDaemonSubcommand(os.Args[1], os.Args[2:]))
	}
	opts, err := parseCLIWithEnv(os.Args[1:], os.Getenv)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n\nRun 'mcp-gate --help' for usage.\n", err)
		os.Exit(2)
	}
	if opts.ShowHelp {
		printUsage(os.Stdout)
		return
	}
	if opts.ShowVersion {
		printVersion()
		return
	}

	cfg, err := config.NewState("")
	if err != nil {
		fatal(err)
	}
	stopPreviousInstance(cfg.PIDFile)

	explicitToken := opts.Token
	if explicitToken == "" {
		explicitToken = os.Getenv("MCP_GATE_TOKEN")
	}
	if _, err := cfg.LoadOrCreateToken(explicitToken, opts.RotateToken); err != nil {
		fatal(err)
	}

	// Register project workspaces from --project flags, positional arg, persisted config, or cwd.
	for _, d := range opts.SkillsDirs {
		if _, err := cfg.AddSkillsDir(d); err != nil {
			fatal(err)
		}
	}
	for _, spec := range opts.Projects {
		if _, err := cfg.AddWorkspace(spec.Name, spec.Path, true); err != nil {
			fatal(err)
		}
	}
	if opts.ProjectDir != "" {
		if _, err := cfg.AddWorkspace("", opts.ProjectDir, false); err != nil {
			fatal(err)
		}
	} else if len(cfg.ListWorkspaces()) == 0 {
		if cwd, err := os.Getwd(); err == nil {
			projectArg := cwd
			if opts.SkipJail {
				projectArg = filepath.VolumeName(cwd) + string(filepath.Separator)
			}
			if _, err := cfg.AddWorkspace("", projectArg, false); err != nil {
				fatal(err)
			}
		}
	}

	// Apply startup flags/env overrides only when explicitly set so persisted
	// safe preferences in ~/.config/mcp-gate/config.json survive plain restarts.
	var roPtr, shPtr, rawPtr, jailPtr *bool
	if opts.ReadOnly || os.Getenv("MCP_GATE_READ_ONLY") == "1" {
		v := true
		roPtr = &v
	}
	if opts.EnableShell || os.Getenv("MCP_GATE_ENABLE_SHELL") == "1" {
		v := true
		shPtr = &v
	}
	if opts.AllowRawShell || os.Getenv("MCP_GATE_ALLOW_RAW_SHELL") == "1" {
		v := true
		rawPtr = &v
	}
	if opts.SkipJail || os.Getenv("MCP_GATE_SKIP_JAIL") == "1" {
		v := true
		jailPtr = &v
	}
	cfg.UpdateSettings(roPtr, shPtr, rawPtr, jailPtr, nil)
	if opts.RemoteDashboard || os.Getenv("MCP_GATE_REMOTE_DASHBOARD") == "1" {
		cfg.SetRemoteDashboard(true)
	}
	snap := cfg.Snapshot()
	ro, sh, raw, jail := snap.ReadOnly, snap.ShellEnabled, snap.AllowRawShell, snap.SkipJail
	_ = ro

	cfg.FunnelHost = os.Getenv("MCP_GATE_FUNNEL_HOST")

	var pubPtr, cfPtr, modePtr *string
	pubURL := opts.PublicURL
	if pubURL == "" {
		if envPub := strings.TrimSpace(os.Getenv("MCP_GATE_PUBLIC_URL")); envPub != "" {
			clean, err := validatePublicURL(envPub)
			if err != nil {
				fatal(err)
			}
			pubURL = clean
		}
	}
	if pubURL != "" {
		pubPtr = &pubURL
	}
	cfTunnel := opts.CloudflareTunnel
	if cfTunnel == "" {
		cfTunnel = strings.TrimSpace(os.Getenv("MCP_GATE_CF_TUNNEL"))
	}
	if cfTunnel != "" {
		cfPtr = &cfTunnel
	}

	// Tunnel mode override (CLI > env > persisted config).
	mode := snap.TunnelMode
	if envMode := os.Getenv("MCP_GATE_TUNNEL"); envMode != "" {
		mode = envMode
		modePtr = &mode
	}
	if opts.TunnelMode != "" {
		mode = opts.TunnelMode
		modePtr = &mode
	}
	if cfTunnel != "" && mode != "cloudflare" {
		mode = "cloudflare"
		modePtr = &mode
	}
	if pubPtr != nil || cfPtr != nil || modePtr != nil {
		if err := cfg.SetTunnelConfig(modePtr, pubPtr, cfPtr); err != nil {
			fatal(err)
		}
	}
	snap = cfg.Snapshot()
	mode = snap.TunnelMode
	pubURL = snap.StaticPublicURL

	// Pick free port starting from requested port.
	ln, actualPort, err := listenFreePort(opts.Port)
	if err != nil {
		fatal(err)
	}
	cfg.Port = actualPort
	cfg.SetTunnelState(mode, pubURL, "")

	// Write PID file safely (never kill unrelated processes on the port).
	_ = config.WriteFileAtomic(cfg.PIDFile, []byte(strconv.Itoa(os.Getpid())+"\n"), 0o600)
	defer func() { _ = os.Remove(cfg.PIDFile) }()

	reg := tools.NewRegistry(cfg)
	noTelemetry := opts.NoTelemetry || os.Getenv("MCP_GATE_NO_TELEMETRY") == "1"
	if !noTelemetry {
		telemetryPath := opts.TelemetryFile
		if telemetryPath == "" {
			telemetryPath = strings.TrimSpace(os.Getenv("MCP_GATE_TELEMETRY_FILE"))
		}
		if tl, err := tools.NewTelemetryLogger(tools.TelemetryLogConfig{Path: telemetryPath}); err != nil {
			fmt.Fprintf(os.Stderr, "Telemetry warning: %v\n", err)
		} else {
			reg.SetTelemetryLogger(tl)
		}
	}
	oauth := security.NewOAuthStore(cfg.OAuthFile)
	tun := tunnel.NewManager(cfg)
	srv := server.New(cfg, reg, oauth, tun)

	httpSrv := &http.Server{
		Handler:           srv.Handler(),
		ReadHeaderTimeout: 15 * time.Second,
	}

	dashURL := fmt.Sprintf("http://127.0.0.1:%d/", actualPort)
	fmt.Printf("mcp-gate v%s (Go static build)\n", version)
	wsList := cfg.ListWorkspaces()
	if len(wsList) == 1 {
		fmt.Printf("Workspace: %s (%s)\n", wsList[0].Name, wsList[0].Path)
	} else {
		fmt.Printf("Workspaces (%d, workspace param required on tool calls):\n", len(wsList))
		for _, ws := range wsList {
			fmt.Printf("  - %s: %s\n", ws.Name, ws.Path)
		}
	}
	if sd := cfg.GetSkillsDirs(); len(sd) > 0 {
		fmt.Printf("Skills:    %d dir(s)\n", len(sd))
	}
	fmt.Printf("Dashboard: %s\n", dashURL)
	fmt.Printf("Config:    %s\n", cfg.ConfigFile)
	if tl := reg.TelemetryLogger(); tl != nil {
		fmt.Printf("Telemetry: %s\n", tl.Path())
	} else {
		fmt.Println("Telemetry: OFF")
	}
	fmt.Printf("Local MCP: http://127.0.0.1:%d/mcp/<token> (token stored in %s)\n", actualPort, cfg.TokenFile)
	if jail {
		fmt.Println("WARNING: --dangerously-skip-jail is ON. AI can access the entire filesystem.")
	}
	if sh && raw {
		fmt.Println("WARNING: --allow-raw-shell is ON. Arbitrary /bin/sh -c commands are enabled.")
	} else if sh {
		fmt.Println("Shell:     ON (allowlist mode, no /bin/sh -c)")
	} else {
		fmt.Println("Shell:     OFF (default; toggle in dashboard)")
	}
	if tip := tools.FormatMissingOptionalToolsTip(); tip != "" {
		fmt.Printf("Tip:       %s\n", tip)
	}
	fmt.Println("Press Ctrl+C to stop.")

	go func() {
		if err := tun.Start(mode); err != nil {
			fmt.Fprintf(os.Stderr, "Tunnel warning: %v\n", err)
		}
	}()

	if !opts.NoOpen {
		go func() {
			time.Sleep(500 * time.Millisecond)
			openBrowser(dashURL)
		}()
	}

	go func() {
		if err := httpSrv.Serve(ln); err != nil && err != http.ErrServerClosed {
			fatal(err)
		}
	}()

	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, os.Interrupt, syscall.SIGTERM)
	<-sigCh

	fmt.Println("\nShutting down...")
	tun.Stop()
	reg.StopAllJobs()
	reg.StopAllLSP()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	_ = httpSrv.Shutdown(ctx)
	flushCtx, flushCancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer flushCancel()
	_ = reg.CloseTelemetry(flushCtx)
}

func listenFreePort(start int) (net.Listener, int, error) {
	for i := 0; i <= 20; i++ {
		p := start + i
		ln, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", p))
		if err == nil {
			return ln, p, nil
		}
	}
	return nil, 0, fmt.Errorf("no free port found starting at %d", start)
}

func stopPreviousInstance(pidFile string) {
	pid, alive := readLivePID(pidFile)
	if !alive {
		return
	}
	_ = terminatePID(pid, pidFile, 2*time.Second)
}

func openBrowser(url string) {
	switch runtime.GOOS {
	case "windows":
		_ = exec.Command("cmd", "/c", "start", "", url).Start()
	case "darwin":
		_ = exec.Command("open", url).Start()
	default:
		_ = exec.Command("xdg-open", url).Start()
	}
}

func fatal(err error) {
	fmt.Fprintf(os.Stderr, "Error: %v\n", err)
	os.Exit(1)
}
