package tools

import (
	"context"
	"fmt"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"mcp-gate/internal/security"
)

var noiseFileNames = map[string]bool{
	"package-lock.json": true,
	"pnpm-lock.yaml":    true,
	"yarn.lock":         true,
	"bun.lockb":         true,
	"bun.lock":          true,
	"cargo.lock":        true,
	"go.sum":            true,
	"poetry.lock":       true,
	"composer.lock":     true,
	"gemfile.lock":      true,
}

var noiseFileSuffixes = []string{
	".min.js",
	".min.css",
	".min.mjs",
	".map",
}

var rgNoiseExcludeGlobs = []string{
	"!package-lock.json",
	"!pnpm-lock.yaml",
	"!yarn.lock",
	"!bun.lockb",
	"!bun.lock",
	"!Cargo.lock",
	"!go.sum",
	"!poetry.lock",
	"!composer.lock",
	"!Gemfile.lock",
	"!*.min.js",
	"!*.min.css",
	"!*.min.mjs",
	"!*.map",
}

func isNoiseFile(rel string) bool {
	base := strings.ToLower(filepath.Base(rel))
	if noiseFileNames[base] {
		return true
	}
	for _, suf := range noiseFileSuffixes {
		if strings.HasSuffix(base, suf) {
			return true
		}
	}
	return false
}

// runSymbolSearch performs a definition-first search for a symbol name.
func (r *Registry) runSymbolSearch(ctx context.Context, base string, q searchQuery, exts []string, caseSensitive bool, maxRes int) (string, error) {
	sym := strings.TrimSpace(q.Pattern)
	if sym == "" {
		return "No matches.", nil
	}
	wordPat := `\b` + regexp.QuoteMeta(sym) + `\b`
	scanLimit := maxRes * 3
	if scanLimit < 120 {
		scanLimit = 120
	}
	if scanLimit > 400 {
		scanLimit = 400
	}
	subQ := searchQuery{
		Type:          "regex",
		Pattern:       wordPat,
		Path:          q.Path,
		Glob:          q.Glob,
		FileType:      q.FileType,
		SortBy:        q.SortBy,
		CaseSensitive: q.CaseSensitive,
		OutputMode:    "content",
		MaxResults:    scanLimit,
	}

	var raw string
	var err error
	if rgPath, lookErr := exec.LookPath("rg"); lookErr == nil {
		raw, err = r.runRipgrep(ctx, rgPath, base, subQ, exts, caseSensitive, scanLimit)
	} else {
		raw, err = r.runGoSearch(ctx, base, subQ, exts, caseSensitive, scanLimit)
	}
	if err != nil {
		return "", err
	}
	if raw == "No matches." || strings.TrimSpace(raw) == "" {
		return "No matches.", nil
	}

	defRe := compileSymbolDefRegex(sym, caseSensitive)
	var defs, refs []string
	for _, line := range strings.Split(raw, "\n") {
		if strings.HasPrefix(line, "... (capped at ") || strings.TrimSpace(line) == "" {
			continue
		}
		code := extractSearchLineCode(line)
		if defRe.MatchString(code) {
			defs = append(defs, line)
		} else {
			refs = append(refs, line)
		}
	}

	var b strings.Builder
	remaining := maxRes
	if len(defs) > 0 {
		b.WriteString("Definitions:\n")
		take := len(defs)
		if take > remaining {
			take = remaining
		}
		for _, d := range defs[:take] {
			b.WriteString(d)
			b.WriteByte('\n')
		}
		remaining -= take
	}
	if len(refs) > 0 && remaining > 0 {
		if b.Len() > 0 {
			b.WriteByte('\n')
		}
		b.WriteString("References:\n")
		take := len(refs)
		if take > remaining {
			take = remaining
		}
		for _, ref := range refs[:take] {
			b.WriteString(ref)
			b.WriteByte('\n')
		}
		if len(refs) > take {
			fmt.Fprintf(&b, "... (%d more references)\n", len(refs)-take)
		}
	}
	if b.Len() == 0 {
		return "No matches.", nil
	}
	return strings.TrimRight(b.String(), "\n"), nil
}

func extractSearchLineCode(line string) string {
	// Format is "path:line:code" or "path:line: code".
	first := strings.IndexByte(line, ':')
	if first < 0 || first+1 >= len(line) {
		return line
	}
	rest := line[first+1:]
	second := strings.IndexByte(rest, ':')
	if second < 0 || second+1 >= len(rest) {
		return line
	}
	return strings.TrimSpace(rest[second+1:])
}

func compileSymbolDefRegex(sym string, caseSensitive bool) *regexp.Regexp {
	q := regexp.QuoteMeta(sym)
	prefix := ""
	if !caseSensitive {
		prefix = "(?i)"
	}
	// Covers Go, TS/JS, Python, Rust, SQL, and CSS/SCSS declarations.
	pat := prefix + `(?:` +
		`^func\s+(?:\([^)]*\)\s*)?` + q + `\b|` +
		`^(?:export\s+(?:default\s+)?)?(?:async\s+)?(?:abstract\s+)?(?:function\*?|class|interface|type|enum|const|let|var|struct|trait|mod|def|fn)\s+` + q + `\b|` +
		`^(?:pub(?:\([^)]*\))?\s+)?(?:async\s+)?(?:unsafe\s+)?(?:fn|struct|enum|trait|type|mod|const|static)\s+` + q + `\b|` +
		`^type\s+` + q + `\b|` +
		`^\s*(?:public|private|protected|static|async|readonly|override|\s)*(?:get|set\s+)?` + q + `\s*\([^)]*\)\s*(?::\s*[^\{=]+)?\{|` +
		`^\s*(?:CREATE\s+(?:OR\s+REPLACE\s+)?(?:TEMP(?:ORARY)?\s+)?(?:TABLE|VIEW|MATERIALIZED\s+VIEW|FUNCTION|PROCEDURE|TRIGGER|TYPE|INDEX|UNIQUE\s+INDEX)\s+(?:IF\s+NOT\s+EXISTS\s+)?(?:\w+\.)?)` + q + `\b` +
		`)`
	return regexp.MustCompile(pat)
}

var (
	importFromRe = regexp.MustCompile(`(?:from|require\s*\()\s*['"]([^'"]+)['"]`)
	pyImportRe   = regexp.MustCompile(`^\s*(?:from|import)\s+([A-Za-z0-9_.]+)`)
	rsModRe      = regexp.MustCompile(`^\s*(?:pub\s+)?(?:mod|use)\s+([A-Za-z0-9_:]+)`)
)

// runRelatedSearch finds test counterparts, local imports, and importers for a file or stem.
func (r *Registry) runRelatedSearch(ctx context.Context, base string, q searchQuery, exts []string, maxRes int) (string, error) {
	ws, err := r.workspaceOf(ctx)
	if err != nil {
		return "", err
	}
	target := strings.TrimSpace(q.Pattern)
	if target == "" {
		return "No matches.", nil
	}
	normTarget := filepath.ToSlash(strings.TrimPrefix(filepath.Clean(target), "./"))
	baseName := filepath.Base(normTarget)
	ext := filepath.Ext(baseName)
	rawStem := strings.TrimSuffix(baseName, ext)
	stem := stripTestSuffix(rawStem)
	if stem == "" {
		stem = rawStem
	}

	files := listProjectFiles(ctx, base, 10000)
	relSet := make(map[string]string, len(files)) // slash rel -> abs
	var allRels []string
	for _, f := range files {
		rel := filepath.ToSlash(security.RelOf(ws.Path, f))
		if isNoiseFile(rel) {
			continue
		}
		if !matchesFileType(rel, exts) {
			continue
		}
		relSet[rel] = f
		allRels = append(allRels, rel)
	}

	seen := map[string]bool{normTarget: true}
	var counterparts, imports, importedBy []string

	// 1. Sibling / test counterparts matching the same stem.
	lowStem := strings.ToLower(stem)
	for _, rel := range allRels {
		if seen[rel] {
			continue
		}
		rb := filepath.Base(rel)
		rStem := strings.ToLower(stripTestSuffix(strings.TrimSuffix(rb, filepath.Ext(rb))))
		if rStem == lowStem {
			counterparts = append(counterparts, rel)
			seen[rel] = true
		}
	}
	sort.Strings(counterparts)

	// 2. Local imports parsed from target file if it exists.
	if absTarget, ok := relSet[normTarget]; ok {
		if text, readErr := readTextFile(absTarget); readErr == nil {
			targetDir := filepath.ToSlash(filepath.Dir(normTarget))
			for _, spec := range extractLocalImportSpecs(text) {
				for _, cand := range resolveImportCandidates(targetDir, spec, allRels) {
					if !seen[cand] {
						imports = append(imports, cand)
						seen[cand] = true
					}
				}
			}
		}
	}
	sort.Strings(imports)

	// 3. Importers / referencers across the workspace.
	if len(stem) >= 2 {
		refPat := buildRelatedRefPattern(normTarget, stem, ext)
		subQ := searchQuery{
			Type:       "regex",
			Pattern:    refPat,
			Path:       q.Path,
			Glob:       q.Glob,
			FileType:   q.FileType,
			OutputMode: "files_with_matches",
			MaxResults: maxRes * 2,
		}
		var raw string
		if rgPath, lookErr := exec.LookPath("rg"); lookErr == nil {
			raw, _ = r.runRipgrep(ctx, rgPath, base, subQ, exts, true, maxRes*2)
		} else {
			raw, _ = r.runGoSearch(ctx, base, subQ, exts, true, maxRes*2)
		}
		if raw != "" && raw != "No matches." {
			for _, line := range strings.Split(raw, "\n") {
				rel := filepath.ToSlash(strings.TrimSpace(line))
				if rel == "" || strings.HasPrefix(rel, "... (") || seen[rel] {
					continue
				}
				importedBy = append(importedBy, rel)
				seen[rel] = true
			}
		}
	}
	sort.Strings(importedBy)

	var b strings.Builder
	remaining := maxRes
	appendGroup := func(title string, items []string) {
		if len(items) == 0 || remaining <= 0 {
			return
		}
		if b.Len() > 0 {
			b.WriteByte('\n')
		}
		b.WriteString(title)
		b.WriteByte('\n')
		take := len(items)
		if take > remaining {
			take = remaining
		}
		for _, it := range items[:take] {
			b.WriteString(it)
			b.WriteByte('\n')
		}
		remaining -= take
	}
	appendGroup("Tests / Counterparts:", counterparts)
	appendGroup("Imports:", imports)
	appendGroup("Imported by / References:", importedBy)

	if b.Len() == 0 {
		return "No matches.", nil
	}
	return strings.TrimRight(b.String(), "\n"), nil
}

func stripTestSuffix(stem string) string {
	low := strings.ToLower(stem)
	for _, suf := range []string{"_test", ".test", ".spec", "_spec"} {
		if strings.HasSuffix(low, suf) {
			return stem[:len(stem)-len(suf)]
		}
	}
	if strings.HasPrefix(low, "test_") && len(stem) > 5 {
		return stem[5:]
	}
	return stem
}

func extractLocalImportSpecs(content string) []string {
	var specs []string
	seen := map[string]bool{}
	add := func(s string) {
		s = strings.TrimSpace(s)
		if s == "" || seen[s] {
			return
		}
		seen[s] = true
		specs = append(specs, s)
	}
	for _, line := range strings.Split(content, "\n") {
		if m := importFromRe.FindStringSubmatch(line); m != nil {
			if strings.HasPrefix(m[1], ".") || strings.HasPrefix(m[1], "@/") || strings.HasPrefix(m[1], "~/") {
				add(m[1])
			}
		}
		if m := pyImportRe.FindStringSubmatch(line); m != nil {
			add(strings.ReplaceAll(strings.TrimLeft(m[1], "."), ".", "/"))
		}
		if m := rsModRe.FindStringSubmatch(line); m != nil {
			add(strings.ReplaceAll(m[1], "::", "/"))
		}
	}
	return specs
}

func resolveImportCandidates(targetDir, spec string, allRels []string) []string {
	var cleaned string
	switch {
	case strings.HasPrefix(spec, "./") || strings.HasPrefix(spec, "../"):
		cleaned = filepath.ToSlash(filepath.Clean(filepath.Join(targetDir, spec)))
	case strings.HasPrefix(spec, "@/"):
		cleaned = strings.TrimPrefix(spec, "@/")
	case strings.HasPrefix(spec, "~/"):
		cleaned = strings.TrimPrefix(spec, "~/")
	default:
		cleaned = spec
	}
	cleaned = strings.TrimSuffix(cleaned, filepath.Ext(cleaned))
	var out []string
	for _, rel := range allRels {
		noExt := strings.TrimSuffix(rel, filepath.Ext(rel))
		if noExt == cleaned || noExt == cleaned+"/index" || strings.HasSuffix(noExt, "/"+cleaned) {
			out = append(out, rel)
		}
	}
	return out
}

func buildRelatedRefPattern(normTarget, stem, ext string) string {
	qStem := regexp.QuoteMeta(stem)
	if strings.ToLower(ext) == ".go" {
		dir := filepath.ToSlash(filepath.Dir(normTarget))
		if dir != "" && dir != "." {
			return `"` + `[^"]*` + regexp.QuoteMeta(dir) + `"`
		}
	}
	return `(?:from|require|import|include|mod|use)[^\n]*\b` + qStem + `\b`
}
