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
	"strconv"
	"strings"
	"time"
)

// ghExecFunc allows deterministic unit testing of gh_pr without hitting GitHub.
var ghExecFunc = execGHCommand

func execGHCommand(ctx context.Context, dir string, env []string, args []string, stdin string) (int, string, error) {
	if _, err := exec.LookPath("gh"); err != nil {
		return -1, "", errors.New("gh CLI not found on PATH")
	}
	cmd := exec.CommandContext(ctx, "gh", args...)
	cmd.Dir = dir
	cmd.Env = env
	if stdin != "" {
		cmd.Stdin = strings.NewReader(stdin)
	}
	var buf bytes.Buffer
	cmd.Stdout = &buf
	cmd.Stderr = &buf
	err := cmd.Run()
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

func (r *Registry) runGH(ctx context.Context, args []string, stdin string, timeout time.Duration) (int, string, error) {
	ws, err := r.workspaceOf(ctx)
	if err != nil {
		return -1, "", err
	}
	snap := r.cfg.Snapshot()
	env := append(os.Environ(), "GH_PROMPT_DISABLED=1", "NO_COLOR=1")
	if !snap.SkipJail {
		env = append(env, "GIT_CEILING_DIRECTORIES="+filepath.Dir(ws.Path))
	}
	cctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	return ghExecFunc(cctx, ws.Path, env, args, stdin)
}

func validateGHRef(name, val string) error {
	if strings.HasPrefix(val, "-") {
		return fmt.Errorf("invalid %s %q: must not start with '-'", name, val)
	}
	return nil
}

func (r *Registry) ghTools() []ToolDef {
	return []ToolDef{
		{
			Name:        "gh_pr",
			Description: "Create, edit, merge, or view GitHub PRs via gh (passes body over stdin --body-file - so newlines/Markdown never break).",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"action":       map[string]any{"type": "string", "enum": []string{"create", "edit", "merge", "view"}},
					"number":       map[string]any{"type": "integer"},
					"title":        map[string]any{"type": "string"},
					"body":         map[string]any{"type": "string"},
					"base":         map[string]any{"type": "string"},
					"head":         map[string]any{"type": "string"},
					"draft":        map[string]any{"type": "boolean"},
					"method":       map[string]any{"type": "string", "enum": []string{"rebase", "squash", "merge"}},
					"deleteBranch": map[string]any{"type": "boolean"},
					"push":         map[string]any{"type": "boolean"},
				},
				"required": []string{"action"},
			},
			Write:     true,
			OpenWorld: true,
			Run:       r.runGHPR,
		},
	}
}

func (r *Registry) runGHPR(ctx context.Context, raw json.RawMessage) (string, error) {
	a, err := decodeArgs[struct {
		Action       string  `json:"action"`
		Number       int     `json:"number"`
		Title        string  `json:"title"`
		Body         *string `json:"body"`
		Base         string  `json:"base"`
		Head         string  `json:"head"`
		Draft        bool    `json:"draft"`
		Method       string  `json:"method"`
		DeleteBranch bool    `json:"deleteBranch"`
		Push         bool    `json:"push"`
	}](raw)
	if err != nil {
		return "", err
	}
	if a.Number < 0 {
		return "", fmt.Errorf("invalid PR number: %d", a.Number)
	}
	if err := validateGHRef("base", a.Base); err != nil {
		return "", err
	}
	if err := validateGHRef("head", a.Head); err != nil {
		return "", err
	}

	switch a.Action {
	case "create":
		title := strings.TrimSpace(a.Title)
		if title == "" {
			return "", errors.New("title is required for action=create")
		}
		if a.Push {
			code, out, err := r.runGit(ctx, []string{"push", "-u", "origin", "HEAD"}, 60*time.Second)
			if err != nil {
				return "", fmt.Errorf("git push failed: %w", err)
			}
			if code != 0 {
				return "", fmt.Errorf("git push failed (exit %d): %s", code, out)
			}
		}
		args := []string{"pr", "create", "--title", title}
		stdin := ""
		if a.Body != nil {
			args = append(args, "--body-file", "-")
			stdin = *a.Body
		} else {
			args = append(args, "--body", "")
		}
		if a.Base != "" {
			args = append(args, "--base", a.Base)
		}
		if a.Head != "" {
			args = append(args, "--head", a.Head)
		}
		if a.Draft {
			args = append(args, "--draft")
		}
		code, out, err := r.runGH(ctx, args, stdin, 60*time.Second)
		if err != nil {
			return "", err
		}
		if code != 0 {
			return "", fmt.Errorf("gh pr create failed (exit %d): %s", code, out)
		}
		return out, nil

	case "edit":
		title := strings.TrimSpace(a.Title)
		if title == "" && a.Body == nil && a.Base == "" {
			return "", errors.New("edit requires at least one of title, body, or base")
		}
		args := []string{"pr", "edit"}
		if a.Number > 0 {
			args = append(args, strconv.Itoa(a.Number))
		}
		if title != "" {
			args = append(args, "--title", title)
		}
		stdin := ""
		if a.Body != nil {
			args = append(args, "--body-file", "-")
			stdin = *a.Body
		}
		if a.Base != "" {
			args = append(args, "--base", a.Base)
		}
		code, out, err := r.runGH(ctx, args, stdin, 60*time.Second)
		if err != nil {
			return "", err
		}
		if code != 0 {
			return "", fmt.Errorf("gh pr edit failed (exit %d): %s", code, out)
		}
		if out == "" {
			return "OK", nil
		}
		return out, nil

	case "merge":
		var methodFlag string
		switch a.Method {
		case "rebase":
			methodFlag = "--rebase"
		case "squash":
			methodFlag = "--squash"
		case "merge":
			methodFlag = "--merge"
		default:
			return "", errors.New("method is required for action=merge (rebase, squash, or merge)")
		}
		args := []string{"pr", "merge"}
		if a.Number > 0 {
			args = append(args, strconv.Itoa(a.Number))
		}
		args = append(args, methodFlag)
		if a.DeleteBranch {
			args = append(args, "--delete-branch")
		}
		code, out, err := r.runGH(ctx, args, "", 60*time.Second)
		if err != nil {
			return "", err
		}
		if code != 0 {
			return "", fmt.Errorf("gh pr merge failed (exit %d): %s", code, out)
		}
		if out == "" {
			return "OK", nil
		}
		return out, nil

	case "view":
		args := []string{"pr", "view"}
		if a.Number > 0 {
			args = append(args, strconv.Itoa(a.Number))
		}
		code, out, err := r.runGH(ctx, args, "", 30*time.Second)
		if err != nil {
			return "", err
		}
		if code != 0 {
			return "", fmt.Errorf("gh pr view failed (exit %d): %s", code, out)
		}
		return applyInlineBudget(ctx, r, out, budgetOpts{
			maxBytes:     DefaultInlineBytes,
			spillTag:     "gh_pr",
			recoveryHint: "pass a specific PR number or view on GitHub",
		}), nil

	default:
		return "", fmt.Errorf("unknown action %q (expected create, edit, merge, or view)", a.Action)
	}
}
