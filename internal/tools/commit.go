package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

const (
	commitSummaryMaxChars = 72
	commitMaxDetailItems  = 6
)

var validCommitTypes = map[string]bool{
	"feat":     true,
	"fix":      true,
	"refactor": true,
	"perf":     true,
	"docs":     true,
	"test":     true,
	"build":    true,
	"ci":       true,
	"chore":    true,
	"style":    true,
	"revert":   true,
	"deps":     true,
	"security": true,
	"config":   true,
	"ux":       true,
	"release":  true,
	"hotfix":   true,
	"infra":    true,
	"init":     true,
	"merge":    true,
	"hack":     true,
	"wip":      true,
}

var (
	commitScopeRe   = regexp.MustCompile(`^[a-z0-9][a-z0-9._/-]*$`)
	hunkHeaderRe    = regexp.MustCompile(`^@@ -(\d+)(?:,(\d+))? \+(\d+)(?:,(\d+))? @@`)
	commitFillerWds = []string{"comprehensive", "various", "several", "improved", "enhanced", "better"}
	commitMetaPh    = []string{"this commit", "this change", "updated code", "modified files"}
)

type commitNumstat struct {
	Path      string `json:"path"`
	Additions int    `json:"additions"`
	Deletions int    `json:"deletions"`
	Binary    bool   `json:"binary,omitempty"`
}

type parsedHunk struct {
	Index    int    `json:"index"`
	Header   string `json:"header"`
	OldStart int    `json:"oldStart"`
	OldLines int    `json:"oldLines"`
	NewStart int    `json:"newStart"`
	NewLines int    `json:"newLines"`
	Content  string `json:"content"`
}

type parsedFileDiff struct {
	Path     string       `json:"path"`
	Header   string       `json:"-"`
	IsBinary bool         `json:"isBinary,omitempty"`
	Hunks    []parsedHunk `json:"hunks"`
}

type hunkSelector struct {
	Path    string `json:"path"`
	Indices []int  `json:"indices"`
}

func (r *Registry) commitTools() []ToolDef {
	return []ToolDef{
		{
			Name:        "git_commit_context",
			Description: "Inspect branch, status, numstat, recent commits, and numbered diff hunks in one call.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"recentCount":  map[string]any{"type": "integer"},
					"includeHunks": map[string]any{"type": "boolean"},
					"stagedOnly":   map[string]any{"type": "boolean"},
					"maxDiffBytes": map[string]any{"type": "integer"},
				},
			},
			ReadOnly: true,
			Run:      r.handleGitCommitContext,
		},
		{
			Name:        "git_commit",
			Description: "Create a Conventional Commit with selective file/hunk staging, stageAll, or dryRun (never pushes).",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"type":     map[string]any{"type": "string", "description": "feat|fix|refactor|perf|docs|test|build|ci|chore|style|revert|deps|security|config"},
					"scope":    map[string]any{"type": "string"},
					"breaking": map[string]any{"type": "boolean"},
					"summary":  map[string]any{"type": "string"},
					"details":  map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
					"footers":  map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
					"files":    map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
					"hunks": map[string]any{
						"type": "array",
						"items": map[string]any{
							"type": "object",
							"properties": map[string]any{
								"path":    map[string]any{"type": "string"},
								"indices": map[string]any{"type": "array", "items": map[string]any{"type": "integer"}},
							},
							"required": []string{"path", "indices"},
						},
					},
					"stageAll": map[string]any{"type": "boolean"},
					"dryRun":   map[string]any{"type": "boolean"},
				},
				"required": []string{"type", "summary"},
			},
			Write: true,
			Run:   r.handleGitCommit,
		},
		{
			Name:        "git_split_commit",
			Description: "Create multiple atomic Conventional Commits in dependency order with file/hunk selection and dryRun.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"commits": map[string]any{
						"type": "array",
						"items": map[string]any{
							"type": "object",
							"properties": map[string]any{
								"type":         map[string]any{"type": "string"},
								"scope":        map[string]any{"type": "string"},
								"breaking":     map[string]any{"type": "boolean"},
								"summary":      map[string]any{"type": "string"},
								"details":      map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
								"footers":      map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
								"files":        map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
								"dependencies": map[string]any{"type": "array", "items": map[string]any{"type": "integer"}},
								"hunks": map[string]any{
									"type": "array",
									"items": map[string]any{
										"type": "object",
										"properties": map[string]any{
											"path":    map[string]any{"type": "string"},
											"indices": map[string]any{"type": "array", "items": map[string]any{"type": "integer"}},
										},
										"required": []string{"path", "indices"},
									},
								},
							},
							"required": []string{"type", "summary"},
						},
					},
					"dryRun": map[string]any{"type": "boolean"},
				},
				"required": []string{"commits"},
			},
			Write: true,
			Run:   r.handleGitSplitCommit,
		},
	}
}

func (r *Registry) handleGitCommitContext(ctx context.Context, raw json.RawMessage) (string, error) {
	a, err := decodeArgs[struct {
		RecentCount  *int  `json:"recentCount"`
		IncludeHunks *bool `json:"includeHunks"`
		StagedOnly   bool  `json:"stagedOnly"`
		MaxDiffBytes int   `json:"maxDiffBytes"`
	}](raw)
	if err != nil {
		return "", err
	}
	recentCount := 10
	if a.RecentCount != nil {
		recentCount = *a.RecentCount
	}
	if recentCount < 0 {
		recentCount = 0
	} else if recentCount > 50 {
		recentCount = 50
	}
	includeHunks := true
	if a.IncludeHunks != nil {
		includeHunks = *a.IncludeHunks
	}
	maxDiffBytes := a.MaxDiffBytes
	if maxDiffBytes <= 0 {
		maxDiffBytes = 24000
	} else if maxDiffBytes > 64000 {
		maxDiffBytes = 64000
	}

	code, branch, err := r.runGit(ctx, []string{"rev-parse", "--abbrev-ref", "HEAD"}, 15*time.Second)
	if err != nil {
		return "", err
	}
	if code != 0 {
		return "", fmt.Errorf("not a git repository or git error: %s", branch)
	}

	_, statusOut, err := r.runGit(ctx, []string{"status", "--short"}, 15*time.Second)
	if err != nil {
		return "", err
	}
	_, stagedOut, _ := r.runGit(ctx, []string{"diff", "--cached", "--name-only"}, 15*time.Second)
	_, unstagedOut, _ := r.runGit(ctx, []string{"diff", "--name-only"}, 15*time.Second)
	_, untrackedOut, _ := r.runGit(ctx, []string{"ls-files", "--others", "--exclude-standard"}, 15*time.Second)

	numstatArgs := []string{"diff", "--numstat", "--no-ext-diff", "--no-textconv"}
	if a.StagedOnly {
		numstatArgs = append(numstatArgs, "--cached")
	}
	_, numstatOut, _ := r.runGit(ctx, numstatArgs, 15*time.Second)

	var recentCommits []string
	if recentCount > 0 {
		rc, logOut, _ := r.runGit(ctx, []string{"log", "--oneline", "-n", strconv.Itoa(recentCount)}, 15*time.Second)
		if rc == 0 && logOut != "" {
			recentCommits = splitNonEmptyLines(logOut)
		}
	}

	resp := map[string]any{
		"branch":         branch,
		"status":         splitNonEmptyLines(statusOut),
		"stagedFiles":    splitNonEmptyLines(stagedOut),
		"unstagedFiles":  splitNonEmptyLines(unstagedOut),
		"untrackedFiles": splitNonEmptyLines(untrackedOut),
		"numstat":        parseNumstat(numstatOut),
		"recentCommits":  recentCommits,
	}

	if includeHunks {
		diffArgs := []string{"diff", "--no-ext-diff", "--no-textconv"}
		if a.StagedOnly {
			diffArgs = append(diffArgs, "--cached")
		}
		_, rawDiff, err := r.runGit(ctx, diffArgs, 20*time.Second)
		if err != nil {
			return "", err
		}
		files := parseUnifiedDiff(rawDiff)
		truncated := applyHunkBudget(files, maxDiffBytes)
		resp["files"] = files
		if truncated {
			markTruncated(ctx)
			resp["hunksTruncated"] = true
		}
	}

	b, err := json.MarshalIndent(resp, "", "  ")
	if err != nil {
		return "", err
	}
	return string(b), nil
}

func (r *Registry) handleGitCommit(ctx context.Context, raw json.RawMessage) (string, error) {
	a, err := decodeArgs[struct {
		Type     string         `json:"type"`
		Scope    string         `json:"scope"`
		Breaking bool           `json:"breaking"`
		Summary  string         `json:"summary"`
		Details  []string       `json:"details"`
		Footers  []string       `json:"footers"`
		Files    []string       `json:"files"`
		Hunks    []hunkSelector `json:"hunks"`
		StageAll bool           `json:"stageAll"`
		DryRun   bool           `json:"dryRun"`
	}](raw)
	if err != nil {
		return "", err
	}

	if a.StageAll && (len(a.Files) > 0 || len(a.Hunks) > 0) {
		return "", errors.New("cannot combine stageAll with explicit files or hunks")
	}

	commitType := strings.ToLower(strings.TrimSpace(a.Type))
	scope := strings.TrimSpace(a.Scope)
	summary := normalizeCommitSummary(a.Summary, commitType, scope)
	details := normalizeCommitDetails(a.Details)
	footers := normalizeCommitDetails(a.Footers)

	var errs, warnings []string
	if !validCommitTypes[commitType] {
		errs = append(errs, fmt.Sprintf("invalid commit type %q", a.Type))
	}
	if scope != "" && !commitScopeRe.MatchString(scope) {
		errs = append(errs, fmt.Sprintf("invalid scope %q (expected lowercase alphanumeric, ., _, /, -)", scope))
	}
	sErrs, sWarns := validateCommitSummary(summary)
	errs = append(errs, sErrs...)
	warnings = append(warnings, sWarns...)
	if len(details) > commitMaxDetailItems {
		warnings = append(warnings, fmt.Sprintf("details has %d items (recommended <= %d)", len(details), commitMaxDetailItems))
	}

	// Resolve and jail-check all requested file/hunk paths up front.
	resolvedFiles := make([]string, 0, len(a.Files))
	for _, p := range a.Files {
		rel, err := r.resolveGitPath(ctx, p)
		if err != nil {
			return "", err
		}
		resolvedFiles = append(resolvedFiles, rel)
	}
	resolvedHunks := make([]hunkSelector, 0, len(a.Hunks))
	for _, h := range a.Hunks {
		rel, err := r.resolveGitPath(ctx, h.Path)
		if err != nil {
			return "", err
		}
		if len(h.Indices) == 0 {
			return "", fmt.Errorf("hunks for %s must include at least one 1-based index", rel)
		}
		resolvedHunks = append(resolvedHunks, hunkSelector{Path: rel, Indices: h.Indices})
	}

	// Build selective patch if hunks were requested (validate even on dryRun).
	var patchText string
	if len(resolvedHunks) > 0 {
		_, rawDiff, err := r.runGit(ctx, []string{"diff", "--no-ext-diff", "--no-textconv"}, 20*time.Second)
		if err != nil {
			return "", err
		}
		patch, err := buildSelectedHunksPatch(rawDiff, resolvedHunks)
		if err != nil {
			return "", err
		}
		patchText = patch
	}

	// Determine target files for type-consistency validation.
	targetFiles, err := r.collectCommitTargetFiles(ctx, a.StageAll, resolvedFiles, resolvedHunks)
	if err != nil {
		return "", err
	}
	if len(targetFiles) == 0 {
		errs = append(errs, "no staged or selected changes to commit")
	} else {
		tErrs, tWarns := validateCommitTypeConsistency(commitType, targetFiles, summary, details)
		errs = append(errs, tErrs...)
		warnings = append(warnings, tWarns...)
	}

	message := formatConventionalCommit(commitType, scope, a.Breaking, summary, details, footers)

	if len(errs) > 0 || a.DryRun {
		resp := map[string]any{
			"valid":     len(errs) == 0,
			"dryRun":    a.DryRun,
			"committed": false,
			"message":   message,
			"files":     targetFiles,
			"errors":    errs,
			"warnings":  warnings,
		}
		b, _ := json.MarshalIndent(resp, "", "  ")
		return string(b), nil
	}

	// Stage changes as requested.
	if a.StageAll {
		code, out, err := r.runGit(ctx, []string{"add", "-A"}, 30*time.Second)
		if err != nil {
			return "", err
		}
		if code != 0 {
			return "", fmt.Errorf("git add -A failed: %s", out)
		}
	}
	if len(resolvedFiles) > 0 {
		args := append([]string{"add", "--"}, resolvedFiles...)
		code, out, err := r.runGit(ctx, args, 30*time.Second)
		if err != nil {
			return "", err
		}
		if code != 0 {
			return "", fmt.Errorf("git add failed: %s", out)
		}
	}
	if patchText != "" {
		code, out, err := r.runGitWithInput(ctx, []string{"apply", "--cached", "--whitespace=nowarn"}, patchText, 30*time.Second)
		if err != nil {
			return "", err
		}
		if code != 0 {
			return "", fmt.Errorf("git apply --cached failed: %s", out)
		}
	}

	// Verify index actually has staged changes before committing.
	_, stagedAfter, err := r.runGit(ctx, []string{"diff", "--cached", "--name-only"}, 15*time.Second)
	if err != nil {
		return "", err
	}
	stagedList := splitNonEmptyLines(stagedAfter)
	if len(stagedList) == 0 {
		return "", errors.New("no staged changes to commit after staging")
	}

	code, commitOut, err := r.runGitWithInput(ctx, []string{"commit", "-F", "-"}, message+"\n", 60*time.Second)
	if err != nil {
		return "", err
	}
	if code != 0 {
		return "", fmt.Errorf("git commit failed (possibly rejected by git hook):\n%s", commitOut)
	}

	_, hash, _ := r.runGit(ctx, []string{"rev-parse", "--short", "HEAD"}, 10*time.Second)
	resp := map[string]any{
		"valid":      true,
		"dryRun":     false,
		"committed":  true,
		"commitHash": hash,
		"message":    message,
		"files":      stagedList,
		"warnings":   warnings,
		"output":     commitOut,
	}
	b, err := json.MarshalIndent(resp, "", "  ")
	if err != nil {
		return "", err
	}
	return string(b), nil
}

func (r *Registry) resolveGitPath(ctx context.Context, p string) (string, error) {
	p = strings.TrimSpace(p)
	if p == "" {
		return "", errors.New("empty file path")
	}
	_, rel, err := r.resolve(ctx, p)
	if err != nil {
		return "", err
	}
	rel = filepath.ToSlash(rel)
	if strings.HasPrefix(rel, ":") || strings.HasPrefix(rel, "-") {
		return "", fmt.Errorf("invalid git pathspec: %s", p)
	}
	if rel == ".git" || strings.HasPrefix(rel, ".git/") {
		return "", fmt.Errorf("cannot stage internal git path: %s", rel)
	}
	return rel, nil
}

func (r *Registry) collectCommitTargetFiles(ctx context.Context, stageAll bool, files []string, hunks []hunkSelector) ([]string, error) {
	seen := make(map[string]bool)
	var out []string
	add := func(list []string) {
		for _, f := range list {
			f = filepath.ToSlash(strings.TrimSpace(f))
			if f != "" && !seen[f] {
				seen[f] = true
				out = append(out, f)
			}
		}
	}
	_, stagedOut, err := r.runGit(ctx, []string{"diff", "--cached", "--name-only"}, 15*time.Second)
	if err != nil {
		return nil, err
	}
	add(splitNonEmptyLines(stagedOut))
	if stageAll {
		_, unstagedOut, _ := r.runGit(ctx, []string{"diff", "--name-only"}, 15*time.Second)
		_, untrackedOut, _ := r.runGit(ctx, []string{"ls-files", "--others", "--exclude-standard"}, 15*time.Second)
		add(splitNonEmptyLines(unstagedOut))
		add(splitNonEmptyLines(untrackedOut))
	}
	add(files)
	for _, h := range hunks {
		add([]string{h.Path})
	}
	slices.Sort(out)
	return out, nil
}

func normalizeCommitSummary(summary, commitType, scope string) string {
	s := strings.Join(strings.Fields(strings.TrimSpace(summary)), " ")
	if commitType != "" {
		prefixes := []string{commitType + ":"}
		if scope != "" {
			prefixes = append([]string{
				fmt.Sprintf("%s(%s):", commitType, scope),
				fmt.Sprintf("%s(%s)!:", commitType, scope),
			}, prefixes...)
		}
		prefixes = append(prefixes, commitType+"!:")
		lower := strings.ToLower(s)
		for _, p := range prefixes {
			if strings.HasPrefix(lower, strings.ToLower(p)) {
				s = strings.TrimSpace(s[len(p):])
				break
			}
		}
	}
	s = strings.TrimRight(s, ".")
	return strings.TrimSpace(s)
}

func normalizeCommitDetails(items []string) []string {
	var out []string
	for _, item := range items {
		s := strings.TrimSpace(item)
		s = strings.TrimPrefix(s, "- ")
		s = strings.TrimPrefix(s, "* ")
		s = strings.TrimSpace(s)
		if s != "" {
			out = append(out, s)
		}
	}
	return out
}

func validateCommitSummary(summary string) (errs []string, warnings []string) {
	if summary == "" {
		errs = append(errs, "summary must not be empty")
		return errs, warnings
	}
	if len([]rune(summary)) > commitSummaryMaxChars {
		errs = append(errs, fmt.Sprintf("summary exceeds %d characters (%d)", commitSummaryMaxChars, len([]rune(summary))))
	}
	lower := strings.ToLower(summary)
	for _, w := range commitFillerWds {
		if strings.Contains(lower, w) {
			warnings = append(warnings, fmt.Sprintf("avoid filler word %q in summary", w))
		}
	}
	for _, p := range commitMetaPh {
		if strings.Contains(lower, p) {
			warnings = append(warnings, fmt.Sprintf("avoid meta phrase %q in summary", p))
		}
	}
	return errs, warnings
}

func validateCommitTypeConsistency(commitType string, files []string, summary string, details []string) (errs []string, warnings []string) {
	var hasDocs, hasTests, hasCI, hasBuild, hasPerfFile bool
	for _, f := range files {
		lf := strings.ToLower(filepath.ToSlash(f))
		base := filepath.Base(lf)
		if strings.HasSuffix(lf, ".md") || strings.HasSuffix(lf, ".mdx") || strings.HasSuffix(lf, ".rst") || strings.HasSuffix(lf, ".adoc") {
			hasDocs = true
		}
		if strings.Contains(lf, "/test/") || strings.Contains(lf, "/tests/") || strings.Contains(lf, "/__tests__/") ||
			strings.HasPrefix(lf, "test/") || strings.HasPrefix(lf, "tests/") ||
			strings.Contains(base, "_test.") || strings.Contains(base, ".test.") || strings.Contains(base, ".spec.") {
			hasTests = true
		}
		if strings.HasPrefix(lf, ".github/workflows/") || strings.HasPrefix(lf, ".gitlab-ci") {
			hasCI = true
		}
		if base == "makefile" || base == "go.mod" || base == "go.sum" || base == "package.json" || base == "cargo.toml" || base == "dockerfile" {
			hasBuild = true
		}
		if strings.Contains(lf, "bench") || strings.Contains(lf, "perf") {
			hasPerfFile = true
		}
	}

	switch commitType {
	case "docs":
		if !hasDocs {
			errs = append(errs, "docs commit should include documentation file changes")
		}
	case "test":
		if !hasTests {
			errs = append(errs, "test commit should include test file changes")
		}
	case "ci":
		if !hasCI {
			errs = append(errs, "ci commit should include CI configuration changes")
		}
	case "build":
		if !hasBuild {
			errs = append(errs, "build commit should include build-related files")
		}
	case "perf":
		joined := strings.ToLower(summary + " " + strings.Join(details, " "))
		hasPerfKW := false
		for _, kw := range []string{"perf", "optimiz", "latency", "throughput", "benchmark", "faster", "memory", "alloc"} {
			if strings.Contains(joined, kw) {
				hasPerfKW = true
				break
			}
		}
		if !hasPerfFile && !hasPerfKW {
			warnings = append(warnings, "perf commit lacks benchmark files or performance keywords")
		}
	}
	return errs, warnings
}

func formatConventionalCommit(commitType, scope string, breaking bool, summary string, details, footers []string) string {
	var b strings.Builder
	b.WriteString(commitType)
	if scope != "" {
		b.WriteByte('(')
		b.WriteString(scope)
		b.WriteByte(')')
	}
	if breaking {
		b.WriteByte('!')
	}
	b.WriteString(": ")
	b.WriteString(summary)

	if len(details) > 0 {
		b.WriteString("\n\n")
		for i, d := range details {
			if i > 0 {
				b.WriteByte('\n')
			}
			b.WriteString("- ")
			b.WriteString(d)
		}
	}
	if len(footers) > 0 {
		b.WriteString("\n\n")
		b.WriteString(strings.Join(footers, "\n"))
	}
	return b.String()
}

func splitNonEmptyLines(s string) []string {
	if strings.TrimSpace(s) == "" {
		return nil
	}
	raw := strings.Split(s, "\n")
	out := make([]string, 0, len(raw))
	for _, line := range raw {
		if strings.TrimSpace(line) != "" {
			out = append(out, line)
		}
	}
	return out
}

func parseNumstat(raw string) []commitNumstat {
	lines := splitNonEmptyLines(raw)
	out := make([]commitNumstat, 0, len(lines))
	for _, line := range lines {
		parts := strings.SplitN(line, "\t", 3)
		if len(parts) != 3 {
			continue
		}
		entry := commitNumstat{Path: parts[2]}
		if parts[0] == "-" || parts[1] == "-" {
			entry.Binary = true
		} else {
			entry.Additions, _ = strconv.Atoi(parts[0])
			entry.Deletions, _ = strconv.Atoi(parts[1])
		}
		out = append(out, entry)
	}
	return out
}

func parseUnifiedDiff(raw string) []parsedFileDiff {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	lines := strings.Split(raw, "\n")
	var files []parsedFileDiff
	var curFile *parsedFileDiff
	var curHunk *parsedHunk
	var headerBuf []string
	var hunkBuf []string

	flushHunk := func() {
		if curFile != nil && curHunk != nil {
			curHunk.Content = strings.Join(hunkBuf, "\n")
			curFile.Hunks = append(curFile.Hunks, *curHunk)
			curHunk = nil
			hunkBuf = nil
		}
	}
	flushFile := func() {
		flushHunk()
		if curFile != nil {
			curFile.Header = strings.Join(headerBuf, "\n")
			files = append(files, *curFile)
			curFile = nil
			headerBuf = nil
		}
	}

	for _, line := range lines {
		if strings.HasPrefix(line, "diff --git ") {
			flushFile()
			path := parseDiffGitPath(line)
			curFile = &parsedFileDiff{Path: path}
			headerBuf = []string{line}
			continue
		}
		if curFile == nil {
			continue
		}
		if curHunk == nil {
			if strings.HasPrefix(line, "Binary files ") || line == "GIT binary patch" {
				curFile.IsBinary = true
			}
			if m := hunkHeaderRe.FindStringSubmatch(line); m != nil {
				oldStart, _ := strconv.Atoi(m[1])
				oldLines := 1
				if m[2] != "" {
					oldLines, _ = strconv.Atoi(m[2])
				}
				newStart, _ := strconv.Atoi(m[3])
				newLines := 1
				if m[4] != "" {
					newLines, _ = strconv.Atoi(m[4])
				}
				curHunk = &parsedHunk{
					Index:    len(curFile.Hunks) + 1,
					Header:   line,
					OldStart: oldStart,
					OldLines: oldLines,
					NewStart: newStart,
					NewLines: newLines,
				}
				hunkBuf = []string{line}
				continue
			}
			headerBuf = append(headerBuf, line)
			continue
		}
		if m := hunkHeaderRe.FindStringSubmatch(line); m != nil {
			flushHunk()
			oldStart, _ := strconv.Atoi(m[1])
			oldLines := 1
			if m[2] != "" {
				oldLines, _ = strconv.Atoi(m[2])
			}
			newStart, _ := strconv.Atoi(m[3])
			newLines := 1
			if m[4] != "" {
				newLines, _ = strconv.Atoi(m[4])
			}
			curHunk = &parsedHunk{
				Index:    len(curFile.Hunks) + 1,
				Header:   line,
				OldStart: oldStart,
				OldLines: oldLines,
				NewStart: newStart,
				NewLines: newLines,
			}
			hunkBuf = []string{line}
			continue
		}
		hunkBuf = append(hunkBuf, line)
	}
	flushFile()
	return files
}

func parseDiffGitPath(line string) string {
	// Format: diff --git a/foo/bar b/foo/bar (or quoted "a/..." "b/...")
	rest := strings.TrimPrefix(line, "diff --git ")
	idx := strings.LastIndex(rest, " b/")
	if idx >= 0 {
		return rest[idx+3:]
	}
	idx = strings.LastIndex(rest, ` "b/`)
	if idx >= 0 {
		s := rest[idx+2:]
		if unq, err := strconv.Unquote(s); err == nil {
			return strings.TrimPrefix(unq, "b/")
		}
	}
	return rest
}

func applyHunkBudget(files []parsedFileDiff, maxBytes int) bool {
	used := 0
	truncated := false
	for fi := range files {
		for hi := range files[fi].Hunks {
			c := files[fi].Hunks[hi].Content
			if used+len(c) > maxBytes {
				rem := maxBytes - used
				if rem > 64 {
					files[fi].Hunks[hi].Content = c[:rem] + "\n... (truncated)"
				} else {
					files[fi].Hunks[hi].Content = "... (truncated; narrow diff or raise maxDiffBytes)"
				}
				used = maxBytes
				truncated = true
			} else {
				used += len(c)
			}
		}
	}
	return truncated
}

func buildSelectedHunksPatch(rawDiff string, selectors []hunkSelector) (string, error) {
	files := parseUnifiedDiff(rawDiff)
	byPath := make(map[string]parsedFileDiff, len(files))
	for _, f := range files {
		byPath[filepath.ToSlash(f.Path)] = f
	}

	var b strings.Builder
	for _, sel := range selectors {
		fd, ok := byPath[sel.Path]
		if !ok {
			return "", fmt.Errorf("no unstaged diff found for %s", sel.Path)
		}
		if fd.IsBinary {
			return "", fmt.Errorf("cannot selectively stage hunks of binary file %s (use files instead)", sel.Path)
		}
		wanted := make(map[int]bool, len(sel.Indices))
		for _, idx := range sel.Indices {
			if idx < 1 || idx > len(fd.Hunks) {
				return "", fmt.Errorf("hunk index %d out of range for %s (1..%d)", idx, sel.Path, len(fd.Hunks))
			}
			wanted[idx] = true
		}
		b.WriteString(fd.Header)
		b.WriteByte('\n')
		for _, h := range fd.Hunks {
			if wanted[h.Index] {
				b.WriteString(h.Content)
				b.WriteByte('\n')
			}
		}
	}
	return b.String(), nil
}

type splitCommitItem struct {
	Type         string         `json:"type"`
	Scope        string         `json:"scope"`
	Breaking     bool           `json:"breaking"`
	Summary      string         `json:"summary"`
	Details      []string       `json:"details"`
	Footers      []string       `json:"footers"`
	Files        []string       `json:"files"`
	Hunks        []hunkSelector `json:"hunks"`
	Dependencies []int          `json:"dependencies"`
}

type preparedSplitCommit struct {
	OrigIndex     int
	Type          string
	Scope         string
	Summary       string
	Message       string
	Files         []string
	Hunks         []hunkSelector
	TargetFiles   []string
	Dependencies  []int
}

func (r *Registry) handleGitSplitCommit(ctx context.Context, raw json.RawMessage) (string, error) {
	a, err := decodeArgs[struct {
		Commits []splitCommitItem `json:"commits"`
		DryRun  bool              `json:"dryRun"`
	}](raw)
	if err != nil {
		return "", err
	}
	if len(a.Commits) == 0 {
		return "", errors.New("commits must contain at least 1 commit")
	}

	_, stagedBefore, err := r.runGit(ctx, []string{"diff", "--cached", "--name-only"}, 15*time.Second)
	if err != nil {
		return "", err
	}
	if !a.DryRun && len(splitNonEmptyLines(stagedBefore)) > 0 {
		return "", errors.New("git index already has staged changes; commit or unstage them before running git_split_commit")
	}

	_, rawDiff, err := r.runGit(ctx, []string{"diff", "--no-ext-diff", "--no-textconv"}, 20*time.Second)
	if err != nil {
		return "", err
	}
	parsedDiffs := parseUnifiedDiff(rawDiff)
	diffByPath := make(map[string]parsedFileDiff, len(parsedDiffs))
	for _, f := range parsedDiffs {
		diffByPath[filepath.ToSlash(f.Path)] = f
	}

	var errs, warnings []string
	prepared := make([]preparedSplitCommit, len(a.Commits))
	wholeFileOwner := make(map[string]int)
	hunkOwner := make(map[string]map[int]int) // path -> hunkIndex -> commitIndex

	for i, c := range a.Commits {
		prefix := fmt.Sprintf("commit[%d]", i)
		commitType := strings.ToLower(strings.TrimSpace(c.Type))
		scope := strings.TrimSpace(c.Scope)
		summary := normalizeCommitSummary(c.Summary, commitType, scope)
		details := normalizeCommitDetails(c.Details)
		footers := normalizeCommitDetails(c.Footers)

		if !validCommitTypes[commitType] {
			errs = append(errs, fmt.Sprintf("%s: invalid commit type %q", prefix, c.Type))
		}
		if scope != "" && !commitScopeRe.MatchString(scope) {
			errs = append(errs, fmt.Sprintf("%s: invalid scope %q", prefix, scope))
		}
		sErrs, sWarns := validateCommitSummary(summary)
		for _, e := range sErrs {
			errs = append(errs, prefix+": "+e)
		}
		for _, w := range sWarns {
			warnings = append(warnings, prefix+": "+w)
		}
		if len(details) > commitMaxDetailItems {
			warnings = append(warnings, fmt.Sprintf("%s: details has %d items (recommended <= %d)", prefix, len(details), commitMaxDetailItems))
		}

		var resFiles []string
		seenInCommit := make(map[string]bool)
		for _, p := range c.Files {
			rel, err := r.resolveGitPath(ctx, p)
			if err != nil {
				return "", fmt.Errorf("%s: %w", prefix, err)
			}
			if seenInCommit[rel] {
				errs = append(errs, fmt.Sprintf("%s: duplicate file %s", prefix, rel))
				continue
			}
			seenInCommit[rel] = true
			if prev, exists := wholeFileOwner[rel]; exists {
				errs = append(errs, fmt.Sprintf("%s: file %s already claimed by commit[%d]", prefix, rel, prev))
			} else if owners, exists := hunkOwner[rel]; exists && len(owners) > 0 {
				errs = append(errs, fmt.Sprintf("%s: file %s cannot be staged whole because another commit selects hunks of it", prefix, rel))
			} else {
				wholeFileOwner[rel] = i
			}
			resFiles = append(resFiles, rel)
		}

		var resHunks []hunkSelector
		for _, h := range c.Hunks {
			rel, err := r.resolveGitPath(ctx, h.Path)
			if err != nil {
				return "", fmt.Errorf("%s: %w", prefix, err)
			}
			if len(h.Indices) == 0 {
				errs = append(errs, fmt.Sprintf("%s: hunks for %s must include at least one index", prefix, rel))
				continue
			}
			if prev, exists := wholeFileOwner[rel]; exists {
				errs = append(errs, fmt.Sprintf("%s: file %s already claimed whole by commit[%d]", prefix, rel, prev))
			}
			fd, ok := diffByPath[rel]
			if !ok {
				errs = append(errs, fmt.Sprintf("%s: no unstaged diff found for %s", prefix, rel))
			} else if fd.IsBinary {
				errs = append(errs, fmt.Sprintf("%s: cannot select hunks of binary file %s", prefix, rel))
			}
			if hunkOwner[rel] == nil {
				hunkOwner[rel] = make(map[int]int)
			}
			for _, idx := range h.Indices {
				if ok && (idx < 1 || idx > len(fd.Hunks)) {
					errs = append(errs, fmt.Sprintf("%s: hunk index %d out of range for %s (1..%d)", prefix, idx, rel, len(fd.Hunks)))
					continue
				}
				if prev, exists := hunkOwner[rel][idx]; exists {
					errs = append(errs, fmt.Sprintf("%s: hunk %d of %s already claimed by commit[%d]", prefix, idx, rel, prev))
				} else {
					hunkOwner[rel][idx] = i
				}
			}
			resHunks = append(resHunks, hunkSelector{Path: rel, Indices: h.Indices})
		}

		targetSet := make(map[string]bool)
		var targetFiles []string
		for _, f := range resFiles {
			if !targetSet[f] {
				targetSet[f] = true
				targetFiles = append(targetFiles, f)
			}
		}
		for _, h := range resHunks {
			if !targetSet[h.Path] {
				targetSet[h.Path] = true
				targetFiles = append(targetFiles, h.Path)
			}
		}
		slices.Sort(targetFiles)

		if len(targetFiles) == 0 {
			errs = append(errs, fmt.Sprintf("%s: must specify at least one file or hunk", prefix))
		} else {
			tErrs, tWarns := validateCommitTypeConsistency(commitType, targetFiles, summary, details)
			for _, e := range tErrs {
				errs = append(errs, prefix+": "+e)
			}
			for _, w := range tWarns {
				warnings = append(warnings, prefix+": "+w)
			}
		}

		prepared[i] = preparedSplitCommit{
			OrigIndex:    i,
			Type:         commitType,
			Scope:        scope,
			Summary:      summary,
			Message:      formatConventionalCommit(commitType, scope, c.Breaking, summary, details, footers),
			Files:        resFiles,
			Hunks:        resHunks,
			TargetFiles:  targetFiles,
			Dependencies: c.Dependencies,
		}
	}

	order, depErrs := topoSortCommits(prepared)
	errs = append(errs, depErrs...)

	planPreview := make([]map[string]any, 0, len(order))
	for step, idx := range order {
		p := prepared[idx]
		planPreview = append(planPreview, map[string]any{
			"step":          step + 1,
			"originalIndex": p.OrigIndex,
			"message":       p.Message,
			"files":         p.TargetFiles,
		})
	}

	if len(errs) > 0 || a.DryRun {
		resp := map[string]any{
			"valid":     len(errs) == 0,
			"dryRun":    a.DryRun,
			"committed": false,
			"order":     order,
			"plan":      planPreview,
			"errors":    errs,
			"warnings":  warnings,
		}
		b, _ := json.MarshalIndent(resp, "", "  ")
		return string(b), nil
	}

	// Track applied hunks per file (origOldStart + line delta) so subsequent commits
	// selecting other hunks in the same file adjust their hunk headers accurately.
	type appliedHunkDelta struct {
		origOldStart int
		delta        int
	}
	appliedDeltas := make(map[string][]appliedHunkDelta)

	var results []map[string]any
	for step, idx := range order {
		p := prepared[idx]
		if len(p.Files) > 0 {
			args := append([]string{"add", "--"}, p.Files...)
			code, out, err := r.runGit(ctx, args, 30*time.Second)
			if err != nil {
				return "", err
			}
			if code != 0 {
				_, _, _ = r.runGit(ctx, []string{"reset", "--quiet"}, 15*time.Second)
				return "", fmt.Errorf("split commit %d/%d (commit[%d]) failed during git add (%d previously committed): %s", step+1, len(order), p.OrigIndex, len(results), out)
			}
		}
		if len(p.Hunks) > 0 {
			var patchBuf strings.Builder
			for _, sel := range p.Hunks {
				fd := diffByPath[sel.Path]
				wanted := make(map[int]bool, len(sel.Indices))
				for _, hi := range sel.Indices {
					wanted[hi] = true
				}
				patchBuf.WriteString(fd.Header)
				patchBuf.WriteByte('\n')
				for _, h := range fd.Hunks {
					if !wanted[h.Index] {
						continue
					}
					shift := 0
					for _, prev := range appliedDeltas[sel.Path] {
						if prev.origOldStart < h.OldStart {
							shift += prev.delta
						}
					}
					patchBuf.WriteString(shiftHunkContent(h, shift))
					patchBuf.WriteByte('\n')
				}
			}
			code, out, err := r.runGitWithInput(ctx, []string{"apply", "--cached", "--whitespace=nowarn"}, patchBuf.String(), 30*time.Second)
			if err != nil {
				return "", err
			}
			if code != 0 {
				_, _, _ = r.runGit(ctx, []string{"reset", "--quiet"}, 15*time.Second)
				return "", fmt.Errorf("split commit %d/%d (commit[%d]) failed during git apply --cached (%d previously committed): %s", step+1, len(order), p.OrigIndex, len(results), out)
			}
		}

		code, commitOut, err := r.runGitWithInput(ctx, []string{"commit", "-F", "-"}, p.Message+"\n", 60*time.Second)
		if err != nil {
			return "", err
		}
		if code != 0 {
			_, _, _ = r.runGit(ctx, []string{"reset", "--quiet"}, 15*time.Second)
			return "", fmt.Errorf("split commit %d/%d (commit[%d]) failed (%d previously committed; possibly rejected by git hook):\n%s", step+1, len(order), p.OrigIndex, len(results), commitOut)
		}

		// Record applied hunk deltas now that this commit succeeded.
		for _, sel := range p.Hunks {
			fd := diffByPath[sel.Path]
			wanted := make(map[int]bool, len(sel.Indices))
			for _, hi := range sel.Indices {
				wanted[hi] = true
			}
			for _, h := range fd.Hunks {
				if wanted[h.Index] {
					appliedDeltas[sel.Path] = append(appliedDeltas[sel.Path], appliedHunkDelta{
						origOldStart: h.OldStart,
						delta:        h.NewLines - h.OldLines,
					})
				}
			}
		}

		_, hash, _ := r.runGit(ctx, []string{"rev-parse", "--short", "HEAD"}, 10*time.Second)
		results = append(results, map[string]any{
			"step":          step + 1,
			"originalIndex": p.OrigIndex,
			"commitHash":    hash,
			"message":       p.Message,
			"files":         p.TargetFiles,
		})
	}

	resp := map[string]any{
		"valid":     true,
		"dryRun":    false,
		"committed": true,
		"count":     len(results),
		"commits":   results,
		"warnings":  warnings,
	}
	b, err := json.MarshalIndent(resp, "", "  ")
	if err != nil {
		return "", err
	}
	return string(b), nil
}

func topoSortCommits(commits []preparedSplitCommit) ([]int, []string) {
	n := len(commits)
	var errs []string
	inDegree := make([]int, n)
	adj := make([][]int, n)

	for i, c := range commits {
		seenDep := make(map[int]bool)
		for _, dep := range c.Dependencies {
			if dep == i {
				errs = append(errs, fmt.Sprintf("commit[%d]: cannot depend on itself", i))
				continue
			}
			if dep < 0 || dep >= n {
				errs = append(errs, fmt.Sprintf("commit[%d]: dependency index %d out of range (0..%d)", i, dep, n-1))
				continue
			}
			if seenDep[dep] {
				continue
			}
			seenDep[dep] = true
			adj[dep] = append(adj[dep], i)
			inDegree[i]++
		}
	}
	if len(errs) > 0 {
		return nil, errs
	}

	var ready []int
	for i := 0; i < n; i++ {
		if inDegree[i] == 0 {
			ready = append(ready, i)
		}
	}

	order := make([]int, 0, n)
	for len(ready) > 0 {
		slices.Sort(ready)
		cur := ready[0]
		ready = ready[1:]
		order = append(order, cur)
		for _, next := range adj[cur] {
			inDegree[next]--
			if inDegree[next] == 0 {
				ready = append(ready, next)
			}
		}
	}
	if len(order) != n {
		return nil, []string{"circular dependency detected among commits"}
	}
	return order, nil
}

func shiftHunkContent(h parsedHunk, shift int) string {
	if shift == 0 {
		return h.Content
	}
	nl := strings.IndexByte(h.Content, '\n')
	if nl < 0 {
		return h.Content
	}
	header := h.Content[:nl]
	rest := h.Content[nl:]
	suffix := ""
	if idx := strings.Index(header[3:], " @@"); idx >= 0 {
		suffix = header[3+idx+3:]
	}
	newOldStart := h.OldStart + shift
	newNewStart := h.NewStart + shift
	newHeader := fmt.Sprintf("@@ -%d,%d +%d,%d @@%s", newOldStart, h.OldLines, newNewStart, h.NewLines, suffix)
	return newHeader + rest
}
