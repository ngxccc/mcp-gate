package tools

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"mcp-gate/internal/security"
)

var skipDirs = map[string]bool{
	"node_modules": true, ".git": true, ".next": true, "dist": true,
	"build": true, "__pycache__": true, "target": true, ".venv": true,
}

var validFileTypeRe = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,16}$`)

var fileTypeExtMap = map[string][]string{
	"go":     {".go"},
	"ts":     {".ts", ".tsx", ".mts", ".cts"},
	"js":     {".js", ".jsx", ".mjs", ".cjs"},
	"py":     {".py", ".pyi"},
	"rs":     {".rs"},
	"rust":   {".rs"},
	"md":     {".md", ".markdown"},
	"json":   {".json"},
	"yaml":   {".yaml", ".yml"},
	"yml":    {".yaml", ".yml"},
	"html":   {".html", ".htm"},
	"css":    {".css"},
	"scss":   {".scss", ".sass"},
	"sh":     {".sh", ".bash", ".zsh"},
	"sql":    {".sql"},
	"toml":   {".toml"},
	"xml":    {".xml"},
	"c":      {".c", ".h"},
	"cpp":    {".cpp", ".cc", ".cxx", ".hpp", ".hh", ".h"},
	"java":   {".java"},
	"kt":     {".kt", ".kts"},
	"rb":     {".rb"},
	"php":    {".php"},
	"swift":  {".swift"},
	"vue":    {".vue"},
	"svelte": {".svelte"},
}

func resolveFileTypeExts(ft string) ([]string, error) {
	ft = strings.TrimSpace(ft)
	if ft == "" {
		return nil, nil
	}
	if !validFileTypeRe.MatchString(ft) {
		return nil, fmt.Errorf("invalid fileType %q (must match [a-zA-Z0-9_-]{1,16})", ft)
	}
	low := strings.ToLower(ft)
	if exts, ok := fileTypeExtMap[low]; ok {
		return exts, nil
	}
	return []string{"." + low}, nil
}

func matchesFileType(rel string, exts []string) bool {
	if len(exts) == 0 {
		return true
	}
	ext := strings.ToLower(filepath.Ext(rel))
	for _, want := range exts {
		if ext == want {
			return true
		}
	}
	return false
}

func sortFilesByMtimeDesc(files []string) {
	type fileMtime struct {
		path string
		mod  time.Time
	}
	items := make([]fileMtime, len(files))
	for i, f := range files {
		var mod time.Time
		if info, err := os.Stat(f); err == nil {
			mod = info.ModTime()
		}
		items[i] = fileMtime{path: f, mod: mod}
	}
	slices.SortFunc(items, func(a, b fileMtime) int {
		if a.mod.After(b.mod) {
			return -1
		}
		if a.mod.Before(b.mod) {
			return 1
		}
		return strings.Compare(a.path, b.path)
	})
	for i, it := range items {
		files[i] = it.path
	}
}

type searchQuery struct {
	Type          string `json:"type"` // text | regex | glob | fuzzy | git
	Pattern       string `json:"pattern"`
	Path          string `json:"path"`
	Glob          string `json:"glob"`
	FileType      string `json:"fileType"`
	SortBy        string `json:"sortBy"` // path | mtime
	CaseSensitive *bool  `json:"caseSensitive"`
	ContextLines  int    `json:"contextLines"`
	OutputMode    string `json:"outputMode"` // content | files_with_matches | count
	MaxResults    int    `json:"maxResults"`
}

func (r *Registry) searchTools() []ToolDef {
	return []ToolDef{
		{
			Name:        "search_files",
			Description: "Search file contents for a literal text query across the project (skips node_modules/.git and binary files).",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"query": map[string]any{"type": "string"},
					"path":  map[string]any{"type": "string"},
				},
				"required": []string{"query"},
			},
			ReadOnly: true,
			Run: func(ctx context.Context, raw json.RawMessage) (string, error) {
				a, err := decodeArgs[struct {
					Query string `json:"query"`
					Path  string `json:"path"`
				}](raw)
				if err != nil {
					return "", err
				}
				cs := true
				return r.runOneSearch(ctx, searchQuery{
					Type:          "text",
					Pattern:       a.Query,
					Path:          a.Path,
					CaseSensitive: &cs,
					OutputMode:    "content",
					MaxResults:    200,
				})
			},
		},
		{
			Name:        "batch_search",
			Description: "Preferred search tool. Run multiple parallel searches in one call (text, regex, glob, fuzzy, or read-only git). Supports contextLines (0-10), respects .gitignore via rg/fd when installed, and caps output size.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"queries": map[string]any{
						"type": "array",
						"items": map[string]any{
							"type": "object",
							"properties": map[string]any{
								"type":          map[string]any{"type": "string", "enum": []string{"text", "regex", "glob", "fuzzy", "git"}},
								"pattern":       map[string]any{"type": "string"},
								"path":          map[string]any{"type": "string"},
								"glob":          map[string]any{"type": "string"},
								"fileType":      map[string]any{"type": "string"},
								"sortBy":        map[string]any{"type": "string", "enum": []string{"path", "mtime"}},
								"caseSensitive": map[string]any{"type": "boolean"},
								"contextLines":  map[string]any{"type": "integer"},
								"outputMode":    map[string]any{"type": "string", "enum": []string{"content", "files_with_matches", "count"}},
								"maxResults":    map[string]any{"type": "integer"},
							},
							"required": []string{"type", "pattern"},
						},
					},
					"maxChars": map[string]any{"type": "integer"},
					"spill":    map[string]any{"type": "boolean"},
				},
				"required": []string{"queries"},
			},
			ReadOnly: true,
			Run: func(ctx context.Context, raw json.RawMessage) (string, error) {
				a, err := decodeArgs[struct {
					Queries  []searchQuery `json:"queries"`
					MaxChars int           `json:"maxChars"`
					Spill    bool          `json:"spill"`
				}](raw)
				if err != nil {
					return "", err
				}
				if len(a.Queries) == 0 {
					return "(no queries)", nil
				}
				if len(a.Queries) > 20 {
					a.Queries = a.Queries[:20]
				}
				budget := a.MaxChars
				if budget <= 0 {
					budget = DefaultInlineBytes
				}
				if budget > MaxInlineOverride {
					budget = MaxInlineOverride
				}

				results := make([]string, len(a.Queries))
				var wg sync.WaitGroup
				sem := make(chan struct{}, 6)
				for i, q := range a.Queries {
					wg.Add(1)
					go func(idx int, query searchQuery) {
						defer wg.Done()
						sem <- struct{}{}
						defer func() { <-sem }()
						out, err := r.runOneSearch(ctx, query)
						if err != nil {
							results[idx] = fmt.Sprintf("### [%d] %s %q\n[error] %s", idx+1, query.Type, query.Pattern, err.Error())
							return
						}
						results[idx] = fmt.Sprintf("### [%d] %s %q\n%s", idx+1, query.Type, query.Pattern, out)
					}(i, q)
				}
				wg.Wait()
				return applyInlineBudget(ctx, r, strings.Join(results, "\n\n"), budgetOpts{
					maxBytes:     budget,
					spill:        a.Spill,
					spillTag:     "batch_search",
					recoveryHint: "narrow queries or pass spill:true",
				}), nil
			},
		},
	}
}

func (r *Registry) runOneSearch(ctx context.Context, q searchQuery) (string, error) {
	maxRes := q.MaxResults
	if maxRes <= 0 {
		maxRes = 40
	}
	if maxRes > 200 {
		maxRes = 200
	}
	caseSensitive := true
	if q.CaseSensitive != nil {
		caseSensitive = *q.CaseSensitive
	}

	if q.SortBy != "" && q.SortBy != "path" && q.SortBy != "mtime" {
		return "", fmt.Errorf("unknown sortBy %q (expected path or mtime)", q.SortBy)
	}
	exts, err := resolveFileTypeExts(q.FileType)
	if err != nil {
		return "", err
	}

	switch q.Type {
	case "git":
		return r.runReadOnlyGitQuery(ctx, q.Pattern)
	case "glob":
		base, _, err := r.resolve(ctx, q.Path)
		if err != nil {
			return "", err
		}
		return r.runGlobSearch(ctx, base, q.Pattern, exts, q.SortBy, maxRes)
	case "fuzzy":
		base, _, err := r.resolve(ctx, q.Path)
		if err != nil {
			return "", err
		}
		return r.runFuzzySearch(ctx, base, q.Pattern, exts, maxRes)
	case "text", "regex":
		base, _, err := r.resolve(ctx, q.Path)
		if err != nil {
			return "", err
		}
		if rgPath, err := exec.LookPath("rg"); err == nil {
			return r.runRipgrep(ctx, rgPath, base, q, exts, caseSensitive, maxRes)
		}
		return r.runGoSearch(ctx, base, q, exts, caseSensitive, maxRes)
	default:
		return "", fmt.Errorf("unknown search type %q (expected text, regex, glob, fuzzy, or git)", q.Type)
	}
}

func (r *Registry) runRipgrep(ctx context.Context, rgPath, base string, q searchQuery, exts []string, caseSensitive bool, maxRes int) (string, error) {
	ws, err := r.workspaceOf(ctx)
	if err != nil {
		return "", err
	}
	args := []string{"--no-config", "--no-heading", "--color=never"}
	if q.Type == "text" {
		args = append(args, "--fixed-strings")
	}
	if !caseSensitive {
		args = append(args, "--ignore-case")
	}
	switch q.OutputMode {
	case "files_with_matches":
		args = append(args, "--files-with-matches")
	case "count":
		args = append(args, "--count")
	default:
		args = append(args, "--line-number")
	}
	if q.Glob != "" {
		args = append(args, "--glob", q.Glob)
	}
	for _, ext := range exts {
		args = append(args, "--glob", "*"+ext)
	}
	if q.SortBy == "mtime" {
		args = append(args, "--sortr=modified")
	}
	if q.ContextLines > 0 && q.OutputMode != "files_with_matches" && q.OutputMode != "count" {
		cl := q.ContextLines
		if cl > 10 {
			cl = 10
		}
		args = append(args, "-C", fmt.Sprintf("%d", cl))
	}
	args = append(args, "--max-filesize", "2M", "--", q.Pattern, base)

	cctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	cmd := exec.CommandContext(cctx, rgPath, args...)
	cmd.Dir = ws.Path
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err = cmd.Run()
	if err != nil {
		if exitErr, ok := err.(*exec.ExitError); ok && exitErr.ExitCode() == 1 {
			return "No matches.", nil
		}
		if stderr.Len() > 0 {
			return "", fmt.Errorf("rg: %s", strings.TrimSpace(stderr.String()))
		}
		return "", err
	}
	lines := strings.Split(strings.TrimSpace(stdout.String()), "\n")
	if len(lines) == 0 || (len(lines) == 1 && lines[0] == "") {
		return "No matches.", nil
	}
	rootPrefix := ws.Path + string(filepath.Separator)
	var out []string
	for _, l := range lines {
		l = strings.TrimPrefix(l, rootPrefix)
		if len(l) > 260 {
			l = l[:260] + "…"
		}
		out = append(out, l)
		if len(out) >= maxRes {
			out = append(out, fmt.Sprintf("... (capped at %d results)", maxRes))
			break
		}
	}
	return strings.Join(out, "\n"), nil
}

func (r *Registry) runGoSearch(ctx context.Context, base string, q searchQuery, exts []string, caseSensitive bool, maxRes int) (string, error) {
	ws, err := r.workspaceOf(ctx)
	if err != nil {
		return "", err
	}
	var re *regexp.Regexp
	if q.Type == "regex" {
		pat := q.Pattern
		if !caseSensitive {
			pat = "(?i)" + pat
		}
		var err error
		re, err = regexp.Compile(pat)
		if err != nil {
			return "", fmt.Errorf("invalid regex: %w", err)
		}
	}
	needle := q.Pattern
	if !caseSensitive {
		needle = strings.ToLower(needle)
	}
	files := listProjectFiles(ctx, base, 5000)
	if q.SortBy == "mtime" {
		sortFilesByMtimeDesc(files)
	}
	var hits []string
	for _, f := range files {
		rel := security.RelOf(ws.Path, f)
		if !matchesFileType(rel, exts) {
			continue
		}
		if q.Glob != "" && !matchGlob(rel, q.Glob) {
			continue
		}
		info, err := os.Stat(f)
		if err != nil || info.Size() > 2*1024*1024 {
			continue
		}
		text, err := readTextFile(f)
		if err != nil {
			continue
		}
		lines := strings.Split(text, "\n")
		count := 0
		for i, line := range lines {
			matched := false
			if re != nil {
				matched = re.MatchString(line)
			} else if caseSensitive {
				matched = strings.Contains(line, needle)
			} else {
				matched = strings.Contains(strings.ToLower(line), needle)
			}
			if !matched {
				continue
			}
			count++
			if q.OutputMode == "files_with_matches" {
				hits = append(hits, rel)
				break
			}
			if q.OutputMode != "count" {
				if q.ContextLines > 0 {
					cl := q.ContextLines
					if cl > 10 {
						cl = 10
					}
					st := i - cl
					if st < 0 {
						st = 0
					}
					en := i + cl
					if en >= len(lines) {
						en = len(lines) - 1
					}
					for k := st; k <= en; k++ {
						sep := "-"
						if k == i {
							sep = ":"
						}
						hits = append(hits, fmt.Sprintf("%s%s%d%s %s", rel, sep, k+1, sep, truncateRunes(strings.TrimSpace(lines[k]), 200)))
					}
					hits = append(hits, "--")
				} else {
					hits = append(hits, fmt.Sprintf("%s:%d: %s", rel, i+1, truncateRunes(strings.TrimSpace(line), 200)))
				}
				if len(hits) >= maxRes {
					return strings.Join(hits, "\n"), nil
				}
			}
		}
		if q.OutputMode == "count" && count > 0 {
			hits = append(hits, fmt.Sprintf("%s:%d", rel, count))
		}
		if len(hits) >= maxRes {
			break
		}
	}
	if len(hits) == 0 {
		return "No matches.", nil
	}
	return strings.Join(hits, "\n"), nil
}

func (r *Registry) runGlobSearch(ctx context.Context, base, pattern string, exts []string, sortBy string, maxRes int) (string, error) {
	ws, err := r.workspaceOf(ctx)
	if err != nil {
		return "", err
	}
	files := listProjectFiles(ctx, base, 10000)
	if sortBy == "mtime" {
		sortFilesByMtimeDesc(files)
	}
	var hits []string
	for _, f := range files {
		rel := security.RelOf(ws.Path, f)
		if !matchesFileType(rel, exts) {
			continue
		}
		if matchGlob(rel, pattern) || matchGlob(filepath.Base(rel), pattern) {
			hits = append(hits, rel)
			if len(hits) >= maxRes {
				break
			}
		}
	}
	if len(hits) == 0 {
		return "No matches.", nil
	}
	return strings.Join(hits, "\n"), nil
}

func (r *Registry) runFuzzySearch(ctx context.Context, base, pattern string, exts []string, maxRes int) (string, error) {
	ws, err := r.workspaceOf(ctx)
	if err != nil {
		return "", err
	}
	needle := strings.ToLower(strings.TrimSpace(pattern))
	if needle == "" {
		return "No matches.", nil
	}
	type scored struct {
		rel   string
		score int
	}
	var matches []scored
	for _, f := range listProjectFiles(ctx, base, 10000) {
		rel := security.RelOf(ws.Path, f)
		if !matchesFileType(rel, exts) {
			continue
		}
		s := fuzzyScore(strings.ToLower(rel), strings.ToLower(filepath.Base(rel)), needle)
		if s > 0 {
			matches = append(matches, scored{rel: rel, score: s})
		}
	}
	sort.Slice(matches, func(i, j int) bool {
		if matches[i].score != matches[j].score {
			return matches[i].score > matches[j].score
		}
		return matches[i].rel < matches[j].rel
	})
	if len(matches) == 0 {
		return "No matches.", nil
	}
	if len(matches) > maxRes {
		matches = matches[:maxRes]
	}
	out := make([]string, len(matches))
	for i, m := range matches {
		out[i] = m.rel
	}
	return strings.Join(out, "\n"), nil
}

func fuzzyScore(full, base, needle string) int {
	if strings.Contains(base, needle) {
		return 1000 - len(base)
	}
	if strings.Contains(full, needle) {
		return 500 - len(full)
	}
	ni := 0
	for i := 0; i < len(full) && ni < len(needle); i++ {
		if full[i] == needle[ni] {
			ni++
		}
	}
	if ni == len(needle) {
		return 200 - len(full)
	}
	return 0
}

func listProjectFiles(ctx context.Context, base string, limit int) []string {
	if fdPath, err := exec.LookPath("fd"); err == nil {
		cctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		cmd := exec.CommandContext(cctx, fdPath, "--color=never", "--type", "f", ".", base)
		var out bytes.Buffer
		cmd.Stdout = &out
		if cmd.Run() == nil {
			raw := strings.TrimSpace(out.String())
			if raw != "" {
				lines := strings.Split(raw, "\n")
				if len(lines) > limit {
					lines = lines[:limit]
				}
				return lines
			}
		}
	}
	return walkProjectFiles(base, limit)
}

func walkProjectFiles(base string, limit int) []string {
	var out []string
	info, err := os.Stat(base)
	if err != nil {
		return out
	}
	if !info.IsDir() {
		return []string{base}
	}
	_ = filepath.WalkDir(base, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() {
			if path != base && skipDirs[d.Name()] {
				return filepath.SkipDir
			}
			return nil
		}
		if d.Type().IsRegular() {
			out = append(out, path)
			if len(out) >= limit {
				return fs.SkipAll
			}
		}
		return nil
	})
	return out
}

func matchGlob(rel, pattern string) bool {
	rel = filepath.ToSlash(rel)
	for _, expanded := range expandBraces(pattern) {
		if globToRegex(expanded).MatchString(rel) {
			return true
		}
	}
	return false
}

func expandBraces(pat string) []string {
	open := strings.IndexByte(pat, '{')
	close := strings.IndexByte(pat, '}')
	if open < 0 || close < open {
		return []string{pat}
	}
	prefix := pat[:open]
	suffix := pat[close+1:]
	parts := strings.Split(pat[open+1:close], ",")
	var out []string
	for _, p := range parts {
		out = append(out, expandBraces(prefix+p+suffix)...)
	}
	return out
}

func globToRegex(glob string) *regexp.Regexp {
	var b strings.Builder
	b.WriteString("^")
	for i := 0; i < len(glob); i++ {
		c := glob[i]
		switch c {
		case '*':
			if i+1 < len(glob) && glob[i+1] == '*' {
				if i+2 < len(glob) && glob[i+2] == '/' {
					b.WriteString("(?:.*/)?")
					i += 2
				} else {
					b.WriteString(".*")
					i++
				}
			} else {
				b.WriteString("[^/]*")
			}
		case '?':
			b.WriteString("[^/]")
		case '.', '+', '(', ')', '|', '^', '$', '[', ']', '\\':
			b.WriteByte('\\')
			b.WriteByte(c)
		default:
			b.WriteByte(c)
		}
	}
	b.WriteString("$")
	re, err := regexp.Compile(b.String())
	if err != nil {
		return regexp.MustCompile("a^")
	}
	return re
}
