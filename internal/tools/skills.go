package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"mcp-gate/internal/security"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

const skillsCacheTTL = 10 * time.Second

type SkillMeta struct {
	Name                   string `json:"name"`
	Description            string `json:"description"`
	Category               string `json:"category,omitempty"`
	TriggerKeywords        string `json:"triggerKeywords,omitempty"`
	DisableModelInvocation bool   `json:"disableModelInvocation,omitempty"`
	HasReferences          bool   `json:"hasReferences,omitempty"`
	HasScripts             bool   `json:"hasScripts,omitempty"`
	SourceDir              string `json:"sourceDir,omitempty"`
	RootDir                string `json:"-"`
}

func isIgnoredSkillFile(rel string) bool {
	slashed := filepath.ToSlash(rel)
	for _, seg := range strings.Split(slashed, "/") {
		lower := strings.ToLower(seg)
		if seg == "" || seg == "." {
			continue
		}
		switch lower {
		case ".git", "node_modules", ".ds_store", "thumbs.db":
			return true
		}
		if strings.Contains(lower, ".backup") ||
			strings.Contains(lower, ".recovery") ||
			strings.HasSuffix(lower, ".bak") ||
			strings.HasSuffix(lower, ".tmp") ||
			strings.HasSuffix(lower, ".swp") ||
			strings.HasSuffix(lower, "~") {
			return true
		}
	}
	return false
}

func parseSkillFrontmatter(text, fallbackName string) SkillMeta {
	meta := SkillMeta{Name: fallbackName}
	normalized := strings.ReplaceAll(text, "\r\n", "\n")
	if !strings.HasPrefix(normalized, "---\n") {
		return meta
	}
	rest := normalized[4:]
	end := strings.Index(rest, "\n---\n")
	if end < 0 {
		if strings.HasSuffix(rest, "\n---") {
			end = len(rest) - 4
		} else {
			return meta
		}
	}
	lines := strings.Split(rest[:end], "\n")
	for i := 0; i < len(lines); i++ {
		line := lines[i]
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		if line[0] == ' ' || line[0] == '\t' {
			continue
		}
		colon := strings.IndexByte(line, ':')
		if colon <= 0 {
			continue
		}
		key := strings.TrimSpace(line[:colon])
		val := strings.TrimSpace(line[colon+1:])
		if val == "|" || val == ">" || val == "|-" || val == ">-" {
			var parts []string
			for i+1 < len(lines) && (lines[i+1] == "" || lines[i+1][0] == ' ' || lines[i+1][0] == '\t') {
				i++
				p := strings.TrimSpace(lines[i])
				if p != "" {
					parts = append(parts, p)
				}
			}
			val = strings.Join(parts, " ")
		} else {
			val = trimYAMLQuotes(val)
		}
		switch key {
		case "name":
			if val != "" {
				meta.Name = val
			}
		case "description":
			meta.Description = val
		case "category":
			meta.Category = val
		case "trigger_keywords":
			meta.TriggerKeywords = val
		case "disable-model-invocation", "disable_model_invocation":
			meta.DisableModelInvocation = strings.EqualFold(val, "true")
		}
	}
	return meta
}

func trimYAMLQuotes(s string) string {
	if len(s) >= 2 && ((s[0] == '"' && s[len(s)-1] == '"') || (s[0] == '\'' && s[len(s)-1] == '\'')) {
		return s[1 : len(s)-1]
	}
	return s
}

func (r *Registry) DiscoverSkills() []SkillMeta {
	dirs := r.cfg.GetSkillsDirs()
	if len(dirs) == 0 {
		return []SkillMeta{}
	}
	cacheKey := strings.Join(dirs, "\x00")
	r.skillsMu.Lock()
	if r.skillsCacheKey == cacheKey && time.Since(r.skillsCacheAt) < skillsCacheTTL {
		cached := make([]SkillMeta, len(r.skillsCache))
		copy(cached, r.skillsCache)
		r.skillsMu.Unlock()
		return cached
	}
	r.skillsMu.Unlock()

	seen := make(map[string]struct{})
	out := make([]SkillMeta, 0)
	for _, base := range dirs {
		entries, err := os.ReadDir(base)
		if err != nil {
			continue
		}
		for _, e := range entries {
			if !e.IsDir() || isIgnoredSkillFile(e.Name()) {
				continue
			}
			skillRoot := filepath.Join(base, e.Name())
			skillMD := filepath.Join(skillRoot, "SKILL.md")
			info, err := os.Stat(skillMD)
			if err != nil || info.IsDir() || info.Size() > 2*1024*1024 {
				continue
			}
			raw, err := os.ReadFile(skillMD)
			if err != nil {
				continue
			}
			meta := parseSkillFrontmatter(string(raw), e.Name())
			meta.RootDir = skillRoot
			meta.SourceDir = filepath.Base(base)
			if _, dup := seen[meta.Name]; dup {
				// First directory in skillsDirs wins on duplicate skill names.
				continue
			}
			seen[meta.Name] = struct{}{}
			meta.HasReferences, meta.HasScripts = scanSkillFlags(skillRoot)
			out = append(out, meta)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		return strings.ToLower(out[i].Name) < strings.ToLower(out[j].Name)
	})
	r.skillsMu.Lock()
	r.skillsCacheKey = cacheKey
	r.skillsCache = make([]SkillMeta, len(out))
	copy(r.skillsCache, out)
	r.skillsCacheAt = time.Now()
	r.skillsMu.Unlock()
	return out
}

func scanSkillFlags(root string) (hasRefs, hasScripts bool) {
	hasVisibleFile := func(dir string) bool {
		found := false
		_ = filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return nil
			}
			rel, rerr := filepath.Rel(dir, path)
			if rerr != nil || rel == "." {
				return nil
			}
			if isIgnoredSkillFile(rel) {
				if d.IsDir() {
					return filepath.SkipDir
				}
				return nil
			}
			if d.Type().IsRegular() {
				found = true
				return fs.SkipAll
			}
			return nil
		})
		return found
	}
	return hasVisibleFile(filepath.Join(root, "references")), hasVisibleFile(filepath.Join(root, "scripts"))
}

func (r *Registry) ListSkillFiles(meta SkillMeta, limit int) []string {
	if limit <= 0 {
		limit = 40
	}
	var files []string
	_ = filepath.WalkDir(meta.RootDir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		rel, rerr := filepath.Rel(meta.RootDir, path)
		if rerr != nil || rel == "." {
			return nil
		}
		slashed := filepath.ToSlash(rel)
		if isIgnoredSkillFile(slashed) {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if d.Type().IsRegular() && slashed != "SKILL.md" {
			files = append(files, slashed)
			if len(files) >= limit {
				return fs.SkipAll
			}
		}
		return nil
	})
	sort.Strings(files)
	return files
}

// ReadSkill safely reads SKILL.md (or a relative supporting file) inside a
// configured skill directory. Always enforces the folder jail even when
// --dangerously-skip-jail is enabled for workspaces.
func (r *Registry) ReadSkill(name, relFile string) (string, SkillMeta, string, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return "", SkillMeta{}, "", errors.New("skill name is required")
	}
	var found *SkillMeta
	for _, s := range r.DiscoverSkills() {
		if s.Name == name {
			cp := s
			found = &cp
			break
		}
	}
	if found == nil {
		return "", SkillMeta{}, "", fmt.Errorf("unknown skill %q (call list_skills to see available skills)", name)
	}
	target := strings.TrimSpace(relFile)
	if target == "" {
		target = "SKILL.md"
	}
	if isIgnoredSkillFile(target) {
		return "", *found, "", fmt.Errorf("file %q is ignored (backup/recovery/temp file)", target)
	}
	// Strictly jailed inside skill root (skipJail = false).
	abs, err := security.ResolveInProject(found.RootDir, target, false)
	if err != nil {
		return "", *found, "", fmt.Errorf("invalid skill file %q: %w", target, err)
	}
	rel := filepath.ToSlash(security.RelOf(found.RootDir, abs))
	if isIgnoredSkillFile(rel) {
		return "", *found, "", fmt.Errorf("file %q is ignored (backup/recovery/temp file)", rel)
	}
	text, err := readTextFile(abs)
	if err != nil {
		return "", *found, rel, err
	}
	return text, *found, rel, nil
}

// SkillInstructions builds a compact, category-grouped MCP initialize
// instructions block advertising model-invoked skills (prioritizing skill-router
// when present) while keeping disable-model-invocation skills out of the
// auto-trigger catalog to respect Hub & Leaf invocation boundaries.
func (r *Registry) SkillInstructions() string {
	skills := r.DiscoverSkills()
	if len(skills) == 0 {
		return ""
	}
	var (
		modelInvoked     []SkillMeta
		userInvokedCount int
		hasRouter        bool
	)
	for _, s := range skills {
		if s.DisableModelInvocation {
			userInvokedCount++
			continue
		}
		if s.Name == "skill-router" {
			hasRouter = true
		}
		modelInvoked = append(modelInvoked, s)
	}

	var b strings.Builder
	b.WriteString("Workflow skills are available via read_skill(name) (or searchable via list_skills(query)).\n")
	if hasRouter {
		b.WriteString("For non-trivial or multi-step tasks when unsure which skill applies, call read_skill(\"skill-router\") FIRST to route to the right hub or leaf skill while respecting invocation boundaries.\n")
	} else if len(modelInvoked) > 0 {
		b.WriteString("Before starting a non-trivial task matching any skill below (e.g. architecture, debugging, code review, TDD, security, refactoring, UI, git/PR), call read_skill(name) FIRST and follow its workflow.\n")
	}

	if len(modelInvoked) > 0 {
		byCat := make(map[string][]string)
		for _, s := range modelInvoked {
			cat := strings.TrimSpace(s.Category)
			if cat == "" {
				cat = "general"
			}
			byCat[cat] = append(byCat[cat], s.Name)
		}
		cats := make([]string, 0, len(byCat))
		for c := range byCat {
			cats = append(cats, c)
		}
		sort.Strings(cats)

		if userInvokedCount > 0 {
			fmt.Fprintf(&b, "Model-invoked skills (%d):", len(modelInvoked))
		} else {
			fmt.Fprintf(&b, "Available skills (%d):", len(modelInvoked))
		}
		for _, c := range cats {
			names := byCat[c]
			sort.Strings(names)
			fmt.Fprintf(&b, "\n- %s: %s", c, strings.Join(names, ", "))
		}
	}

	if userInvokedCount > 0 {
		if len(modelInvoked) > 0 {
			b.WriteByte('\n')
		}
		fmt.Fprintf(&b, "User-invoked skills (%d marked disable-model-invocation): do NOT auto-invoke; only call read_skill(name) when the user explicitly names one or when routed to a leaf skill by skill-router.", userInvokedCount)
	}
	return b.String()
}

func (r *Registry) skillTools() []ToolDef {
	return []ToolDef{
		{
			Name:        "list_skills",
			Description: "Search workflow skills by query or category.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"query":    map[string]any{"type": "string"},
					"category": map[string]any{"type": "string"},
				},
			},
			ReadOnly:    true,
			NoWorkspace: true,
			Run: func(ctx context.Context, raw json.RawMessage) (string, error) {
				a, err := decodeArgs[struct {
					Query    string `json:"query"`
					Category string `json:"category"`
				}](raw)
				if err != nil {
					return "", err
				}
				all := r.DiscoverSkills()
				q := strings.ToLower(strings.TrimSpace(a.Query))
				cat := strings.ToLower(strings.TrimSpace(a.Category))
				filtered := make([]SkillMeta, 0, len(all))
				for _, s := range all {
					if cat != "" && strings.ToLower(s.Category) != cat {
						continue
					}
					if q != "" {
						hay := strings.ToLower(s.Name + " " + s.Description + " " + s.Category + " " + s.TriggerKeywords)
						if !strings.Contains(hay, q) {
							continue
						}
					}
					filtered = append(filtered, s)
				}
				resp := map[string]any{
					"count":      len(filtered),
					"total":      len(all),
					"skillsDirs": len(r.cfg.GetSkillsDirs()),
					"skills":     filtered,
				}
				if len(r.cfg.GetSkillsDirs()) == 0 {
					resp["hint"] = "No skillsDirs configured. Add one in the mcp-gate dashboard or pass --skills-dir <path>."
				}
				out, _ := json.MarshalIndent(resp, "", "  ")
				return string(out), nil
			},
		},
		{
			Name:        "read_skill",
			Description: "Load matching workflow skill SKILL.md before starting tasks.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"name":      map[string]any{"type": "string"},
					"file":      map[string]any{"type": "string"},
					"startLine": map[string]any{"type": "integer"},
					"endLine":   map[string]any{"type": "integer"},
					"maxChars":  map[string]any{"type": "integer"},
				},
				"required": []string{"name"},
			},
			ReadOnly:    true,
			NoWorkspace: true,
			Run: func(ctx context.Context, raw json.RawMessage) (string, error) {
				a, err := decodeArgs[struct {
					Name      string `json:"name"`
					File      string `json:"file"`
					StartLine int    `json:"startLine"`
					EndLine   int    `json:"endLine"`
					MaxChars  int    `json:"maxChars"`
				}](raw)
				if err != nil {
					return "", err
				}
				text, meta, rel, err := r.ReadSkill(a.Name, a.File)
				if err != nil {
					return "", err
				}
				budget := a.MaxChars
				if budget <= 0 {
					budget = 20000
				}
				if budget > MaxSliceBytes {
					budget = MaxSliceBytes
				}
				var b strings.Builder
				if a.StartLine > 0 || a.EndLine > 0 {
					body, s, e, total := formatLines(text, a.StartLine, a.EndLine)
					fmt.Fprintf(&b, "Skill: %s/%s (lines %d-%d of %d)\n\n%s", meta.Name, rel, s, e, total, body)
				} else {
					fmt.Fprintf(&b, "Skill: %s/%s\n\n%s", meta.Name, rel, text)
				}
				if rel == "SKILL.md" {
					if files := r.ListSkillFiles(meta, 40); len(files) > 0 {
						fmt.Fprintf(&b, "\n\n---\nSupporting files (call read_skill with file=...):\n- %s", strings.Join(files, "\n- "))
					}
				}
				return truncateBytesCtx(ctx, b.String(), budget), nil
			},
		},
	}
}
