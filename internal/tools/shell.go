package tools

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"mcp-gate/internal/security"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"sync"
	"time"
)

type CmdResult struct {
	ExitCode int
	Output   string
	TimedOut bool
	MS       int64
}

type Job struct {
	ID        string `json:"id"`
	Workspace string `json:"workspace,omitempty"`
	Command   string `json:"command"`
	PID       int    `json:"pid"`
	StartedAt string `json:"startedAt"`
	mu        sync.Mutex
	Status    string `json:"status"`
	ExitCode  *int   `json:"exitCode"`
	Log       string `json:"-"`
	cmd       *exec.Cmd
}

type JobSummary struct {
	ID        string `json:"id"`
	Workspace string `json:"workspace,omitempty"`
	Command   string `json:"command"`
	Status    string `json:"status"`
	StartedAt string `json:"startedAt"`
	ExitCode  *int   `json:"exitCode,omitempty"`
}

func (j *Job) appendLog(chunk string) {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.Log += chunk
	if len(j.Log) > 200_000 {
		j.Log = j.Log[len(j.Log)-200_000:]
	}
}

func (j *Job) Stop() {
	j.mu.Lock()
	cmd := j.cmd
	if j.Status == "running" {
		j.Status = "stopped"
	}
	j.mu.Unlock()
	if cmd != nil && cmd.Process != nil {
		killProcessGroup(cmd)
	}
}

func (j *Job) Info() (string, string, *int, string) {
	j.mu.Lock()
	defer j.mu.Unlock()
	tail := j.Log
	if len(tail) > 4000 {
		tail = tail[len(tail)-4000:]
	}
	return j.Status, j.StartedAt, j.ExitCode, tail
}

type syncWriter struct {
	fn func(string)
}

func (w syncWriter) Write(p []byte) (int, error) {
	w.fn(string(p))
	return len(p), nil
}

func (r *Registry) buildCommand(ctx context.Context, command string) (*exec.Cmd, string, error) {
	ws, err := r.workspaceOf(ctx)
	if err != nil {
		return nil, "", err
	}
	snap := r.cfg.Snapshot()
	if !snap.ShellEnabled {
		return nil, "", errors.New("shell is disabled (default). Enable it in the mcp-gate dashboard")
	}
	if snap.AllowRawShell {
		var cmd *exec.Cmd
		if runtime.GOOS == "windows" {
			cmd = exec.CommandContext(ctx, "cmd.exe", "/d", "/s", "/c", command)
		} else {
			cmd = exec.CommandContext(ctx, "/bin/sh", "-c", command)
		}
		cmd.Dir = ws.Path
		cmd.Env = scrubbedEnv(os.Environ())
		setProcessGroup(cmd)
		return cmd, "raw-shell", nil
	}
	argv, err := security.ParseArgv(command)
	if err != nil {
		return nil, "", err
	}
	prog, args, err := security.ValidateAllowlistCommand(argv, snap.AllowedCommands, !snap.SkipJail)
	if err != nil {
		return nil, "", err
	}
	resolved, err := exec.LookPath(prog)
	if err != nil {
		return nil, "", fmt.Errorf("executable %q not found on PATH", prog)
	}
	cmd := exec.CommandContext(ctx, resolved, args...)
	cmd.Dir = ws.Path
	if prog == "git" && !snap.SkipJail {
		cmd.Env = scrubbedEnv(os.Environ(), "GIT_CEILING_DIRECTORIES="+parentDir(ws.Path))
	} else {
		cmd.Env = scrubbedEnv(os.Environ())
	}
	setProcessGroup(cmd)
	return cmd, "allowlist:" + prog, nil
}

// scrubbedEnv strips common secret/credential and agent-socket environment
// variables so allowed subprocesses cannot accidentally inherit daemon tokens
// or cloud API keys.
func scrubbedEnv(base []string, extra ...string) []string {
	exact := map[string]bool{
		"SSH_AUTH_SOCK":         true,
		"SSH_AGENT_PID":         true,
		"AWS_ACCESS_KEY_ID":     true,
		"AWS_SECRET_ACCESS_KEY": true,
		"AWS_SESSION_TOKEN":     true,
		"OPENAI_API_KEY":        true,
		"ANTHROPIC_API_KEY":     true,
		"GEMINI_API_KEY":        true,
		"GOOGLE_API_KEY":        true,
		"CLOUDFLARE_API_TOKEN":  true,
		"CF_API_TOKEN":          true,
		"GH_TOKEN":              true,
		"GITHUB_TOKEN":          true,
		"NPM_TOKEN":             true,
		"PYPI_TOKEN":            true,
		"DOCKER_AUTH_CONFIG":    true,
		"MCP_GATE_TOKEN":        true,
	}
	suffixes := []string{
		"_SECRET",
		"_API_KEY",
		"_ACCESS_KEY",
		"_PRIVATE_KEY",
		"_PASSWORD",
		"_AUTH_TOKEN",
		"_CREDENTIAL",
		"_CREDENTIALS",
	}
	overrideKeys := make(map[string]bool, len(extra))
	for _, kv := range extra {
		if k, _, ok := strings.Cut(kv, "="); ok {
			overrideKeys[k] = true
		}
	}
	out := make([]string, 0, len(base)+len(extra))
	for _, kv := range base {
		k, _, ok := strings.Cut(kv, "=")
		if !ok || overrideKeys[k] {
			continue
		}
		upper := strings.ToUpper(k)
		if exact[upper] {
			continue
		}
		drop := false
		for _, sfx := range suffixes {
			if strings.HasSuffix(upper, sfx) {
				drop = true
				break
			}
		}
		if !drop {
			out = append(out, kv)
		}
	}
	return append(out, extra...)
}

func (r *Registry) execSingleCommand(ctx context.Context, command string, timeoutMS int) (CmdResult, error) {
	if timeoutMS <= 0 {
		timeoutMS = 120_000
	}
	if timeoutMS > 600_000 {
		timeoutMS = 600_000
	}
	cctx, cancel := context.WithTimeout(ctx, time.Duration(timeoutMS)*time.Millisecond)
	defer cancel()

	cmd, _, err := r.buildCommand(cctx, command)
	if err != nil {
		return CmdResult{}, err
	}
	var buf bytes.Buffer
	cmd.Stdout = &buf
	cmd.Stderr = &buf

	t0 := time.Now()
	err = cmd.Start()
	if err != nil {
		return CmdResult{ExitCode: -1, Output: err.Error(), MS: time.Since(t0).Milliseconds()}, nil
	}
	done := make(chan error, 1)
	go func() {
		done <- cmd.Wait()
	}()
	timedOut := false
	var waitErr error
	select {
	case waitErr = <-done:
	case <-cctx.Done():
		timedOut = true
		killProcessGroup(cmd)
		waitErr = <-done
	}
	out := strings.TrimSpace(buf.String())
	if len(out) > 300_000 {
		out = out[len(out)-300_000:]
	}
	if timedOut {
		out += "\n[timed out]"
	}
	code := 0
	if waitErr != nil {
		var exitErr *exec.ExitError
		if errors.As(waitErr, &exitErr) {
			code = exitErr.ExitCode()
		} else {
			code = -1
		}
	}
	return CmdResult{ExitCode: code, Output: out, TimedOut: timedOut, MS: time.Since(t0).Milliseconds()}, nil
}

func (r *Registry) startJob(ctx context.Context, command string) (*Job, error) {
	ws, err := r.workspaceOf(ctx)
	if err != nil {
		return nil, err
	}
	cmd, _, err := r.buildCommand(WithWorkspace(context.Background(), ws), command)
	if err != nil {
		return nil, err
	}
	r.jobsMu.Lock()
	r.jobSeq++
	id := fmt.Sprintf("job-%d", r.jobSeq)
	r.jobsMu.Unlock()

	job := &Job{
		ID:        id,
		Workspace: ws.Name,
		Command:   command,
		StartedAt: time.Now().UTC().Format(time.RFC3339),
		Status:    "running",
		cmd:       cmd,
	}
	w := syncWriter{fn: job.appendLog}
	cmd.Stdout = w
	cmd.Stderr = w
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	job.PID = cmd.Process.Pid
	r.jobsMu.Lock()
	r.jobs[id] = job
	r.jobsMu.Unlock()

	go func() {
		err := cmd.Wait()
		code := 0
		if err != nil {
			var exitErr *exec.ExitError
			if errors.As(err, &exitErr) {
				code = exitErr.ExitCode()
			} else {
				code = -1
			}
		}
		job.mu.Lock()
		if job.Status == "running" {
			job.Status = "exited"
		}
		job.ExitCode = &code
		job.mu.Unlock()
	}()
	return job, nil
}

func (r *Registry) ListJobs() []JobSummary {
	return r.ListJobsForWorkspace("")
}

func (r *Registry) ListJobsForWorkspace(wsName string) []JobSummary {
	r.jobsMu.Lock()
	defer r.jobsMu.Unlock()
	out := make([]JobSummary, 0, len(r.jobs))
	for _, j := range r.jobs {
		if wsName != "" && j.Workspace != wsName {
			continue
		}
		st, started, code, _ := j.Info()
		out = append(out, JobSummary{
			ID:        j.ID,
			Workspace: j.Workspace,
			Command:   j.Command,
			Status:    st,
			StartedAt: started,
			ExitCode:  code,
		})
	}
	return out
}

func (r *Registry) StopJobByID(id string) bool {
	r.jobsMu.Lock()
	j, ok := r.jobs[id]
	r.jobsMu.Unlock()
	if !ok {
		return false
	}
	j.Stop()
	return true
}

func (r *Registry) StopJobInWorkspace(id, wsName string) bool {
	r.jobsMu.Lock()
	j, ok := r.jobs[id]
	r.jobsMu.Unlock()
	if !ok || j.Workspace != wsName {
		return false
	}
	j.Stop()
	return true
}

func parentDir(p string) string {
	idx := strings.LastIndexAny(p, `/\`)
	if idx <= 0 {
		return p
	}
	return p[:idx]
}

var defaultProbeBinaries = []string{
	"go", "node", "npm", "npx", "pnpm", "bun",
	"rustc", "cargo", "python3", "pip3", "pytest",
	"git", "rg", "fd", "ast-grep", "make", "docker", "podman",
	"cloudflared", "tailscale",
}

func (r *Registry) shellTools() []ToolDef {
	return []ToolDef{
		{
			Name:        "execute_command",
			Description: "Run one allowlisted command.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"command":    map[string]any{"type": "string"},
					"timeout_ms": map[string]any{"type": "integer"},
					"maxChars":   map[string]any{"type": "integer"},
					"spill":      map[string]any{"type": "boolean"},
				},
				"required": []string{"command"},
			},
			Shell:       true,
			Destructive: true,
			Run: func(ctx context.Context, raw json.RawMessage) (string, error) {
				a, err := decodeArgs[struct {
					Command   string `json:"command"`
					TimeoutMS int    `json:"timeout_ms"`
					MaxChars  int    `json:"maxChars"`
					Spill     bool   `json:"spill"`
				}](raw)
				if err != nil {
					return "", err
				}
				budget := a.MaxChars
				if budget <= 0 {
					budget = DefaultInlineBytes
				}
				if budget < 256 {
					budget = 256
				}
				if budget > MaxInlineOverride {
					budget = MaxInlineOverride
				}
				res, err := r.execSingleCommand(ctx, a.Command, a.TimeoutMS)
				if err != nil {
					return "", err
				}
				out := res.Output
				if out == "" {
					out = "(no output)"
				}
				return applyInlineBudget(ctx, r, fmt.Sprintf("Exit code: %d (%dms)\n\n%s", res.ExitCode, res.MS, out), budgetOpts{
					maxBytes:     budget,
					headTail:     true,
					headRatio:    0.25,
					spill:        a.Spill,
					spillTag:     "execute_command",
					recoveryHint: "pass maxChars or spill:true",
				}), nil
			},
		},
		{
			Name:        "run_checks",
			Description: "Run parallel checks with folded output.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"commands": map[string]any{
						"type": "array",
						"items": map[string]any{
							"type": "object",
							"properties": map[string]any{
								"name":       map[string]any{"type": "string"},
								"command":    map[string]any{"type": "string"},
								"timeoutSec": map[string]any{"type": "integer"},
							},
							"required": []string{"command"},
						},
					},
					"outputMode":  map[string]any{"type": "string", "enum": []string{"compact", "full"}},
					"concurrency": map[string]any{"type": "integer"},
					"maxChars":    map[string]any{"type": "integer"},
					"spill":       map[string]any{"type": "boolean"},
				},
				"required": []string{"commands"},
			},
			Shell:       true,
			Destructive: true,
			Run: func(ctx context.Context, raw json.RawMessage) (string, error) {
				a, err := decodeArgs[struct {
					Commands []struct {
						Name       string `json:"name"`
						Command    string `json:"command"`
						TimeoutSec int    `json:"timeoutSec"`
					} `json:"commands"`
					OutputMode  string `json:"outputMode"`
					Concurrency int    `json:"concurrency"`
					MaxChars    int    `json:"maxChars"`
					Spill       bool   `json:"spill"`
				}](raw)
				if err != nil {
					return "", err
				}
				if len(a.Commands) == 0 {
					return "(no commands)", nil
				}
				if len(a.Commands) > 12 {
					a.Commands = a.Commands[:12]
				}
				conc := a.Concurrency
				if conc <= 0 {
					conc = 4
				}
				if conc > 8 {
					conc = 8
				}
				budget := a.MaxChars
				if budget <= 0 {
					budget = DefaultInlineBytes
				}
				if budget < 256 {
					budget = 256
				}
				if budget > MaxInlineOverride {
					budget = MaxInlineOverride
				}
				type checkOutcome struct {
					header    string
					body      string
					needsBody bool
				}
				outcomes := make([]checkOutcome, len(a.Commands))
				var wg sync.WaitGroup
				sem := make(chan struct{}, conc)
				for i, c := range a.Commands {
					wg.Add(1)
					go func(idx int, name, command string, tsec int) {
						defer wg.Done()
						sem <- struct{}{}
						defer func() { <-sem }()
						if name == "" {
							name = command
						}
						timeoutMS := 60_000
						if tsec > 0 {
							timeoutMS = tsec * 1000
						}
						res, err := r.execSingleCommand(ctx, command, timeoutMS)
						if err != nil {
							outcomes[idx] = checkOutcome{header: fmt.Sprintf("FAIL %s: %v", name, err)}
							return
						}
						if res.ExitCode == 0 && a.OutputMode != "full" {
							outcomes[idx] = checkOutcome{header: fmt.Sprintf("PASS %s (%dms)", name, res.MS)}
							return
						}
						label := "PASS"
						if res.ExitCode != 0 {
							label = fmt.Sprintf("FAIL (exit %d)", res.ExitCode)
						}
						body := res.Output
						if body == "" {
							body = "(no output)"
						}
						outcomes[idx] = checkOutcome{
							header:    fmt.Sprintf("%s %s (%dms)", label, name, res.MS),
							body:      body,
							needsBody: true,
						}
					}(i, c.Name, c.Command, c.TimeoutSec)
				}
				wg.Wait()
				fullParts := make([]string, len(outcomes))
				usedHeader := 0
				verboseCount := 0
				for i, o := range outcomes {
					if o.needsBody {
						fullParts[i] = o.header + "\n" + o.body
						usedHeader += len(o.header) + 3
						verboseCount++
					} else {
						fullParts[i] = o.header
						usedHeader += len(o.header) + 2
					}
				}
				fullJoined := strings.Join(fullParts, "\n\n")
				results := fullParts
				if verboseCount > 0 && len(fullJoined) > budget {
					avail := budget - usedHeader
					perBody := avail / verboseCount
					if perBody < 600 {
						perBody = 600
					}
					results = make([]string, len(outcomes))
					for i, o := range outcomes {
						if !o.needsBody {
							results[i] = o.header
							continue
						}
						results[i] = o.header + "\n" + foldHeadTailCtx(ctx, o.body, perBody, 0.25)
					}
				}
				return applyInlineBudget(ctx, r, strings.Join(results, "\n\n"), budgetOpts{
					maxBytes:     budget,
					headTail:     true,
					headRatio:    0.25,
					spill:        a.Spill,
					spillTag:     "run_checks",
					recoveryHint: "pass maxChars or spill:true",
				}), nil
			},
		},
		{
			Name:        "manage_job",
			Description: "Start, inspect, stop, or list background shell jobs in the workspace.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"action":  map[string]any{"type": "string", "enum": []string{"start", "status", "stop", "list"}},
					"command": map[string]any{"type": "string"},
					"id":      map[string]any{"type": "string"},
				},
				"required": []string{"action"},
			},
			Shell:       true,
			Destructive: true,
			Run: func(ctx context.Context, raw json.RawMessage) (string, error) {
				a, err := decodeArgs[struct {
					Action  string `json:"action"`
					Command string `json:"command"`
					ID      string `json:"id"`
				}](raw)
				if err != nil {
					return "", err
				}
				ws, err := r.workspaceOf(ctx)
				if err != nil {
					return "", err
				}
				switch a.Action {
				case "start":
					if strings.TrimSpace(a.Command) == "" {
						return "", errors.New("command is required for action=start")
					}
					job, err := r.startJob(ctx, a.Command)
					if err != nil {
						return "", err
					}
					return fmt.Sprintf("Started %s [%s] (pid %d): %s", job.ID, job.Workspace, job.PID, job.Command), nil
				case "status":
					if strings.TrimSpace(a.ID) == "" {
						return "", errors.New("id is required for action=status")
					}
					r.jobsMu.Lock()
					j, ok := r.jobs[a.ID]
					r.jobsMu.Unlock()
					if !ok || j.Workspace != ws.Name {
						return "", fmt.Errorf("unknown job %q in workspace %q", a.ID, ws.Name)
					}
					st, started, code, tail := j.Info()
					extra := ""
					if code != nil {
						extra = fmt.Sprintf(" (exit %d)", *code)
					}
					if tail == "" {
						tail = "(no output yet)"
					}
					return fmt.Sprintf("%s [%s]: %s%s\nCommand: %s\nStarted: %s\n\n%s", j.ID, j.Workspace, st, extra, j.Command, started, tail), nil
				case "stop":
					if strings.TrimSpace(a.ID) == "" {
						return "", errors.New("id is required for action=stop")
					}
					if !r.StopJobInWorkspace(a.ID, ws.Name) {
						return "", fmt.Errorf("unknown job %q in workspace %q", a.ID, ws.Name)
					}
					return "Stopped " + a.ID, nil
				case "list":
					list := r.ListJobsForWorkspace(ws.Name)
					if len(list) == 0 {
						return "No jobs.", nil
					}
					lines := make([]string, len(list))
					for i, j := range list {
						lines[i] = fmt.Sprintf("%s [%s]: %s — %s", j.ID, j.Workspace, j.Status, j.Command)
					}
					return strings.Join(lines, "\n"), nil
				default:
					return "", fmt.Errorf("unknown action %q (expected start, status, stop, or list)", a.Action)
				}
			},
		},
		{
			Name:        "probe_tools",
			Description: "Inspect OS/arch, shell policy, and dev tool versions on PATH.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"names": map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
				},
			},
			ReadOnly: true,
			Run: func(ctx context.Context, raw json.RawMessage) (string, error) {
				a, err := decodeArgs[struct {
					Names []string `json:"names"`
				}](raw)
				if err != nil {
					return "", err
				}
				ws, err := r.workspaceOf(ctx)
				if err != nil {
					return "", err
				}
				snap := r.cfg.Snapshot()
				targets := defaultProbeBinaries
				if len(a.Names) > 0 {
					allowedMap := make(map[string]bool)
					for _, n := range defaultProbeBinaries {
						allowedMap[n] = true
					}
					for _, n := range snap.AllowedCommands {
						allowedMap[n] = true
					}
					targets = nil
					for _, n := range a.Names {
						if allowedMap[n] {
							targets = append(targets, n)
						}
					}
				}
				type toolReport struct {
					Name    string `json:"name"`
					Found   bool   `json:"found"`
					Path    string `json:"path,omitempty"`
					Version string `json:"version,omitempty"`
				}
				reports := make([]toolReport, len(targets))
				var wg sync.WaitGroup
				sem := make(chan struct{}, 8)
				for i, name := range targets {
					wg.Add(1)
					go func(idx int, bin string) {
						defer wg.Done()
						sem <- struct{}{}
						defer func() { <-sem }()
						p, err := exec.LookPath(bin)
						if err != nil {
							reports[idx] = toolReport{Name: bin, Found: false}
							return
						}
						ver := probeVersion(ctx, p, bin)
						reports[idx] = toolReport{Name: bin, Found: true, Path: p, Version: ver}
					}(i, name)
				}
				wg.Wait()
				out, _ := json.MarshalIndent(map[string]any{
					"os":              runtime.GOOS,
					"arch":            runtime.GOARCH,
					"workspace":       ws.Name,
					"projectRoot":     ws.Path,
					"shellEnabled":    snap.ShellEnabled,
					"allowRawShell":   snap.AllowRawShell,
					"allowedCommands": snap.AllowedCommands,
					"tools":           reports,
				}, "", "  ")
				return string(out), nil
			},
		},
	}
}

func probeVersion(ctx context.Context, binPath, name string) string {
	args := []string{"--version"}
	if name == "go" {
		args = []string{"version"}
	}
	cctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	cmd := exec.CommandContext(cctx, binPath, args...)
	var buf bytes.Buffer
	cmd.Stdout = &buf
	cmd.Stderr = &buf
	if err := cmd.Run(); err != nil {
		return ""
	}
	line := strings.TrimSpace(buf.String())
	if nl := strings.IndexByte(line, '\n'); nl >= 0 {
		line = line[:nl]
	}
	return truncateRunes(line, 100)
}
