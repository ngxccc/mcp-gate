package snapshot

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
)

const (
	DefaultMaxBytes = 1800
	MinMaxBytes     = 256
	MaxMaxBytes     = 8192
	DefaultTimeout  = 250 * time.Millisecond
	FormatText      = "text"
	FormatAgyHook   = "agy-hook"
)

// Options controls project snapshot generation.
type Options struct {
	ProjectDir string
	MaxBytes   int
	Timeout    time.Duration
}

// AgyHookEnvelope matches Antigravity's SessionStart hook response contract.
type AgyHookEnvelope struct {
	InjectSteps []AgyInjectStep `json:"injectSteps,omitempty"`
}

type AgyInjectStep struct {
	SystemMessage AgySystemMessage `json:"systemMessage"`
}

type AgySystemMessage struct {
	SystemMessage string `json:"systemMessage"`
}

var skipSnapshotDirs = map[string]bool{
	"node_modules": true,
	".git":         true,
	".next":        true,
	".nuxt":        true,
	"dist":         true,
	"build":        true,
	"target":       true,
	"vendor":       true,
	"__pycache__":  true,
	".venv":        true,
	"venv":         true,
	"coverage":     true,
}

var makefileTargetRe = regexp.MustCompile(`^([A-Za-z0-9][A-Za-z0-9_.-]*)\s*:(?:[^=]|$)`)

// Build generates a compact Markdown snapshot of ProjectDir bounded by Timeout and MaxBytes.
func Build(ctx context.Context, opts Options) (string, error) {
	dir := strings.TrimSpace(opts.ProjectDir)
	if dir == "" {
		var err error
		dir, err = os.Getwd()
		if err != nil {
			return "", fmt.Errorf("getwd: %w", err)
		}
	}
	absDir, err := filepath.Abs(dir)
	if err != nil {
		return "", fmt.Errorf("abs path: %w", err)
	}
	info, err := os.Stat(absDir)
	if err != nil || !info.IsDir() {
		return "", fmt.Errorf("project directory not found: %s", absDir)
	}

	maxBytes := opts.MaxBytes
	if maxBytes <= 0 {
		maxBytes = DefaultMaxBytes
	}
	if maxBytes < MinMaxBytes {
		maxBytes = MinMaxBytes
	}
	if maxBytes > MaxMaxBytes {
		maxBytes = MaxMaxBytes
	}

	timeout := opts.Timeout
	if timeout <= 0 {
		timeout = DefaultTimeout
	}
	tctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	name := filepath.Base(absDir)
	stacks := detectStacks(absDir)
	topDirs := listTopDirs(absDir, 12)
	scripts := detectScripts(absDir, 8)
	gitLine := detectGitSummary(tctx, absDir)
	boardLine := detectGateBoard(tctx, absDir)

	var b strings.Builder
	fmt.Fprintf(&b, "# Project Snapshot: %s\n", name)
	if len(stacks) > 0 {
		fmt.Fprintf(&b, "- Stack: %s\n", strings.Join(stacks, ", "))
	}
	if gitLine != "" {
		fmt.Fprintf(&b, "- Git: %s\n", gitLine)
	}
	if boardLine != "" {
		fmt.Fprintf(&b, "- GateBoard: %s\n", boardLine)
	}
	if len(topDirs) > 0 {
		fmt.Fprintf(&b, "- Dirs: %s\n", strings.Join(topDirs, ", "))
	}
	if len(scripts) > 0 {
		fmt.Fprintf(&b, "- Scripts: %s\n", strings.Join(scripts, ", "))
	}

	out := strings.TrimSpace(b.String())
	if len(out) > maxBytes {
		const truncSuffix = "\n...(truncated)"
		out = truncateUTF8(out, maxBytes-len(truncSuffix)) + truncSuffix
	}
	return out, nil
}

// Format renders a snapshot in either plain Markdown ("text") or Antigravity
// SessionStart hook JSON ("agy-hook"). In agy-hook mode, empty input fails open
// to "{}".
func Format(format, text string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(format)) {
	case "", FormatText:
		return text, nil
	case FormatAgyHook:
		if strings.TrimSpace(text) == "" {
			return "{}", nil
		}
		env := AgyHookEnvelope{
			InjectSteps: []AgyInjectStep{
				{
					SystemMessage: AgySystemMessage{
						SystemMessage: text,
					},
				},
			},
		}
		raw, err := json.Marshal(env)
		if err != nil {
			return "{}", nil
		}
		return string(raw), nil
	default:
		return "", fmt.Errorf("unknown snapshot format %q (expected text or agy-hook)", format)
	}
}

func detectGateBoard(ctx context.Context, root string) string {
	dbPath := filepath.Join(root, ".gate-board", "board.db")
	if _, err := os.Stat(dbPath); err != nil {
		return ""
	}
	const fallback = "active (.gate-board/board.db) — use gate_board tool for tasks, audits, and findings"
	bin, err := exec.LookPath("gate-board")
	if err != nil {
		return fallback
	}
	cmd := exec.CommandContext(ctx, bin, "--repo", root, "--json", "status")
	out, err := cmd.Output()
	if err != nil {
		return fallback
	}
	var st struct {
		Findings      map[string]int `json:"findings"`
		StaleFindings int            `json:"stale_findings"`
	}
	if err := json.Unmarshal(bytes.TrimSpace(out), &st); err != nil {
		return fallback
	}
	var parts []string
	for _, k := range []string{"needs_human", "rebuttal", "in_review", "open", "draft"} {
		if n := st.Findings[k]; n > 0 {
			parts = append(parts, fmt.Sprintf("%s=%d", k, n))
		}
	}
	if st.StaleFindings > 0 {
		parts = append(parts, fmt.Sprintf("stale=%d", st.StaleFindings))
	}
	if len(parts) == 0 {
		return fallback
	}
	return fmt.Sprintf("active (.gate-board/board.db: %s) — use gate_board tool for tasks, audits, and findings", strings.Join(parts, " "))
}

func detectStacks(root string) []string {
	var stacks []string
	exists := func(rel string) bool {
		_, err := os.Stat(filepath.Join(root, rel))
		return err == nil
	}
	if exists("go.mod") {
		stacks = append(stacks, "Go")
	}
	if exists("Cargo.toml") {
		stacks = append(stacks, "Rust")
	}
	if exists("package.json") {
		pm := "npm"
		switch {
		case exists("bun.lock") || exists("bun.lockb"):
			pm = "bun"
		case exists("pnpm-lock.yaml"):
			pm = "pnpm"
		case exists("yarn.lock"):
			pm = "yarn"
		}
		lang := "JS"
		if exists("tsconfig.json") {
			lang = "TS"
		}
		stacks = append(stacks, fmt.Sprintf("%s (%s)", lang, pm))
	}
	if exists("pyproject.toml") || exists("requirements.txt") {
		stacks = append(stacks, "Python")
	}
	if exists("Makefile") {
		stacks = append(stacks, "Make")
	}
	if exists("docker-compose.yml") || exists("docker-compose.yaml") || exists("compose.yml") || exists("compose.yaml") {
		stacks = append(stacks, "Docker Compose")
	} else if exists("Dockerfile") {
		stacks = append(stacks, "Docker")
	}
	return stacks
}

func listTopDirs(root string, limit int) []string {
	entries, err := os.ReadDir(root)
	if err != nil {
		return nil
	}
	var dirs []string
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		name := e.Name()
		if strings.HasPrefix(name, ".") || skipSnapshotDirs[name] {
			continue
		}
		dirs = append(dirs, name+"/")
		if len(dirs) >= limit {
			break
		}
	}
	return dirs
}

func detectScripts(root string, limit int) []string {
	var out []string
	seen := map[string]bool{}
	add := func(s string) {
		if s == "" || seen[s] || len(out) >= limit {
			return
		}
		seen[s] = true
		out = append(out, s)
	}

	if raw, err := os.ReadFile(filepath.Join(root, "package.json")); err == nil && len(raw) < 256*1024 {
		var pkg struct {
			Scripts map[string]string `json:"scripts"`
		}
		if json.Unmarshal(raw, &pkg) == nil && len(pkg.Scripts) > 0 {
			keys := make([]string, 0, len(pkg.Scripts))
			for k := range pkg.Scripts {
				keys = append(keys, k)
			}
			sort.Strings(keys)
			for _, k := range keys {
				add(k)
			}
		}
	}

	if raw, err := os.ReadFile(filepath.Join(root, "Makefile")); err == nil && len(raw) < 128*1024 {
		for _, line := range strings.Split(string(raw), "\n") {
			if m := makefileTargetRe.FindStringSubmatch(line); m != nil {
				t := m[1]
				if strings.HasPrefix(t, ".") {
					continue
				}
				add("make " + t)
			}
		}
	}
	return out
}

func detectGitSummary(ctx context.Context, root string) string {
	if _, err := os.Stat(filepath.Join(root, ".git")); err != nil {
		return ""
	}
	gitPath, err := exec.LookPath("git")
	if err != nil {
		return ""
	}
	branch := runQuickGit(ctx, gitPath, root, "rev-parse", "--abbrev-ref", "HEAD")
	if branch == "" {
		return ""
	}
	var parts []string
	parts = append(parts, "branch "+branch)

	statusOut := runQuickGit(ctx, gitPath, root, "status", "--porcelain=v1", "-uno")
	if statusOut == "" {
		parts = append(parts, "clean")
	} else {
		n := len(strings.Split(statusOut, "\n"))
		parts = append(parts, fmt.Sprintf("%d modified", n))
	}

	if head := runQuickGit(ctx, gitPath, root, "log", "-1", "--format=%h %s"); head != "" {
		if len(head) > 72 {
			head = head[:72] + "…"
		}
		parts = append(parts, "HEAD "+head)
	}
	return strings.Join(parts, " | ")
}

func runQuickGit(ctx context.Context, gitPath, dir string, args ...string) string {
	if ctx.Err() != nil {
		return ""
	}
	cmd := exec.CommandContext(ctx, gitPath, args...)
	cmd.Dir = dir
	var out bytes.Buffer
	cmd.Stdout = &out
	if err := cmd.Run(); err != nil {
		return ""
	}
	return strings.TrimSpace(out.String())
}

func truncateUTF8(s string, maxBytes int) string {
	if maxBytes <= 0 || len(s) <= maxBytes {
		return s
	}
	i := maxBytes
	for i > 0 && (s[i]&0xC0) == 0x80 {
		i--
	}
	return s[:i]
}
