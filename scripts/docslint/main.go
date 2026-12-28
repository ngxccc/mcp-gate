package main

import (
	"bufio"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

var (
	reCompound   = regexp.MustCompile(`(?i)(?:^|\s)(?:&|and)(?:\s|$)`)
	reInlineCode = regexp.MustCompile("`[^`]*`")
	reYAMLKeyVal = regexp.MustCompile(`^\s*(?:-\s*)?(label|name):\s*(.+?)\s*$`)
	reMDHeading  = regexp.MustCompile(`^\s*#{1,6}\s+(.+?)\s*$`)
	reBoldLabel  = regexp.MustCompile(`^\s*-\s+\*\*([^*]+)\*\*`)
	rePromptKey  = regexp.MustCompile(`^\s*-\s+([^:]+):`)
)

type violation struct {
	file string
	line int
	kind string
	text string
}

func hasCompoundJoiner(s string) bool {
	cleaned := reInlineCode.ReplaceAllString(s, "")
	cleaned = strings.Trim(strings.TrimSpace(cleaned), `"'`)
	return reCompound.MatchString(cleaned)
}

func checkContent(path, content string) []violation {
	ext := strings.ToLower(filepath.Ext(path))
	isYAML := ext == ".yml" || ext == ".yaml"
	isMD := ext == ".md"
	if !isYAML && !isMD {
		return nil
	}

	var out []violation
	inFence := false
	scanner := bufio.NewScanner(strings.NewReader(content))
	lineNum := 0
	for scanner.Scan() {
		lineNum++
		line := scanner.Text()
		trimmed := strings.TrimSpace(line)

		if strings.HasPrefix(trimmed, "```") {
			inFence = !inFence
			continue
		}
		if inFence {
			continue
		}

		if isYAML {
			if m := reYAMLKeyVal.FindStringSubmatch(line); m != nil {
				if hasCompoundJoiner(m[2]) {
					out = append(out, violation{
						file: path,
						line: lineNum,
						kind: "yaml " + m[1],
						text: strings.TrimSpace(m[2]),
					})
				}
				continue
			}
			if m := reMDHeading.FindStringSubmatch(line); m != nil {
				if hasCompoundJoiner(m[1]) {
					out = append(out, violation{
						file: path,
						line: lineNum,
						kind: "template heading",
						text: strings.TrimSpace(m[1]),
					})
				}
				continue
			}
			if m := rePromptKey.FindStringSubmatch(line); m != nil {
				key := strings.TrimSpace(m[1])
				if !strings.HasPrefix(key, "label") && !strings.HasPrefix(key, "name") &&
					!strings.HasPrefix(key, "type") && !strings.HasPrefix(key, "id") &&
					!strings.HasPrefix(key, "uses") && !strings.HasPrefix(key, "run") &&
					hasCompoundJoiner(key) {
					out = append(out, violation{
						file: path,
						line: lineNum,
						kind: "template field",
						text: key,
					})
				}
			}
			continue
		}

		if m := reMDHeading.FindStringSubmatch(line); m != nil {
			if hasCompoundJoiner(m[1]) {
				out = append(out, violation{
					file: path,
					line: lineNum,
					kind: "markdown heading",
					text: strings.TrimSpace(m[1]),
				})
			}
			continue
		}
		if m := reBoldLabel.FindStringSubmatch(line); m != nil {
			if hasCompoundJoiner(m[1]) {
				out = append(out, violation{
					file: path,
					line: lineNum,
					kind: "markdown label",
					text: strings.TrimSpace(m[1]),
				})
			}
		}
	}
	return out
}

func collectTargets(root string) ([]string, error) {
	candidates := []string{
		filepath.Join(root, ".github"),
		filepath.Join(root, "docs", "standards"),
		filepath.Join(root, "AGENTS.md"),
		filepath.Join(root, "GLOSSARY.md"),
	}
	var files []string
	for _, target := range candidates {
		info, err := os.Stat(target)
		if err != nil {
			if os.IsNotExist(err) {
				continue
			}
			return nil, err
		}
		if !info.IsDir() {
			files = append(files, target)
			continue
		}
		err = filepath.WalkDir(target, func(p string, d fs.DirEntry, werr error) error {
			if werr != nil {
				return werr
			}
			if d.IsDir() {
				return nil
			}
			ext := strings.ToLower(filepath.Ext(p))
			if ext == ".yml" || ext == ".yaml" || ext == ".md" {
				files = append(files, p)
			}
			return nil
		})
		if err != nil {
			return nil, err
		}
	}
	sort.Strings(files)
	return files, nil
}

func run(root string) ([]violation, error) {
	files, err := collectTargets(root)
	if err != nil {
		return nil, err
	}
	var all []violation
	for _, f := range files {
		data, err := os.ReadFile(f) // #nosec G304 -- paths are walked from repo root
		if err != nil {
			return nil, err
		}
		rel, err := filepath.Rel(root, f)
		if err != nil {
			rel = f
		}
		all = append(all, checkContent(filepath.ToSlash(rel), string(data))...)
	}
	return all, nil
}

func main() {
	violations, err := run(".")
	if err != nil {
		fmt.Fprintf(os.Stderr, "docslint error: %v\n", err)
		os.Exit(2)
	}
	if len(violations) > 0 {
		for _, v := range violations {
			fmt.Fprintf(os.Stderr, "%s:%d: compound %s uses 'and'/'&' (%s) — split into separate items or use a single term\n",
				v.file, v.line, v.kind, v.text)
		}
		os.Exit(1)
	}
}
