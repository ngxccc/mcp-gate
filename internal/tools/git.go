package tools

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"mcp-gate/internal/security"
)

func (r *Registry) runGit(ctx context.Context, gitArgs []string, timeout time.Duration) (int, string, error) {
	return r.runGitWithInput(ctx, gitArgs, "", timeout)
}

func (r *Registry) runGitWithInput(ctx context.Context, gitArgs []string, stdin string, timeout time.Duration) (int, string, error) {
	if _, err := exec.LookPath("git"); err != nil {
		return -1, "git not found on PATH", nil
	}
	ws, err := r.workspaceOf(ctx)
	if err != nil {
		return -1, "", err
	}
	snap := r.cfg.Snapshot()
	safeArgs := append([]string{
		"--no-pager",
		"-c", "core.pager=cat",
		"-c", "core.fsmonitor=false",
		"-c", "diff.external=",
	}, gitArgs...)

	cctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cmd := exec.CommandContext(cctx, "git", safeArgs...)
	cmd.Dir = ws.Path
	if stdin != "" {
		cmd.Stdin = strings.NewReader(stdin)
	}
	if !snap.SkipJail {
		ceiling := filepath.Dir(ws.Path)
		cmd.Env = append(os.Environ(), "GIT_CEILING_DIRECTORIES="+ceiling)
	}
	var buf bytes.Buffer
	cmd.Stdout = &buf
	cmd.Stderr = &buf
	err = cmd.Run()
	out := strings.TrimSpace(buf.String())
	if err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			return exitErr.ExitCode(), out, nil
		}
		return -1, out, err
	}
	return 0, out, nil
}

func (r *Registry) gitTools() []ToolDef {
	return []ToolDef{
		{
			Name:        "git_status",
			Description: "Read-only git status --short --branch.",
			InputSchema: map[string]any{"type": "object", "properties": map[string]any{}},
			ReadOnly:    true,
			Run: func(ctx context.Context, _ json.RawMessage) (string, error) {
				_, out, err := r.runGit(ctx, []string{"status", "--short", "--branch"}, 30*time.Second)
				if err != nil {
					return "", err
				}
				if out == "" {
					return "(clean)", nil
				}
				return truncateBytesCtx(ctx, out, 16000), nil
			},
		},
		{
			Name:        "git_diff",
			Description: "Read-only git diff (optional path or staged).",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"path":   map[string]any{"type": "string"},
					"staged": map[string]any{"type": "boolean"},
				},
			},
			ReadOnly: true,
			Run: func(ctx context.Context, raw json.RawMessage) (string, error) {
				a, err := decodeArgs[struct {
					Path   string `json:"path"`
					Staged bool   `json:"staged"`
				}](raw)
				if err != nil {
					return "", err
				}
				args := []string{"diff", "--no-ext-diff", "--no-textconv"}
				if a.Staged {
					args = append(args, "--cached")
				}
				if a.Path != "" {
					abs, rel, err := r.resolve(ctx, a.Path)
					if err != nil {
						return "", err
					}
					if strings.HasPrefix(rel, ":") {
						return "", fmt.Errorf("invalid pathspec: %s", a.Path)
					}
					_ = abs
					args = append(args, "--", rel)
				}
				_, out, err := r.runGit(ctx, args, 30*time.Second)
				if err != nil {
					return "", err
				}
				if out == "" {
					return "(no diff)", nil
				}
				return truncateBytesCtx(ctx, out, 24000), nil
			},
		},
	}
}

var readOnlyGitSubcommands = map[string]bool{
	"status": true, "diff": true, "log": true, "show": true,
	"branch": true, "tag": true, "rev-parse": true, "ls-files": true,
	"blame": true, "shortlog": true, "describe": true,
}

func (r *Registry) runReadOnlyGitQuery(ctx context.Context, query string) (string, error) {
	argv, err := security.ParseArgv(query)
	if err != nil {
		return "", err
	}
	if len(argv) == 0 {
		return "", errors.New("empty git query")
	}
	if argv[0] == "git" {
		argv = argv[1:]
	}
	if len(argv) == 0 || !readOnlyGitSubcommands[argv[0]] {
		return "", fmt.Errorf("git query %q is not in read-only allowlist", query)
	}
	for _, a := range argv {
		if a == "-c" || strings.HasPrefix(a, "-c") || strings.HasPrefix(a, "--exec-path") || strings.HasPrefix(a, "--git-dir") || strings.HasPrefix(a, "--work-tree") || a == "--output" || strings.HasPrefix(a, "--output=") {
			return "", fmt.Errorf("git flag %q is blocked in read-only git query", a)
		}
	}
	_, out, err := r.runGit(ctx, argv, 20*time.Second)
	if err != nil {
		return "", err
	}
	if out == "" {
		return "(no output)", nil
	}
	return out, nil
}
