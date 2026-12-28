package tools

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"mcp-gate/internal/config"
)

const (
	defaultAstMaxMatches = 50
	maxAstMaxMatches     = 500
	astGrepTimeout       = 30 * time.Second
)

// Testable hooks for ast-grep binary detection.
var (
	astDetectMu     sync.Mutex
	astDetectCached bool
	astDetectPath   string
	astLookPath     = exec.LookPath
	astProbeVersion = probeAstGrepVersion
)

func resetAstGrepDetectionCache() {
	astDetectMu.Lock()
	astDetectCached = false
	astDetectPath = ""
	astDetectMu.Unlock()
}

func probeAstGrepVersion(bin string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, bin, "--version").CombinedOutput()
	return string(out), err
}

// resolveAstGrepBinary returns the path to ast-grep (or sg verified to be ast-grep,
// never Linux shadow-utils /usr/bin/sg). Results are cached for the process lifetime.
func resolveAstGrepBinary() (string, bool) {
	astDetectMu.Lock()
	if astDetectCached {
		p := astDetectPath
		astDetectMu.Unlock()
		return p, p != ""
	}
	lookPath := astLookPath
	probeVer := astProbeVersion
	astDetectMu.Unlock()

	found := ""
	if p, err := lookPath("ast-grep"); err == nil && p != "" {
		found = p
	} else if p, err := lookPath("sg"); err == nil && p != "" {
		// On Linux, /usr/bin/sg is frequently shadow-utils' set-group utility.
		// Only accept sg when --version confirms it is ast-grep.
		if ver, verr := probeVer(p); verr == nil && strings.Contains(strings.ToLower(ver), "ast-grep") {
			found = p
		}
	}

	astDetectMu.Lock()
	astDetectCached = true
	astDetectPath = found
	astDetectMu.Unlock()
	return found, found != ""
}

func isAstGrepAvailable() bool {
	_, ok := resolveAstGrepBinary()
	return ok
}

// OptionalToolTip describes an optional recommended external CLI binary that is not installed.
type OptionalToolTip struct {
	Name    string
	Benefit string
}

// MissingOptionalTools returns recommended external CLI tools not currently found on PATH.
func MissingOptionalTools() []OptionalToolTip {
	astDetectMu.Lock()
	lookPath := astLookPath
	astDetectMu.Unlock()

	var missing []OptionalToolTip
	if !isAstGrepAvailable() {
		missing = append(missing, OptionalToolTip{Name: "ast-grep", Benefit: "enables ast_edit"})
	}
	if p, err := lookPath("rg"); err != nil || p == "" {
		missing = append(missing, OptionalToolTip{Name: "rg", Benefit: "faster search"})
	}
	if p, err := lookPath("fd"); err != nil || p == "" {
		missing = append(missing, OptionalToolTip{Name: "fd", Benefit: "faster file discovery"})
	}
	return missing
}

// FormatMissingOptionalToolsTip returns a concise one-line suggestion when optional CLI tools
// are missing, or an empty string when all recommended tools are installed.
func FormatMissingOptionalToolsTip() string {
	missing := MissingOptionalTools()
	if len(missing) == 0 {
		return ""
	}
	parts := make([]string, len(missing))
	for i, m := range missing {
		parts[i] = fmt.Sprintf("%s (%s)", m.Name, m.Benefit)
	}
	return "optional tools not found: " + strings.Join(parts, ", ")
}

type astGrepPos struct {
	Line   int `json:"line"`
	Column int `json:"column"`
}

type astGrepByteOffset struct {
	Start int `json:"start"`
	End   int `json:"end"`
}

type astGrepRange struct {
	ByteOffset astGrepByteOffset `json:"byteOffset"`
	Start      astGrepPos        `json:"start"`
	End        astGrepPos        `json:"end"`
}

type astGrepMatch struct {
	Text        string       `json:"text"`
	Replacement *string      `json:"replacement,omitempty"`
	File        string       `json:"file"`
	Range       astGrepRange `json:"range"`
}

func parseAstGrepJSON(raw []byte) ([]astGrepMatch, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return nil, nil
	}
	if trimmed[0] == '[' {
		var matches []astGrepMatch
		if err := json.Unmarshal(trimmed, &matches); err != nil {
			return nil, fmt.Errorf("parse ast-grep JSON array: %w", err)
		}
		return matches, nil
	}
	// Fallback: newline-delimited JSON stream (--json=stream).
	var matches []astGrepMatch
	sc := bufio.NewScanner(bytes.NewReader(trimmed))
	sc.Buffer(make([]byte, 64*1024), 4*1024*1024)
	for sc.Scan() {
		line := bytes.TrimSpace(sc.Bytes())
		if len(line) == 0 {
			continue
		}
		var m astGrepMatch
		if err := json.Unmarshal(line, &m); err != nil {
			return nil, fmt.Errorf("parse ast-grep JSON stream: %w", err)
		}
		matches = append(matches, m)
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	return matches, nil
}

func (r *Registry) astTools() []ToolDef {
	return []ToolDef{
		{
			Name:        "ast_edit",
			Description: "AST structural search/rewrite via ast-grep. Omit rewrite to search; dryRun:true previews diffs.",
			Write:       true,
			Destructive: true,
			Available:   isAstGrepAvailable,
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"pattern":    map[string]any{"type": "string"},
					"rewrite":    map[string]any{"type": "string"},
					"language":   map[string]any{"type": "string"},
					"path":       map[string]any{"type": "string"},
					"dryRun":     map[string]any{"type": "boolean"},
					"maxMatches": map[string]any{"type": "integer"},
					"maxChars":   map[string]any{"type": "integer"},
					"spill":      map[string]any{"type": "boolean"},
				},
				"required": []string{"pattern"},
			},
			Run: func(ctx context.Context, raw json.RawMessage) (string, error) {
				a, err := decodeArgs[struct {
					Pattern    string `json:"pattern"`
					Rewrite    string `json:"rewrite"`
					Language   string `json:"language"`
					Path       string `json:"path"`
					DryRun     bool   `json:"dryRun"`
					MaxMatches int    `json:"maxMatches"`
					MaxChars   int    `json:"maxChars"`
					Spill      bool   `json:"spill"`
				}](raw)
				if err != nil {
					return "", err
				}
				return r.runAstEdit(ctx, a.Pattern, a.Rewrite, a.Language, a.Path, a.DryRun, a.MaxMatches, a.MaxChars, a.Spill)
			},
		},
	}
}

func (r *Registry) runAstEdit(ctx context.Context, pattern, rewrite, language, relPath string, dryRun bool, maxMatches, maxChars int, spill bool) (string, error) {
	binPath, ok := resolveAstGrepBinary()
	if !ok {
		return "", errors.New("ast_edit requires ast-grep (sg) on PATH")
	}
	if strings.TrimSpace(pattern) == "" {
		return "", errors.New("pattern is required")
	}
	if strings.TrimSpace(relPath) == "" {
		relPath = "."
	}
	if maxMatches <= 0 {
		maxMatches = defaultAstMaxMatches
	}
	if maxMatches > maxAstMaxMatches {
		maxMatches = maxAstMaxMatches
	}
	if maxChars <= 0 {
		maxChars = DefaultInlineBytes
	}
	if maxChars > MaxInlineOverride {
		maxChars = MaxInlineOverride
	}

	ws, err := r.workspaceOf(ctx)
	if err != nil {
		return "", err
	}
	targetAbs, targetRel, err := r.resolve(ctx, relPath)
	if err != nil {
		return "", err
	}
	if _, err := os.Stat(targetAbs); err != nil {
		return "", fmt.Errorf("target path %q: %w", relPath, err)
	}

	argv := []string{"run", "--pattern", pattern}
	if rewrite != "" {
		argv = append(argv, "--rewrite", rewrite)
	}
	if lang := strings.TrimSpace(language); lang != "" {
		argv = append(argv, "--lang", lang)
	}
	argv = append(argv, "--json=compact", "--", targetRel)

	runCtx := ctx
	var cancel context.CancelFunc
	if _, hasDeadline := ctx.Deadline(); !hasDeadline {
		runCtx, cancel = context.WithTimeout(ctx, astGrepTimeout)
		defer cancel()
	}

	cmd := exec.CommandContext(runCtx, binPath, argv...)
	cmd.Dir = ws.Path
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	runErr := cmd.Run()
	trimOut := bytes.TrimSpace(stdout.Bytes())
	trimErr := bytes.TrimSpace(stderr.Bytes())
	if runErr != nil {
		// ast-grep exits 1 with empty output or "[]" when zero matches are found.
		if len(trimErr) == 0 && (len(trimOut) == 0 || bytes.Equal(trimOut, []byte("[]"))) {
			return "No AST matches found.", nil
		}
		errMsg := string(trimErr)
		if errMsg == "" {
			errMsg = string(trimOut)
		}
		if errMsg == "" {
			errMsg = runErr.Error()
		}
		return "", fmt.Errorf("ast-grep failed: %s", truncateRunes(errMsg, 300))
	}

	matches, err := parseAstGrepJSON(stdout.Bytes())
	if err != nil {
		return "", err
	}
	if len(matches) == 0 {
		return "No AST matches found.", nil
	}

	// Filter & enforce workspace jail on every matched file returned by ast-grep.
	type verifiedMatch struct {
		abs   string
		rel   string
		match astGrepMatch
	}
	verified := make([]verifiedMatch, 0, len(matches))
	skippedOutside := 0
	for _, m := range matches {
		fileArg := m.File
		if fileArg == "" {
			continue
		}
		abs, rel, rerr := r.resolve(ctx, fileArg)
		if rerr != nil {
			skippedOutside++
			continue
		}
		verified = append(verified, verifiedMatch{abs: abs, rel: rel, match: m})
	}
	if len(verified) == 0 {
		if skippedOutside > 0 {
			return "", fmt.Errorf("all %d AST match(es) fell outside workspace jail", skippedOutside)
		}
		return "No AST matches found.", nil
	}

	totalMatches := len(verified)
	capped := false
	if len(verified) > maxMatches {
		verified = verified[:maxMatches]
		capped = true
	}

	// Search-only mode (no rewrite specified).
	if rewrite == "" {
		var b strings.Builder
		fmt.Fprintf(&b, "AST search: %d match(es)", totalMatches)
		if capped {
			fmt.Fprintf(&b, " (showing first %d)", len(verified))
		}
		b.WriteByte('\n')
		for _, vm := range verified {
			line := vm.match.Range.Start.Line + 1
			col := vm.match.Range.Start.Column + 1
			snippet := strings.ReplaceAll(strings.TrimSpace(vm.match.Text), "\n", " ↵ ")
			fmt.Fprintf(&b, "%s:%d:%d | %s\n", vm.rel, line, col, truncateRunes(snippet, 160))
		}
		out := strings.TrimSuffix(b.String(), "\n")
		return applyInlineBudget(ctx, r, out, budgetOpts{
			maxBytes:     maxChars,
			spill:        spill,
			spillTag:     "ast_search",
			recoveryHint: "narrow path/language or pass spill:true",
		}), nil
	}

	// Rewrite mode: group verified matches by file, check write permissions, apply non-overlapping byte-offset edits.
	type fileGroup struct {
		abs     string
		rel     string
		matches []astGrepMatch
	}
	groupOrder := make([]string, 0)
	groups := make(map[string]*fileGroup)
	for _, vm := range verified {
		g, exists := groups[vm.abs]
		if !exists {
			if err := r.checkWriteAllowed(ctx, vm.abs); err != nil {
				return "", fmt.Errorf("%s: %w", vm.rel, err)
			}
			g = &fileGroup{abs: vm.abs, rel: vm.rel}
			groups[vm.abs] = g
			groupOrder = append(groupOrder, vm.abs)
		}
		g.matches = append(g.matches, vm.match)
	}
	slices.Sort(groupOrder)

	type stagedFile struct {
		abs         string
		rel         string
		before      string
		after       string
		perm        os.FileMode
		appliedHits int
	}
	staged := make([]stagedFile, 0, len(groupOrder))
	totalApplied := 0

	for _, abs := range groupOrder {
		g := groups[abs]
		info, err := os.Stat(abs)
		if err != nil {
			return "", fmt.Errorf("stat %s: %w", g.rel, err)
		}
		data, err := os.ReadFile(abs)
		if err != nil {
			return "", fmt.Errorf("read %s: %w", g.rel, err)
		}
		before := string(data)
		after, applied, err := applyAstByteReplacements(before, g.matches)
		if err != nil {
			return "", fmt.Errorf("%s: %w", g.rel, err)
		}
		if applied == 0 || after == before {
			continue
		}
		totalApplied += applied
		staged = append(staged, stagedFile{
			abs:         abs,
			rel:         g.rel,
			before:      before,
			after:       after,
			perm:        info.Mode().Perm(),
			appliedHits: applied,
		})
	}

	if len(staged) == 0 {
		return "No AST changes produced.", nil
	}

	var edited []editedFile
	if !dryRun {
		for _, s := range staged {
			// Preserve symlink target if file is an in-workspace symlink.
			writeTarget := s.abs
			if linfo, err := os.Lstat(s.abs); err == nil && linfo.Mode()&os.ModeSymlink != 0 {
				if resolved, rerr := filepath.EvalSymlinks(s.abs); rerr == nil {
					writeTarget = resolved
				}
			}
			if err := config.WriteFileAtomic(writeTarget, []byte(s.after), s.perm); err != nil {
				return "", fmt.Errorf("write %s: %w", s.rel, err)
			}
			edited = append(edited, editedFile{abs: writeTarget, rel: s.rel, content: []byte(s.after)})
		}
	}

	var b strings.Builder
	modeLabel := "APPLIED"
	if dryRun {
		modeLabel = "DRY-RUN"
	}
	fmt.Fprintf(&b, "AST rewrite [%s]: %d replacement(s) across %d file(s)", modeLabel, totalApplied, len(staged))
	if capped {
		fmt.Fprintf(&b, " (capped at maxMatches=%d of %d total)", maxMatches, totalMatches)
	}
	b.WriteByte('\n')
	for _, s := range staged {
		diff := buildMultiHunkDiff(s.rel, s.before, s.after, true, 2)
		b.WriteString(diff)
		b.WriteByte('\n')
	}
	if !dryRun && len(edited) > 0 {
		if diag := r.collectPostEditDiagnostics(ctx, edited); diag != "" {
			b.WriteString(diag)
			b.WriteByte('\n')
		}
	}
	out := strings.TrimSuffix(b.String(), "\n")
	return applyInlineBudget(ctx, r, out, budgetOpts{
		maxBytes:     maxChars,
		spill:        spill,
		spillTag:     "ast_edit",
		recoveryHint: "narrow path/maxMatches or pass spill:true",
	}), nil
}

// applyAstByteReplacements applies non-overlapping byte-offset replacements in a single pass.
func applyAstByteReplacements(src string, matches []astGrepMatch) (string, int, error) {
	type span struct {
		start int
		end   int
		repl  string
	}
	spans := make([]span, 0, len(matches))
	for _, m := range matches {
		if m.Replacement == nil {
			continue
		}
		s := m.Range.ByteOffset.Start
		e := m.Range.ByteOffset.End
		if s < 0 || e < s || e > len(src) {
			return "", 0, fmt.Errorf("invalid byte offset [%d:%d] for file of length %d", s, e, len(src))
		}
		spans = append(spans, span{start: s, end: e, repl: *m.Replacement})
	}
	if len(spans) == 0 {
		return src, 0, nil
	}
	slices.SortFunc(spans, func(a, b span) int {
		if a.start != b.start {
			return a.start - b.start
		}
		// Prefer outer (longer) match when two nested AST nodes start at the same byte.
		return b.end - a.end
	})

	var out strings.Builder
	out.Grow(len(src))
	cursor := 0
	applied := 0
	for _, sp := range spans {
		if sp.start < cursor {
			// Skip nested inner match already covered by an outer AST replacement.
			continue
		}
		out.WriteString(src[cursor:sp.start])
		out.WriteString(sp.repl)
		cursor = sp.end
		applied++
	}
	out.WriteString(src[cursor:])
	return out.String(), applied, nil
}
