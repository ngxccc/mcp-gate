package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"regexp"
	"strings"
)

type outlinePattern struct {
	label string
	re    *regexp.Regexp
}

var (
	goPatterns = []outlinePattern{
		{"type", regexp.MustCompile(`^type\s+([A-Za-z_][A-Za-z0-9_]*)\s+(struct|interface|[^\s]+)`)},
		{"func", regexp.MustCompile(`^func\s+(?:\([^)]+\)\s*)?([A-Za-z_][A-Za-z0-9_]*)\s*\(`)},
		{"const", regexp.MustCompile(`^const\s+([A-Za-z_][A-Za-z0-9_]*)\b`)},
		{"var", regexp.MustCompile(`^var\s+([A-Za-z_][A-Za-z0-9_]*)\b`)},
	}
	jsPatterns = []outlinePattern{
		{"class", regexp.MustCompile(`^\s*(?:export\s+(?:default\s+)?)?(?:abstract\s+)?class\s+([A-Za-z_$][A-Za-z0-9_$]*)`)},
		{"func", regexp.MustCompile(`^\s*(?:export\s+(?:default\s+)?)?(?:async\s+)?function\s*\*?\s*([A-Za-z_$][A-Za-z0-9_$]*)`)},
		{"type", regexp.MustCompile(`^\s*(?:export\s+)?(?:interface|type|enum)\s+([A-Za-z_$][A-Za-z0-9_$]*)`)},
		{"const", regexp.MustCompile(`^\s*(?:export\s+)?(?:const|let)\s+([A-Za-z_$][A-Za-z0-9_$]*)\s*=\s*(?:async\s+)?(?:\(|function|class)`)},
		{"suite", regexp.MustCompile(`^\s*(?:describe|context)\s*(?:\.(?:only|skip|todo))?\s*\(\s*['"` + "`" + `]([^'"` + "`" + `]+)`)},
		{"test", regexp.MustCompile(`^\s*(?:it|test)\s*(?:\.(?:only|skip|todo))?\s*\(\s*['"` + "`" + `]([^'"` + "`" + `]+)`)},
		{"method", regexp.MustCompile(`^\s{2,4}(?:public|private|protected|static|async|\s)*([A-Za-z_$][A-Za-z0-9_$]*)\s*\([^)]*\)\s*(?::\s*[^\{]+)?\{`)},
	}
	sfcPatterns = append([]outlinePattern{
		{"block", regexp.MustCompile(`^\s*<(template|script|style)\b[^>]*>`)},
		{"macro", regexp.MustCompile(`^\s*(?:const\s+\w+\s*=\s*)?(defineProps|defineEmits|defineExpose|defineModel|defineSlots)\b`)},
		{"prop", regexp.MustCompile(`^\s*export\s+let\s+([A-Za-z_$][A-Za-z0-9_$]*)`)},
	}, jsPatterns...)
	sqlPatterns = []outlinePattern{
		{"table", regexp.MustCompile(`(?i)^\s*CREATE\s+(?:OR\s+REPLACE\s+)?(?:TEMP(?:ORARY)?\s+)?TABLE\s+(?:IF\s+NOT\s+EXISTS\s+)?([A-Za-z0-9_."]+)`)},
		{"view", regexp.MustCompile(`(?i)^\s*CREATE\s+(?:OR\s+REPLACE\s+)?(?:MATERIALIZED\s+)?VIEW\s+(?:IF\s+NOT\s+EXISTS\s+)?([A-Za-z0-9_."]+)`)},
		{"index", regexp.MustCompile(`(?i)^\s*CREATE\s+(?:UNIQUE\s+)?INDEX\s+(?:CONCURRENTLY\s+)?(?:IF\s+NOT\s+EXISTS\s+)?([A-Za-z0-9_."]+)`)},
		{"func", regexp.MustCompile(`(?i)^\s*CREATE\s+(?:OR\s+REPLACE\s+)?(?:FUNCTION|PROCEDURE|TRIGGER)\s+([A-Za-z0-9_."]+)`)},
		{"type", regexp.MustCompile(`(?i)^\s*CREATE\s+(?:TYPE|SCHEMA|DOMAIN)\s+(?:IF\s+NOT\s+EXISTS\s+)?([A-Za-z0-9_."]+)`)},
		{"alter", regexp.MustCompile(`(?i)^\s*ALTER\s+(?:TABLE|VIEW|TYPE|INDEX)\s+(?:IF\s+EXISTS\s+)?([A-Za-z0-9_."]+)`)},
		{"cte", regexp.MustCompile(`(?i)^\s*WITH\s+(?:RECURSIVE\s+)?([A-Za-z0-9_"]+)\s+AS\s*\(`)},
	}
	cssPatterns = []outlinePattern{
		{"at-rule", regexp.MustCompile(`^\s*(@(?:media|keyframes|layer|supports|container|mixin|function|font-face)\b[^{]*)\{`)},
		{"rule", regexp.MustCompile(`^\s*([.#:\[&*a-zA-Z][^{};/@]*?)\s*\{`)},
	}
	pyPatterns = []outlinePattern{
		{"class", regexp.MustCompile(`^\s*class\s+([A-Za-z_][A-Za-z0-9_]*)`)},
		{"def", regexp.MustCompile(`^\s*(?:async\s+)?def\s+([A-Za-z_][A-Za-z0-9_]*)`)},
	}
	rsPatterns = []outlinePattern{
		{"mod", regexp.MustCompile(`^\s*(?:pub(?:\([^)]*\))?\s+)?mod\s+([A-Za-z_][A-Za-z0-9_]*)`)},
		{"type", regexp.MustCompile(`^\s*(?:pub(?:\([^)]*\))?\s+)?(?:struct|enum|trait|type)\s+([A-Za-z_][A-Za-z0-9_]*)`)},
		{"impl", regexp.MustCompile(`^\s*impl(?:<[^>]+>)?\s+([A-Za-z_][A-Za-z0-9_:<>,\s]*)`)},
		{"fn", regexp.MustCompile(`^\s*(?:pub(?:\([^)]*\))?\s+)?(?:async\s+)?(?:unsafe\s+)?fn\s+([A-Za-z_][A-Za-z0-9_]*)`)},
	}
	mdPattern        = regexp.MustCompile(`^(#{1,6})\s+(.+)`)
	yamlPattern      = regexp.MustCompile(`^([A-Za-z0-9_.-]+):\s*(?:$|[^ ])`)
	yamlSubPattern   = regexp.MustCompile(`^  ([A-Za-z0-9_.-]+):\s*(?:$|#)`)
	yamlIndentSymbol = []outlinePattern{{"key", yamlPattern}}
	jsonPattern      = regexp.MustCompile(`^\s{2}"([^"]+)"\s*:`)
	htmlPattern      = regexp.MustCompile(`<(script|style|template|section|main|header|footer|form)\b`)
)

func buildOutline(relPath, content string) string {
	ext := strings.ToLower(filepath.Ext(relPath))
	lines := strings.Split(content, "\n")
	var hits []string

	switch ext {
	case ".go":
		hits = matchPatterns(lines, goPatterns)
	case ".js", ".mjs", ".cjs", ".ts", ".mts", ".cts", ".jsx", ".tsx":
		hits = matchPatterns(lines, jsPatterns)
	case ".vue", ".svelte":
		hits = matchPatterns(lines, sfcPatterns)
	case ".sql":
		hits = matchPatterns(lines, sqlPatterns)
	case ".py", ".pyi":
		hits = matchPatterns(lines, pyPatterns)
	case ".rs":
		hits = matchPatterns(lines, rsPatterns)
	case ".md", ".markdown":
		for i, l := range lines {
			if m := mdPattern.FindStringSubmatch(l); m != nil {
				hits = append(hits, fmt.Sprintf("L%d: %s %s", i+1, m[1], strings.TrimSpace(m[2])))
			}
		}
	case ".yaml", ".yml":
		for i, l := range lines {
			if strings.TrimSpace(l) == "---" {
				hits = append(hits, fmt.Sprintf("L%d: ---", i+1))
			} else if m := yamlPattern.FindStringSubmatch(l); m != nil {
				hits = append(hits, fmt.Sprintf("L%d: %s", i+1, m[1]))
			} else if m := yamlSubPattern.FindStringSubmatch(l); m != nil {
				hits = append(hits, fmt.Sprintf("L%d:   %s", i+1, m[1]))
			}
		}
	case ".json":
		for i, l := range lines {
			if m := jsonPattern.FindStringSubmatch(l); m != nil {
				hits = append(hits, fmt.Sprintf("L%d: %s", i+1, m[1]))
			}
		}
	case ".css", ".scss":
		hits = matchPatterns(lines, cssPatterns)
	case ".html", ".htm":
		for i, l := range lines {
			if m := htmlPattern.FindStringSubmatch(l); m != nil {
				hits = append(hits, fmt.Sprintf("L%d: <%s>", i+1, m[1]))
			}
		}
	default:
		// Generic fallback: match JS-like + Go-like + Markdown headings.
		hits = matchPatterns(lines, append(append([]outlinePattern{}, goPatterns...), pyPatterns...))
	}

	if len(hits) == 0 {
		return fmt.Sprintf("(%d lines, no top-level symbols detected)", len(lines))
	}
	if len(hits) > 150 {
		hits = append(hits[:150], fmt.Sprintf("... (%d more symbols)", len(hits)-150))
	}
	return fmt.Sprintf("(%d lines)\n%s", len(lines), strings.Join(hits, "\n"))
}

func matchPatterns(lines []string, pats []outlinePattern) []string {
	var hits []string
	for i, l := range lines {
		for _, p := range pats {
			if m := p.re.FindStringSubmatch(l); m != nil {
				sig := strings.TrimSpace(l)
				if len(sig) > 100 {
					sig = sig[:100] + "…"
				}
				hits = append(hits, fmt.Sprintf("L%d [%s]: %s", i+1, p.label, sig))
				break
			}
		}
	}
	return hits
}

func (r *Registry) outlineTools() []ToolDef {
	return []ToolDef{
		{
			Name:        "quick_outline",
			Description: "Extract symbol/section line numbers (full or compact skeleton mode).",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"paths":    map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
					"mode":     map[string]any{"type": "string", "enum": []string{"full", "skeleton"}},
					"maxChars": map[string]any{"type": "integer"},
				},
				"required": []string{"paths"},
			},
			ReadOnly: true,
			Run: func(ctx context.Context, raw json.RawMessage) (string, error) {
				a, err := decodeArgs[struct {
					Paths    []string `json:"paths"`
					Mode     string   `json:"mode"`
					MaxChars int      `json:"maxChars"`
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
				for _, p := range a.Paths {
					abs, rel, err := r.resolve(ctx, p)
					if err != nil {
						fmt.Fprintf(&b, "### %s\n[error] %s\n\n", p, err.Error())
						continue
					}
					text, err := readTextFile(abs)
					if err != nil {
						fmt.Fprintf(&b, "### %s\n[error] %s\n\n", rel, err.Error())
						continue
					}
					if a.Mode == "skeleton" {
						fmt.Fprintf(&b, "### %s\n%s\n\n", rel, buildSkeletonOutline(rel, text))
					} else {
						fmt.Fprintf(&b, "### %s\n%s\n\n", rel, buildOutline(rel, text))
					}
				}
				return applyInlineBudget(ctx, r, strings.TrimSpace(b.String()), budgetOpts{
					maxBytes:     budget,
					recoveryHint: "use mode:skeleton or fewer paths",
				}), nil
			},
		},
	}
}
