package tools

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"mcp-gate/internal/config"
	"mcp-gate/internal/security"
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
	for i := startLine; i <= endLine; i++ {
		fmt.Fprintf(&b, "%4d | %s\n", i, lines[i-1])
	}
	return strings.TrimSuffix(b.String(), "\n"), startLine, endLine, total
}

func parseLineRangeSpec(spec string) (string, [][2]int, error) {
	spec = strings.TrimSpace(spec)
	idx := strings.LastIndexByte(spec, ':')
	if idx <= 0 || idx == len(spec)-1 {
		return "", nil, fmt.Errorf("invalid lineRange %q (expected path:start-end,s2-e2)", spec)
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
			Description: "Read a UTF-8 text file (optionally bounded by startLine/endLine) with line numbers.",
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
			Name:        "read_files",
			Description: "Read several UTF-8 text files at once.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"paths":    map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
					"maxChars": map[string]any{"type": "integer"},
					"spill":    map[string]any{"type": "boolean"},
				},
				"required": []string{"paths"},
			},
			ReadOnly: true,
			Run: func(ctx context.Context, raw json.RawMessage) (string, error) {
				a, err := decodeArgs[struct {
					Paths    []string `json:"paths"`
					MaxChars int      `json:"maxChars"`
					Spill    bool     `json:"spill"`
				}](raw)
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
				var b strings.Builder
				for i, p := range a.Paths {
					if i > 0 {
						b.WriteString("\n\n")
					}
					abs, rel, err := r.resolve(ctx, p)
					if err != nil {
						fmt.Fprintf(&b, "===== %s =====\n[error] %s", p, err.Error())
						continue
					}
					text, err := readTextFile(abs)
					if err != nil {
						fmt.Fprintf(&b, "===== %s =====\n[error] %s", rel, err.Error())
						continue
					}
					fmt.Fprintf(&b, "===== %s =====\n%s", rel, text)
				}
				return applyInlineBudget(ctx, r, b.String(), budgetOpts{
					maxBytes:     budget,
					spill:        a.Spill,
					spillTag:     "read_files",
					recoveryHint: "use read_slices, maxChars, or spill:true",
				}), nil
			},
		},
		{
			Name:        "read_slices",
			Description: "Batch symbol outlines, symbol lookups (path::Symbol), and small line-range slices across multiple files in one call (agy-fast style).",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"outlines":   map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
					"lineRanges": map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "Entries formatted as path:start-end,s2-e2 or path::Sym1,Sym2"},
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
				budget := a.MaxChars
				if budget <= 0 {
					budget = DefaultInlineBytes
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
				}), nil
			},
		},
		{
			Name:        "write_file",
			Description: "Atomically create or overwrite a UTF-8 text file in the project folder.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"path":    map[string]any{"type": "string"},
					"content": map[string]any{"type": "string"},
				},
				"required": []string{"path", "content"},
			},
			Write:       true,
			Destructive: true,
			Run: func(ctx context.Context, raw json.RawMessage) (string, error) {
				a, err := decodeArgs[struct {
					Path    string `json:"path"`
					Content string `json:"content"`
				}](raw)
				if err != nil {
					return "", err
				}
				abs, rel, err := r.resolve(ctx, a.Path)
				if err != nil {
					return "", err
				}
				if err := r.checkWriteAllowed(ctx, abs); err != nil {
					return "", err
				}
				if err := config.WriteFileAtomic(abs, []byte(a.Content), 0o644); err != nil {
					return "", err
				}
				return fmt.Sprintf("Wrote %s (%d bytes)", rel, len(a.Content)), nil
			},
		},
		{
			Name:        "write_files",
			Description: "Create or overwrite multiple text files in one call.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"files": map[string]any{
						"type": "array",
						"items": map[string]any{
							"type": "object",
							"properties": map[string]any{
								"path":    map[string]any{"type": "string"},
								"content": map[string]any{"type": "string"},
							},
							"required": []string{"path", "content"},
						},
					},
				},
				"required": []string{"files"},
			},
			Write:       true,
			Destructive: true,
			Run: func(ctx context.Context, raw json.RawMessage) (string, error) {
				a, err := decodeArgs[struct {
					Files []struct {
						Path    string `json:"path"`
						Content string `json:"content"`
					} `json:"files"`
				}](raw)
				if err != nil {
					return "", err
				}
				var out []string
				for _, f := range a.Files {
					abs, rel, err := r.resolve(ctx, f.Path)
					if err != nil {
						return "", err
					}
					if err := r.checkWriteAllowed(ctx, abs); err != nil {
						return "", err
					}
					if err := config.WriteFileAtomic(abs, []byte(f.Content), 0o644); err != nil {
						return "", err
					}
					out = append(out, fmt.Sprintf("Wrote %s (%d bytes)", rel, len(f.Content)))
				}
				return strings.Join(out, "\n"), nil
			},
		},
		{
			Name:        "edit_file",
			Description: "Replace an exact unique text snippet in a file.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"path":     map[string]any{"type": "string"},
					"old_text": map[string]any{"type": "string"},
					"new_text": map[string]any{"type": "string"},
				},
				"required": []string{"path", "old_text", "new_text"},
			},
			Write: true,
			Run: func(ctx context.Context, raw json.RawMessage) (string, error) {
				a, err := decodeArgs[struct {
					Path    string `json:"path"`
					OldText string `json:"old_text"`
					NewText string `json:"new_text"`
				}](raw)
				if err != nil {
					return "", err
				}
				abs, rel, err := r.resolve(ctx, a.Path)
				if err != nil {
					return "", err
				}
				if err := r.checkWriteAllowed(ctx, abs); err != nil {
					return "", err
				}
				text, err := readTextFile(abs)
				if err != nil {
					return "", err
				}
				first := strings.Index(text, a.OldText)
				if first < 0 {
					return "", errors.New("old_text not found")
				}
				if strings.Index(text[first+len(a.OldText):], a.OldText) >= 0 && a.OldText != "" {
					return "", errors.New("old_text is not unique")
				}
				updated := text[:first] + a.NewText + text[first+len(a.OldText):]
				if err := config.WriteFileAtomic(abs, []byte(updated), 0o644); err != nil {
					return "", err
				}
				return "Edited " + rel, nil
			},
		},
		{
			Name:        "apply_edits",
			Description: "Preferred write tool. Atomic multi-file edits supporting hunks (with optional startLine/endLine/replaceAll), create/overwrite, dryRun, bestEffort, diff (±2 context lines), and optional verify command (requires Shell enabled).",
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
			Description: "Delete a file (or directory with recursive: true) inside the project folder.",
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
			Description: "Rename or move a file or directory inside the project folder.",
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
			Description: "List files and folders inside a project directory.",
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
			Description: "Get metadata (size, type, timestamps) for a file or folder.",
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
			existed := false
			before := ""
			if _, statErr := os.Stat(abs); statErr == nil {
				if !e.Overwrite {
					err := errors.New("file already exists (set overwrite: true to replace)")
					if a.BestEffort {
						failures = append(failures, fmt.Sprintf("FAIL %s: %v", rel, err))
						continue
					}
					return "", err
				}
				existed = true
				if prev, rerr := readTextFile(abs); rerr == nil {
					before = prev
				}
			}
			staged = append(staged, stagedWrite{
				abs:     abs,
				rel:     rel,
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
		orig, err := readTextFile(abs)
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
			abs:     abs,
			rel:     rel,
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
		for _, s := range staged {
			if err := config.WriteFileAtomic(s.abs, s.content, 0o644); err != nil {
				failures = append(failures, fmt.Sprintf("FAIL %s: %v", s.rel, err))
				if !a.BestEffort {
					return strings.Join(append(report, failures...), "\n"), err
				}
				continue
			}
			report = append(report, "OK   "+s.summary)
			if a.Diff {
				report = append(report, buildCompactDiff(s.rel, s.before, string(s.content), s.existed, 2))
			}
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

func applyHunks(content string, hunks []editHunk) (string, error) {
	cur := content
	for i, h := range hunks {
		if h.Target == "" {
			return "", fmt.Errorf("hunk %d: target is empty", i+1)
		}
		if h.StartLine > 0 || h.EndLine > 0 {
			lines := strings.Split(cur, "\n")
			s := h.StartLine
			if s <= 0 {
				s = 1
			}
			e := h.EndLine
			if e <= 0 || e > len(lines) {
				e = len(lines)
			}
			if s > len(lines) || e < s {
				return "", fmt.Errorf("hunk %d: invalid line range %d-%d (file has %d lines)", i+1, s, e, len(lines))
			}
			prefix := ""
			if s > 1 {
				prefix = strings.Join(lines[:s-1], "\n") + "\n"
			}
			window := strings.Join(lines[s-1:e], "\n")
			suffix := ""
			if e < len(lines) {
				suffix = "\n" + strings.Join(lines[e:], "\n")
			}
			replaced, err := replaceOneOrAll(window, h.Target, h.Replacement, h.ReplaceAll, i+1)
			if err != nil {
				// Auto-recover if target is unique in full file (drift tolerance).
				if !h.ReplaceAll && strings.Count(cur, h.Target) == 1 {
					cur = strings.Replace(cur, h.Target, h.Replacement, 1)
					continue
				}
				return "", err
			}
			cur = prefix + replaced + suffix
		} else {
			replaced, err := replaceOneOrAll(cur, h.Target, h.Replacement, h.ReplaceAll, i+1)
			if err != nil {
				return "", err
			}
			cur = replaced
		}
	}
	return cur, nil
}

func replaceOneOrAll(haystack, target, replacement string, all bool, idx int) (string, error) {
	count := strings.Count(haystack, target)
	if count == 0 {
		return "", fmt.Errorf("hunk %d: target not found", idx)
	}
	if !all && count > 1 {
		return "", fmt.Errorf("hunk %d: target matched %d times (add startLine/endLine or replaceAll: true)", idx, count)
	}
	if all {
		return strings.ReplaceAll(haystack, target, replacement), nil
	}
	return strings.Replace(haystack, target, replacement, 1), nil
}

func ensureParentDir(abs string) error {
	return os.MkdirAll(filepath.Dir(abs), 0o755)
}

func buildCompactDiff(rel, before, after string, existed bool, ctxLines int) string {
	if !existed {
		lines := strings.Split(after, "\n")
		limit := len(lines)
		if limit > 20 {
			limit = 20
		}
		var b strings.Builder
		fmt.Fprintf(&b, "--- /dev/null\n+++ %s\n@@ -0,0 +1,%d @@\n", rel, len(lines))
		for i := 0; i < limit; i++ {
			b.WriteByte('+')
			b.WriteString(lines[i])
			b.WriteByte('\n')
		}
		if len(lines) > limit {
			fmt.Fprintf(&b, "... (+%d more lines)\n", len(lines)-limit)
		}
		return strings.TrimSuffix(b.String(), "\n")
	}
	if before == after {
		return "(no content change)"
	}
	oldLines := strings.Split(before, "\n")
	newLines := strings.Split(after, "\n")
	// Trim common prefix and suffix for compact single-block or focused diff output.
	prefix := 0
	for prefix < len(oldLines) && prefix < len(newLines) && oldLines[prefix] == newLines[prefix] {
		prefix++
	}
	oldEnd := len(oldLines)
	newEnd := len(newLines)
	for oldEnd > prefix && newEnd > prefix && oldLines[oldEnd-1] == newLines[newEnd-1] {
		oldEnd--
		newEnd--
	}
	start := prefix - ctxLines
	if start < 0 {
		start = 0
	}
	oStop := oldEnd + ctxLines
	if oStop > len(oldLines) {
		oStop = len(oldLines)
	}
	nStop := newEnd + ctxLines
	if nStop > len(newLines) {
		nStop = len(newLines)
	}
	var b strings.Builder
	fmt.Fprintf(&b, "--- %s\n+++ %s\n@@ -%d,%d +%d,%d @@\n", rel, rel, start+1, oStop-start, start+1, nStop-start)
	for i := start; i < prefix; i++ {
		b.WriteByte(' ')
		b.WriteString(oldLines[i])
		b.WriteByte('\n')
	}
	maxEmit := 40
	emitted := 0
	for i := prefix; i < oldEnd; i++ {
		if emitted >= maxEmit {
			fmt.Fprintf(&b, "... (-%d more removed lines)\n", oldEnd-i)
			break
		}
		b.WriteByte('-')
		b.WriteString(oldLines[i])
		b.WriteByte('\n')
		emitted++
	}
	emitted = 0
	for i := prefix; i < newEnd; i++ {
		if emitted >= maxEmit {
			fmt.Fprintf(&b, "... (+%d more added lines)\n", newEnd-i)
			break
		}
		b.WriteByte('+')
		b.WriteString(newLines[i])
		b.WriteByte('\n')
		emitted++
	}
	for i := oldEnd; i < oStop; i++ {
		b.WriteByte(' ')
		b.WriteString(oldLines[i])
		b.WriteByte('\n')
	}
	return strings.TrimSuffix(b.String(), "\n")
}
