package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

func (r *Registry) worktreeTools() []ToolDef {
	return []ToolDef{
		{
			Name:        "git_worktree",
			Description: "Git worktree list, create, remove.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"action":       map[string]any{"type": "string", "enum": []string{"list", "create", "remove"}},
					"path":         map[string]any{"type": "string"},
					"branch":       map[string]any{"type": "string"},
					"base":         map[string]any{"type": "string"},
					"symlink_dirs": map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
					"force":        map[string]any{"type": "boolean"},
				},
				"required": []string{"action"},
			},
			Write:       true,
			Destructive: true,
			Run:         r.runGitWorktree,
		},
	}
}

func (r *Registry) runGitWorktree(ctx context.Context, raw json.RawMessage) (string, error) {
	ws, err := r.workspaceOf(ctx)
	if err != nil {
		return "", err
	}
	a, err := decodeArgs[struct {
		Action      string   `json:"action"`
		Path        string   `json:"path"`
		Branch      string   `json:"branch"`
		Base        string   `json:"base"`
		SymlinkDirs []string `json:"symlink_dirs"`
		Force       bool     `json:"force"`
	}](raw)
	if err != nil {
		return "", err
	}

	switch strings.ToLower(strings.TrimSpace(a.Action)) {
	case "list":
		_, out, err := r.runGit(ctx, []string{"worktree", "list", "--porcelain"}, 15*time.Second)
		if err != nil {
			return "", err
		}
		if out == "" {
			return "(no worktrees)", nil
		}
		return out, nil

	case "create":
		wtPath := strings.TrimSpace(a.Path)
		if wtPath == "" {
			return "", fmt.Errorf("path is required for create")
		}
		branch := strings.TrimSpace(a.Branch)
		if branch == "" {
			return "", fmt.Errorf("branch is required for create")
		}
		if err := validateGHRef("branch", branch); err != nil {
			return "", err
		}
		base := strings.TrimSpace(a.Base)
		if base == "" {
			base = "HEAD"
		}
		if err := validateGHRef("base", base); err != nil {
			return "", err
		}
		if !filepath.IsAbs(wtPath) {
			wtPath = filepath.Join(ws.Path, wtPath)
		}
		wtPath = filepath.Clean(wtPath)
		code, out, err := r.runGit(ctx, []string{"worktree", "add", "-b", branch, wtPath, base}, 30*time.Second)
		if err != nil {
			return "", err
		}
		if code != 0 {
			return "", fmt.Errorf("git worktree add failed (exit %d): %s", code, out)
		}
		var linked []string
		for _, rel := range a.SymlinkDirs {
			rel = strings.TrimSpace(rel)
			if rel == "" || filepath.IsAbs(rel) || strings.Contains(rel, "..") {
				continue
			}
			src := filepath.Join(ws.Path, rel)
			dst := filepath.Join(wtPath, rel)
			if _, err := os.Stat(src); err != nil {
				continue
			}
			if _, err := os.Lstat(dst); err == nil {
				continue
			}
			if err := os.Symlink(src, dst); err == nil {
				linked = append(linked, rel)
			}
		}
		res, _ := json.MarshalIndent(map[string]any{
			"action":   "create",
			"path":     wtPath,
			"branch":   branch,
			"base":     base,
			"symlinks": linked,
		}, "", "  ")
		return string(res), nil

	case "remove":
		wtPath := strings.TrimSpace(a.Path)
		if wtPath == "" {
			return "", fmt.Errorf("path is required for remove")
		}
		if !filepath.IsAbs(wtPath) {
			wtPath = filepath.Join(ws.Path, wtPath)
		}
		wtPath = filepath.Clean(wtPath)
		removedLinks := unlinkTopLevelSymlinks(wtPath, a.SymlinkDirs)
		args := []string{"worktree", "remove"}
		if a.Force {
			args = append(args, "--force")
		}
		args = append(args, wtPath)
		code, out, err := r.runGit(ctx, args, 30*time.Second)
		if err != nil {
			return "", err
		}
		if code != 0 {
			return "", fmt.Errorf("git worktree remove failed (exit %d): %s", code, out)
		}
		res, _ := json.MarshalIndent(map[string]any{
			"action":           "remove",
			"path":             wtPath,
			"removed_symlinks": removedLinks,
		}, "", "  ")
		return string(res), nil

	default:
		return "", fmt.Errorf("unknown action %q (expected list, create, or remove)", a.Action)
	}
}

// unlinkTopLevelSymlinks removes only symlinks (never real files/dirs) so git worktree remove
// succeeds cleanly when node_modules or similar caches were symlinked into the worktree.
func unlinkTopLevelSymlinks(wtPath string, targets []string) []string {
	if len(targets) == 0 {
		targets = []string{"node_modules"}
	}
	var removed []string
	for _, rel := range targets {
		rel = strings.TrimSpace(rel)
		if rel == "" || filepath.IsAbs(rel) || strings.Contains(rel, "..") {
			continue
		}
		p := filepath.Join(wtPath, rel)
		info, err := os.Lstat(p)
		if err != nil {
			continue
		}
		if info.Mode()&os.ModeSymlink != 0 {
			if err := os.Remove(p); err == nil {
				removed = append(removed, rel)
			}
		}
	}
	return removed
}
