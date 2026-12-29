package tools

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"mcp-gate/internal/config"
	"mcp-gate/internal/security"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

const (
	MaxReadBytes      = 10 * 1024 * 1024
	DefaultSliceBytes = DefaultInlineBytes
	MaxSliceBytes     = 46080
)

func readTextFile(abs string) (string, error) {
	info, err := os.Stat(abs)
	if err != nil {
		return "", err
	}
	if info.IsDir() {
		return "", errors.New("path is a directory")
	}
	if info.Size() > MaxReadBytes {
		return "", fmt.Errorf("file too large to read as text (%.1f MB, limit 10 MB)", float64(info.Size())/1048576.0)
	}
	data, err := os.ReadFile(abs)
	if err != nil {
		return "", err
	}
	if bytes.IndexByte(data, 0) >= 0 {
		return "", errors.New("binary file, cannot read as text")
	}
	return string(data), nil
}

func formatLines(text string, startLine, endLine int) (string, int, int, int) {
	lines := strings.Split(text, "\n")
	total := len(lines)
	if startLine <= 0 {
		startLine = 1
	}
	if endLine <= 0 || endLine > total {
		endLine = total
	}
	if startLine > total {
		return "", startLine, total, total
	}
	if endLine < startLine {
		endLine = startLine
	}
	var b strings.Builder
	est := 0
	for i := startLine; i <= endLine; i++ {
		est += len(lines[i-1]) + 8
	}
	b.Grow(est)
	var numBuf [20]byte
	for i := startLine; i <= endLine; i++ {
		num := strconv.AppendInt(numBuf[:0], int64(i), 10)
		for pad := len(num); pad < 4; pad++ {
			b.WriteByte(' ')
		}
		b.Write(num)
		b.WriteString(" | ")
		b.WriteString(lines[i-1])
		if i < endLine {
			b.WriteByte('\n')
		}
	}
	return b.String(), startLine, endLine, total
}

const defaultBareSliceMaxLines = 200

func parseLineRangeSpec(spec string) (string, [][2]int, error) {
	spec = strings.TrimSpace(spec)
	if spec == "" {
		return "", nil, fmt.Errorf("invalid lineRange %q (expected path, path:start-end,s2-e2, or path::Sym1,Sym2)", spec)
	}
	idx := strings.LastIndexByte(spec, ':')
	if idx < 0 {
		return spec, [][2]int{{1, defaultBareSliceMaxLines}}, nil
	}
	if idx == 0 || idx == len(spec)-1 {
		return "", nil, fmt.Errorf("invalid lineRange %q (expected path, path:start-end,s2-e2, or path::Sym1,Sym2)", spec)
	}
	p := spec[:idx]
	rest := spec[idx+1:]
	parts := strings.Split(rest, ",")
	ranges := make([][2]int, 0, len(parts))
	for _, part := range parts {
		part = strings.TrimSpace(part)
		bounds := strings.SplitN(part, "-", 2)
		if len(bounds) != 2 {
			return "", nil, fmt.Errorf("invalid range %q in %q", part, spec)
		}
		s, err1 := strconv.Atoi(strings.TrimSpace(bounds[0]))
		e, err2 := strconv.Atoi(strings.TrimSpace(bounds[1]))
		if err1 != nil || err2 != nil || s <= 0 || e < s {
			return "", nil, fmt.Errorf("invalid bounds %q in %q", part, spec)
		}
		ranges = append(ranges, [2]int{s, e})
	}
	return p, ranges, nil
}

func (r *Registry) resolve(ctx context.Context, p string) (string, string, error) {
	ws, err := r.workspaceOf(ctx)
	if err != nil {
		return "", "", err
	}
	snap := r.cfg.Snapshot()
	abs, err := security.ResolveInProject(ws.Path, p, snap.SkipJail)
	if err != nil {
		return "", "", err
	}
	return abs, security.RelOf(ws.Path, abs), nil
}

func (r *Registry) checkWriteAllowed(ctx context.Context, abs string) error {
	ws, err := r.workspaceOf(ctx)
	if err != nil {
		return err
	}
	snap := r.cfg.Snapshot()
	return security.AssertNotGitInternal(ws.Path, abs, snap.AllowRawShell && snap.ShellEnabled)
}

func (r *Registry) fileTools() []ToolDef {
	return []ToolDef{
		{
			Name:        "read_file",
			Description: "Read one UTF-8 file with line numbers (prefer read_slices for multi-file or symbol reads).",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"path":      map[string]any{"type": "string"},
					"startLine": map[string]any{"type": "integer"},
					"endLine":   map[string]any{"type": "integer"},
					"maxChars":  map[string]any{"type": "integer"},
					"spill":     map[string]any{"type": "boolean"},
				},
				"required": []string{"path"},
			},
			ReadOnly: true,
			Run: func(ctx context.Context, raw json.RawMessage) (string, error) {
				a, err := decodeArgs[struct {
					Path      string `json:"path"`
					StartLine int    `json:"startLine"`
					EndLine   int    `json:"endLine"`
					MaxChars  int    `json:"maxChars"`
					Spill     bool   `json:"spill"`
				}](raw)
				if err != nil {
					return "", err
				}
				abs, rel, err := r.resolve(ctx, a.Path)
				if err != nil {
					return "", err
				}
				text, err := readTextFile(abs)
				if err != nil {
					return "", err
				}
				budget := a.MaxChars
				if budget <= 0 {
					budget = DefaultInlineBytes
				}
				if budget > MaxSliceBytes {
					budget = MaxSliceBytes
				}
				body, s, e, total := formatLines(text, a.StartLine, a.EndLine)
				header := fmt.Sprintf("File: %s (lines %d-%d of %d)\n\n", rel, s, e, total)
				return applyInlineBudget(ctx, r, header+body, budgetOpts{
					maxBytes:     budget,
					spill:        a.Spill,
					spillTag:     "read_file",
					recoveryHint: "pass startLine/endLine, maxChars, or spill:true",
				}), nil
			},
		},
		{
			Name:        "read_slices",
			Description: "Batch outlines, symbol lookups (path::Sym1,Sym2), and line-range slices across files.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"outlines":   map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
					"lineRanges": map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "path (1-200), path:start-end, or path::Sym1,Sym2"},
					"slices": map[string]any{
						"type": "array",
						"items": map[string]any{
							"type": "object",
							"properties": map[string]any{
								"path":   map[string]any{"type": "string"},
								"ranges": map[string]any{"type": "array", "items": map[string]any{"type": "array", "items": map[string]any{"type": "integer"}}},
							},
							"required": []string{"path", "ranges"},
						},
					},
					"maxChars": map[string]any{"type": "integer"},
					"spill":    map[string]any{"type": "boolean"},
				},
			},
			ReadOnly: true,
			Run: func(ctx context.Context, raw json.RawMessage) (string, error) {
				a, err := decodeArgs[struct {
					Outlines   []string `json:"outlines"`
					LineRanges []string `json:"lineRanges"`
					Slices     []struct {
						Path   string   `json:"path"`
						Ranges [][2]int `json:"ranges"`
					} `json:"slices"`
					MaxChars int  `json:"maxChars"`
					Spill    bool `json:"spill"`
				}](raw)
				if err != nil {
					return "", err
				}
				itemCount := len(a.Outlines) + len(a.LineRanges) + len(a.Slices)
				budget := a.MaxChars
				if budget <= 0 {
					budget = defaultReadSlicesBudget(itemCount)
				}
				if budget > MaxInlineOverride {
					budget = MaxInlineOverride
				}
				var b strings.Builder
				for _, p := range a.Outlines {
					abs, rel, err := r.resolve(ctx, p)
					if err != nil {
						fmt.Fprintf(&b, "### Outline: %s\n[error] %s\n\n", p, err.Error())
						continue
					}
					text, err := readTextFile(abs)
					if err != nil {
						fmt.Fprintf(&b, "### Outline: %s\n[error] %s\n\n", rel, err.Error())
						continue
					}
					fmt.Fprintf(&b, "### Outline: %s\n%s\n\n", rel, buildOutline(rel, text))
				}
				type reqSlice struct {
					path   string
					ranges [][2]int
				}
				var all []reqSlice
				for _, s := range a.Slices {
					all = append(all, reqSlice{path: s.Path, ranges: s.Ranges})
				}
				for _, spec := range a.LineRanges {
					if symPath, symNames, ok := parseSymbolSpec(spec); ok {
						abs, rel, err := r.resolve(ctx, symPath)
						if err != nil {
							fmt.Fprintf(&b, "### Symbol: %s\n[error] %s\n\n", spec, err.Error())
							continue
						}
						text, err := readTextFile(abs)
						if err != nil {
							fmt.Fprintf(&b, "### Symbol: %s\n[error] %s\n\n", rel, err.Error())
							continue
						}
						spans := extractSymbols(rel, text)
						for _, sym := range symNames {
							matches, suggestions := resolveSymbol(spans, sym)
							if len(matches) == 0 {
								if len(suggestions) > 0 {
									fmt.Fprintf(&b, "### %s::%s\n[error] symbol not found (did you mean: %s)\n\n", rel, sym, strings.Join(suggestions, ", "))
								} else {
									fmt.Fprintf(&b, "### %s::%s\n[error] symbol not found\n\n", rel, sym)
								}
								continue
							}
							if len(matches) > 3 {
								var cands []string
								for _, m := range matches {
									cands = append(cands, fmt.Sprintf("%s@%d-%d", m.QualName, m.StartLine, m.EndLine))
								}
								fmt.Fprintf(&b, "### %s::%s\n[ambiguous] matched %d symbols: %s\n\n", rel, sym, len(matches), strings.Join(cands, ", "))
								continue
							}
							for _, m := range matches {
								body, st, en, total := formatLines(text, m.StartLine, m.EndLine)
								fmt.Fprintf(&b, "### %s::%s (L%d-%d of %d)\n%s\n\n", rel, m.QualName, st, en, total, body)
							}
						}
						continue
					}
					p, ranges, err := parseLineRangeSpec(spec)
					if err != nil {
						fmt.Fprintf(&b, "### Slice: %s\n[error] %s\n\n", spec, err.Error())
						continue
					}
					all = append(all, reqSlice{path: p, ranges: ranges})
				}
				for _, s := range all {
					abs, rel, err := r.resolve(ctx, s.path)
					if err != nil {
						fmt.Fprintf(&b, "### Slice: %s\n[error] %s\n\n", s.path, err.Error())
						continue
					}
					text, err := readTextFile(abs)
					if err != nil {
						fmt.Fprintf(&b, "### Slice: %s\n[error] %s\n\n", rel, err.Error())
						continue
					}
					for _, rg := range s.ranges {
						body, st, en, total := formatLines(text, rg[0], rg[1])
						fmt.Fprintf(&b, "### %s:%d-%d (of %d)\n%s\n\n", rel, st, en, total, body)
					}
				}
				out := strings.TrimSpace(b.String())
				if out == "" {
					out = "(no outlines or slices requested)"
				}
				return applyInlineBudget(ctx, r, out, budgetOpts{
					maxBytes:     budget,
					spill:        a.Spill,
					spillTag:     "read_slices",
					recoveryHint: "narrow ranges or pass spill:true",
					hintFn:       readSlicesNextRangeHint,
				}), nil
			},
		},
		{
			Name:        "apply_edits",
			Description: "Atomic multi-file create, overwrite, and hunk edits with optional dryRun, bestEffort, diff, and verify command.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"edits": map[string]any{
						"type": "array",
						"items": map[string]any{
							"type": "object",
							"properties": map[string]any{
								"path":      map[string]any{"type": "string"},
								"create":    map[string]any{"type": "string"},
								"overwrite": map[string]any{"type": "boolean"},
								"hunks": map[string]any{
									"type": "array",
									"items": map[string]any{
										"type": "object",
										"properties": map[string]any{
											"target":      map[string]any{"type": "string"},
											"replacement": map[string]any{"type": "string"},
											"startLine":   map[string]any{"type": "integer"},
											"endLine":     map[string]any{"type": "integer"},
											"replaceAll":  map[string]any{"type": "boolean"},
										},
										"required": []string{"target", "replacement"},
									},
								},
							},
							"required": []string{"path"},
						},
					},
					"dryRun":     map[string]any{"type": "boolean"},
					"bestEffort": map[string]any{"type": "boolean"},
					"diff":       map[string]any{"type": "boolean"},
					"verify":     map[string]any{"type": "string"},
				},
				"required": []string{"edits"},
			},
			Write:       true,
			Destructive: true,
			Run:         r.runApplyEdits,
		},
		{
			Name:        "delete_file",
			Description: "Delete a file or directory (recursive: true).",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"path":      map[string]any{"type": "string"},
					"recursive": map[string]any{"type": "boolean"},
				},
				"required": []string{"path"},
			},
			Write:       true,
			Destructive: true,
			Run: func(ctx context.Context, raw json.RawMessage) (string, error) {
				a, err := decodeArgs[struct {
					Path      string `json:"path"`
					Recursive bool   `json:"recursive"`
				}](raw)
				if err != nil {
					return "", err
				}
				abs, rel, err := r.resolve(ctx, a.Path)
				if err != nil {
					return "", err
				}
				if rel == "." {
					return "", errors.New("refusing to delete project root directory")
				}
				if err := r.checkWriteAllowed(ctx, abs); err != nil {
					return "", err
				}
				info, err := os.Lstat(abs)
				if err != nil {
					return "", err
				}
				if info.IsDir() {
					if a.Recursive {
						if err := os.RemoveAll(abs); err != nil {
							return "", err
						}
					} else if err := os.Remove(abs); err != nil {
						return "", err
					}
				} else if err := os.Remove(abs); err != nil {
					return "", err
				}
				return "Deleted " + rel, nil
			},
		},
		{
			Name:        "move_file",
			Description: "Rename or move a file or directory.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"from":      map[string]any{"type": "string"},
					"to":        map[string]any{"type": "string"},
					"overwrite": map[string]any{"type": "boolean"},
				},
				"required": []string{"from", "to"},
			},
			Write:       true,
			Destructive: true,
			Run: func(ctx context.Context, raw json.RawMessage) (string, error) {
				a, err := decodeArgs[struct {
					From      string `json:"from"`
					To        string `json:"to"`
					Overwrite bool   `json:"overwrite"`
				}](raw)
				if err != nil {
					return "", err
				}
				srcAbs, srcRel, err := r.resolve(ctx, a.From)
				if err != nil {
					return "", err
				}
				dstAbs, dstRel, err := r.resolve(ctx, a.To)
				if err != nil {
					return "", err
				}
				if srcRel == "." || dstRel == "." {
					return "", errors.New("refusing to move project root directory")
				}
				if err := r.checkWriteAllowed(ctx, srcAbs); err != nil {
					return "", err
				}
				if err := r.checkWriteAllowed(ctx, dstAbs); err != nil {
					return "", err
				}
				if !a.Overwrite {
					if _, err := os.Lstat(dstAbs); err == nil {
						return "", fmt.Errorf("destination already exists: %s (set overwrite: true)", dstRel)
					}
				}
				if err := ensureParentDir(dstAbs); err != nil {
					return "", err
				}
				if err := os.Rename(srcAbs, dstAbs); err != nil {
					return "", err
				}
				return fmt.Sprintf("Moved %s -> %s", srcRel, dstRel), nil
			},
		},
		{
			Name:        "list_directory",
			Description: "List files and folders in a directory.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"path": map[string]any{"type": "string"},
				},
			},
			ReadOnly: true,
			Run: func(ctx context.Context, raw json.RawMessage) (string, error) {
				a, err := decodeArgs[struct {
					Path string `json:"path"`
				}](raw)
				if err != nil {
					return "", err
				}
				abs, rel, err := r.resolve(ctx, a.Path)
				if err != nil {
					return "", err
				}
				entries, err := os.ReadDir(abs)
				if err != nil {
					return "", err
				}
				var lines []string
				for _, e := range entries {
					if e.IsDir() {
						lines = append(lines, "[DIR]  "+e.Name()+"/")
					} else {
						info, err := e.Info()
						size := int64(0)
						if err == nil {
							size = info.Size()
						}
						lines = append(lines, fmt.Sprintf("[FILE] %s (%d bytes)", e.Name(), size))
					}
				}
				if len(lines) == 0 {
					return "Directory: " + rel + "\n\n(empty)", nil
				}
				return "Directory: " + rel + "\n\n" + strings.Join(lines, "\n"), nil
			},
		},
		{
			Name:        "get_file_info",
			Description: "Get size, type, and mtime for a path.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"path": map[string]any{"type": "string"},
				},
				"required": []string{"path"},
			},
			ReadOnly: true,
			Run: func(ctx context.Context, raw json.RawMessage) (string, error) {
				a, err := decodeArgs[struct {
					Path string `json:"path"`
				}](raw)
				if err != nil {
					return "", err
				}
				abs, rel, err := r.resolve(ctx, a.Path)
				if err != nil {
					return "", err
				}
				st, err := os.Stat(abs)
				if err != nil {
					return "", err
				}
				kind := "file"
				if st.IsDir() {
					kind = "directory"
				}
				out, _ := json.MarshalIndent(map[string]any{
					"path":     rel,
					"type":     kind,
					"size":     st.Size(),
					"modified": st.ModTime().UTC().Format("2006-01-02T15:04:05Z07:00"),
				}, "", "  ")
				return string(out), nil
			},
		},
	}
}

type editHunk struct {
	Target      string `json:"target"`
	Replacement string `json:"replacement"`
	StartLine   int    `json:"startLine"`
	EndLine     int    `json:"endLine"`
	ReplaceAll  bool   `json:"replaceAll"`
}

type editEntry struct {
	Path      string     `json:"path"`
	Create    *string    `json:"create"`
	Overwrite bool       `json:"overwrite"`
	Hunks     []editHunk `json:"hunks"`
}

func (r *Registry) runApplyEdits(ctx context.Context, raw json.RawMessage) (string, error) {
	a, err := decodeArgs[struct {
		Edits      []editEntry `json:"edits"`
		DryRun     bool        `json:"dryRun"`
		BestEffort bool        `json:"bestEffort"`
		Diff       bool        `json:"diff"`
		Verify     string      `json:"verify"`
	}](raw)
	if err != nil {
		return "", err
	}
	if len(a.Edits) == 0 {
		return "", errors.New("edits array is empty")
	}
	type stagedWrite struct {
		abs     string
		rel     string
		perm    os.FileMode
		before  string
		existed bool
		content []byte
		summary string
	}
	var staged []stagedWrite
	var failures []string

	for _, e := range a.Edits {
		abs, rel, err := r.resolve(ctx, e.Path)
		if err != nil {
			if a.BestEffort {
				failures = append(failures, fmt.Sprintf("FAIL %s: %v", e.Path, err))
				continue
			}
			return "", err
		}
		if err := r.checkWriteAllowed(ctx, abs); err != nil {
			if a.BestEffort {
				failures = append(failures, fmt.Sprintf("FAIL %s: %v", rel, err))
				continue
			}
			return "", err
		}
		if e.Create != nil && len(e.Hunks) > 0 {
			err := errors.New("specify either create or hunks, not both")
			if a.BestEffort {
				failures = append(failures, fmt.Sprintf("FAIL %s: %v", rel, err))
				continue
			}
			return "", err
		}
		if e.Create != nil {
			targetAbs, perm, existed := resolveWriteTarget(abs)
			before := ""
			if existed {
				if !e.Overwrite {
					err := errors.New("file already exists (set overwrite: true to replace)")
					if a.BestEffort {
						failures = append(failures, fmt.Sprintf("FAIL %s: %v", rel, err))
						continue
					}
					return "", err
				}
				if prev, rerr := readTextFile(targetAbs); rerr == nil {
					before = prev
				}
			}
			staged = append(staged, stagedWrite{
				abs:     targetAbs,
				rel:     rel,
				perm:    perm,
				before:  before,
				existed: existed,
				content: []byte(*e.Create),
				summary: fmt.Sprintf("CREATE %s (%d bytes)", rel, len(*e.Create)),
			})
			continue
		}
		if len(e.Hunks) == 0 {
			err := errors.New("no create content or hunks provided")
			if a.BestEffort {
				failures = append(failures, fmt.Sprintf("FAIL %s: %v", rel, err))
				continue
			}
			return "", err
		}
		targetAbs, perm, _ := resolveWriteTarget(abs)
		orig, err := readTextFile(targetAbs)
		if err != nil {
			if a.BestEffort {
				failures = append(failures, fmt.Sprintf("FAIL %s: %v", rel, err))
				continue
			}
			return "", err
		}
		updated, err := applyHunks(orig, e.Hunks)
		if err != nil {
			if a.BestEffort {
				failures = append(failures, fmt.Sprintf("FAIL %s: %v", rel, err))
				continue
			}
			return "", fmt.Errorf("%s: %w", rel, err)
		}
		staged = append(staged, stagedWrite{
			abs:     targetAbs,
			rel:     rel,
			perm:    perm,
			before:  orig,
			existed: true,
			content: []byte(updated),
			summary: fmt.Sprintf("EDIT %s (%d hunks)", rel, len(e.Hunks)),
		})
	}

	var report []string
	if a.DryRun {
		report = append(report, "Dry run (no files written):")
		for _, s := range staged {
			report = append(report, "  "+s.summary)
			if a.Diff {
				report = append(report, buildCompactDiff(s.rel, s.before, string(s.content), s.existed, 2))
			}
		}
	} else {
		var written []editedFile
		for _, s := range staged {
			if err := config.WriteFileAtomic(s.abs, s.content, s.perm); err != nil {
				failures = append(failures, fmt.Sprintf("FAIL %s: %v", s.rel, err))
				if !a.BestEffort {
					return strings.Join(append(report, failures...), "\n"), err
				}
				continue
			}
			written = append(written, editedFile{abs: s.abs, rel: s.rel, content: s.content})
			report = append(report, "OK   "+s.summary)
			if a.Diff {
				report = append(report, buildCompactDiff(s.rel, s.before, string(s.content), s.existed, 2))
			}
		}
		if diag := r.collectPostEditDiagnostics(ctx, written); diag != "" {
			report = append(report, diag)
		}
	}
	report = append(report, failures...)

	if strings.TrimSpace(a.Verify) != "" && !a.DryRun {
		snap := r.cfg.Snapshot()
		if !snap.ShellEnabled {
			report = append(report, "VERIFY skipped: shell is disabled in mcp-gate dashboard")
		} else {
			res, err := r.execSingleCommand(ctx, a.Verify, 45_000)
			if err != nil {
				report = append(report, fmt.Sprintf("VERIFY ERROR: %v", err))
			} else {
				report = append(report, fmt.Sprintf("VERIFY (exit %d):\n%s", res.ExitCode, foldHeadTailCtx(ctx, res.Output, 4000, 0.25)))
			}
		}
	}
	if len(failures) > 0 && len(staged) == 0 {
		return strings.Join(report, "\n"), errors.New("all edits failed")
	}
	return strings.Join(report, "\n"), nil
}

func ensureParentDir(abs string) error {
	return os.MkdirAll(filepath.Dir(abs), 0o755)
}

func buildCompactDiff(rel, before, after string, existed bool, ctxLines int) string {
	return buildMultiHunkDiff(rel, before, after, existed, ctxLines)
}

// readSlicesNextRangeHint inspects the kept prefix of a truncated read_slices
// response and returns an exact continuation range (e.g. "next: a.go:121-400")
// when cut inside a numbered line-range section.
func readSlicesNextRangeHint(kept string) string {
	lines := strings.Split(strings.TrimRight(kept, "\n"), "\n")
	lastLineNum := 0
	for i := len(lines) - 1; i >= 0; i-- {
		line := lines[i]
		if strings.HasPrefix(line, "### ") {
			spec := strings.TrimPrefix(line, "### ")
			// Expect: "<path>:<start>-<end> (of <total>)"
			if idx := strings.Index(spec, " (of "); idx > 0 {
				spec = spec[:idx]
			}
			colon := strings.LastIndexByte(spec, ':')
			if colon <= 0 {
				return ""
			}
			path := spec[:colon]
			rangePart := spec[colon+1:]
			_, endStr, ok := strings.Cut(rangePart, "-")
			if !ok {
				return ""
			}
			endNum, err := strconv.Atoi(strings.TrimSpace(endStr))
			if err != nil || lastLineNum <= 0 || lastLineNum >= endNum {
				return ""
			}
			return fmt.Sprintf("next: %s:%d-%d or pass spill:true", path, lastLineNum+1, endNum)
		}
		if lastLineNum == 0 {
			if bar := strings.Index(line, " | "); bar > 0 {
				if n, err := strconv.Atoi(strings.TrimSpace(line[:bar])); err == nil && n > 0 {
					lastLineNum = n
				}
			}
		}
	}
	return ""
}
