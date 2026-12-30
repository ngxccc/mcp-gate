package tools

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os/exec"
	"strings"
	"time"
)

func (r *Registry) gateBoardTools() []ToolDef {
	return []ToolDef{
		{
			Name:        "gate_board",
			Description: "Run gate-board CLI (tasks, cov, audit).",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"args":  map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
					"agent": map[string]any{"type": "string"},
					"raw":   map[string]any{"type": "boolean"},
				},
				"required": []string{"args"},
			},
			Write: false,
			Run:   r.runGateBoard,
		},
	}
}

func buildGateBoardArgs(repoPath, agent string, raw bool, subArgs []string) ([]string, error) {
	if len(subArgs) == 0 {
		return nil, fmt.Errorf("args must not be empty")
	}
	for _, a := range subArgs {
		if strings.ContainsRune(a, 0) {
			return nil, fmt.Errorf("args must not contain NUL bytes")
		}
	}
	out := []string{"--repo", repoPath}
	if a := strings.TrimSpace(agent); a != "" {
		out = append(out, "--agent", a)
	}
	if !raw {
		out = append(out, "--json")
	}
	out = append(out, subArgs...)
	return out, nil
}

func (r *Registry) runGateBoard(ctx context.Context, raw json.RawMessage) (string, error) {
	ws, err := r.workspaceOf(ctx)
	if err != nil {
		return "", err
	}
	a, err := decodeArgs[struct {
		Args  []string `json:"args"`
		Agent string   `json:"agent"`
		Raw   bool     `json:"raw"`
	}](raw)
	if err != nil {
		return "", err
	}
	argv, err := buildGateBoardArgs(ws.Path, a.Agent, a.Raw, a.Args)
	if err != nil {
		return "", err
	}
	bin, err := exec.LookPath("gate-board")
	if err != nil {
		return "", fmt.Errorf("gate-board binary not found on PATH: %w", err)
	}

	cctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	cmd := exec.CommandContext(cctx, bin, argv...)
	cmd.Dir = ws.Path
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	runErr := cmd.Run()
	out := strings.TrimSpace(stdout.String())
	errOut := strings.TrimSpace(stderr.String())
	if runErr != nil {
		if errOut != "" {
			return "", fmt.Errorf("gate-board failed: %w: %s", runErr, errOut)
		}
		if out != "" {
			return "", fmt.Errorf("gate-board failed: %w: %s", runErr, out)
		}
		return "", fmt.Errorf("gate-board failed: %w", runErr)
	}
	if out == "" {
		return errOut, nil
	}
	return out, nil
}
