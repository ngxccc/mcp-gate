package tools

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"strings"
)

const maxBlockScanLines = 250

// SymbolSpan represents a named symbol or section and its 1-based line bounds.
type SymbolSpan struct {
	Name      string
	QualName  string // e.g. "Registry.Call" for methods, else Name
	Kind      string // func, method, type, const, var, class, impl, section
	Receiver  string
	StartLine int
	EndLine   int
	Signature string
}

// parseSymbolSpec parses "path::Sym1,Sym2" into path and symbol queries.
func parseSymbolSpec(spec string) (string, []string, bool) {
	spec = strings.TrimSpace(spec)
	idx := strings.Index(spec, "::")
	if idx <= 0 || idx+2 >= len(spec) {
		return "", nil, false
	}
	path := strings.TrimSpace(spec[:idx])
	rawSyms := strings.Split(spec[idx+2:], ",")
	var syms []string
	for _, s := range rawSyms {
		s = strings.TrimSpace(s)
		if s != "" {
			syms = append(syms, s)
		}
	}
	if path == "" || len(syms) == 0 {
		return "", nil, false
	}
	return path, syms, true
}

// extractSymbols extracts symbol spans with 1-based start/end lines using
// go/parser AST for Go files (with lexical fallback) and block scanners for
// JS/TS, Rust, Python, and Markdown.
func extractSymbols(relPath, content string) []SymbolSpan {
	ext := strings.ToLower(filepath.Ext(relPath))
	lines := strings.Split(content, "\n")

	switch ext {
	case ".go":
		if spans := extractGoSymbols(relPath, content, lines); len(spans) > 0 {
			return spans
		}
		return extractBraceSymbols(lines, goPatterns)
	case ".js", ".mjs", ".cjs", ".ts", ".mts", ".cts", ".jsx", ".tsx":
		return extractBraceSymbols(lines, jsPatterns)
	case ".vue", ".svelte":
		return extractBraceSymbols(lines, sfcPatterns)
	case ".css", ".scss":
		return extractBraceSymbols(lines, cssPatterns)
	case ".sql":
		return extractBraceSymbols(lines, sqlPatterns)
	case ".yaml", ".yml":
		return extractIndentSymbols(lines, yamlIndentSymbol)
	case ".rs":
		return extractBraceSymbols(lines, rsPatterns)
	case ".py", ".pyi":
		return extractIndentSymbols(lines, pyPatterns)
	case ".md", ".markdown":
		return extractMarkdownSymbols(lines)
	default:
		return extractBraceSymbols(lines, append(append([]outlinePattern{}, goPatterns...), pyPatterns...))
	}
}

func extractGoSymbols(relPath, content string, lines []string) []SymbolSpan {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, relPath, content, parser.ParseComments)
	if file == nil || (err != nil && len(file.Decls) == 0) {
		return nil
	}
	var spans []SymbolSpan
	for _, decl := range file.Decls {
		switch d := decl.(type) {
		case *ast.FuncDecl:
			if d.Name == nil {
				continue
			}
			start := fset.Position(d.Pos()).Line
			end := fset.Position(d.End()).Line
			recv := ""
			kind := "func"
			qual := d.Name.Name
			if d.Recv != nil && len(d.Recv.List) > 0 {
				recv = goReceiverName(d.Recv.List[0].Type)
				if recv != "" {
					kind = "method"
					qual = recv + "." + d.Name.Name
				}
			}
			spans = append(spans, SymbolSpan{
				Name:      d.Name.Name,
				QualName:  qual,
				Kind:      kind,
				Receiver:  recv,
				StartLine: start,
				EndLine:   end,
				Signature: lineAt(lines, start),
			})
		case *ast.GenDecl:
			kind := ""
			switch d.Tok {
			case token.TYPE:
				kind = "type"
			case token.CONST:
				kind = "const"
			case token.VAR:
				kind = "var"
			default:
				continue
			}
			for _, spec := range d.Specs {
				switch s := spec.(type) {
				case *ast.TypeSpec:
					if s.Name == nil {
						continue
					}
					start := fset.Position(s.Pos()).Line
					end := fset.Position(s.End()).Line
					spans = append(spans, SymbolSpan{
						Name:      s.Name.Name,
						QualName:  s.Name.Name,
						Kind:      kind,
						StartLine: start,
						EndLine:   end,
						Signature: lineAt(lines, start),
					})
				case *ast.ValueSpec:
					start := fset.Position(s.Pos()).Line
					end := fset.Position(s.End()).Line
					for _, name := range s.Names {
						if name == nil || name.Name == "_" {
							continue
						}
						spans = append(spans, SymbolSpan{
							Name:      name.Name,
							QualName:  name.Name,
							Kind:      kind,
							StartLine: start,
							EndLine:   end,
							Signature: lineAt(lines, start),
						})
					}
				}
			}
		}
	}
	return spans
}

func goReceiverName(expr ast.Expr) string {
	switch e := expr.(type) {
	case *ast.Ident:
		return e.Name
	case *ast.StarExpr:
		return goReceiverName(e.X)
	case *ast.IndexExpr:
		return goReceiverName(e.X)
	case *ast.IndexListExpr:
		return goReceiverName(e.X)
	case *ast.ParenExpr:
		return goReceiverName(e.X)
	}
	return ""
}

func lineAt(lines []string, oneBased int) string {
	if oneBased < 1 || oneBased > len(lines) {
		return ""
	}
	return strings.TrimSpace(lines[oneBased-1])
}

func extractBraceSymbols(lines []string, pats []outlinePattern) []SymbolSpan {
	var spans []SymbolSpan
	for i, l := range lines {
		for _, p := range pats {
			m := p.re.FindStringSubmatch(l)
			if m == nil || len(m) < 2 {
				continue
			}
			name := strings.TrimSpace(m[1])
			if name == "" {
				continue
			}
			end := scanBraceBlockEnd(lines, i)
			spans = append(spans, SymbolSpan{
				Name:      name,
				QualName:  name,
				Kind:      p.label,
				StartLine: i + 1,
				EndLine:   end + 1,
				Signature: strings.TrimSpace(l),
			})
			break
		}
	}
	return spans
}

// scanBraceBlockEnd finds the 0-based closing brace line for a block starting
// at startIdx, skipping string literals and // or /* */ comments.
func scanBraceBlockEnd(lines []string, startIdx int) int {
	limit := startIdx + maxBlockScanLines
	if limit > len(lines) {
		limit = len(lines)
	}
	depth := 0
	opened := false
	inBlockComment := false

	for i := startIdx; i < limit; i++ {
		line := lines[i]
		var quote byte
		escaped := false
		for j := 0; j < len(line); j++ {
			c := line[j]
			if inBlockComment {
				if c == '*' && j+1 < len(line) && line[j+1] == '/' {
					inBlockComment = false
					j++
				}
				continue
			}
			if quote != 0 {
				if escaped {
					escaped = false
					continue
				}
				if c == '\\' && quote != '`' {
					escaped = true
					continue
				}
				if c == quote {
					quote = 0
				}
				continue
			}
			if c == '/' && j+1 < len(line) {
				if line[j+1] == '/' {
					break
				}
				if line[j+1] == '*' {
					inBlockComment = true
					j++
					continue
				}
			}
			if c == '"' || c == '\'' || c == '`' {
				quote = c
				continue
			}
			if c == '{' {
				depth++
				opened = true
			} else if c == '}' {
				depth--
				if opened && depth <= 0 {
					return i
				}
			}
		}
		if !opened && i > startIdx+2 {
			// Single-line or brace-less declaration (e.g. type alias, const).
			return startIdx
		}
	}
	if !opened {
		return startIdx
	}
	return limit - 1
}

func extractIndentSymbols(lines []string, pats []outlinePattern) []SymbolSpan {
	var spans []SymbolSpan
	for i, l := range lines {
		for _, p := range pats {
			m := p.re.FindStringSubmatch(l)
			if m == nil || len(m) < 2 {
				continue
			}
			name := strings.TrimSpace(m[1])
			baseIndent := leadingSpaces(l)
			end := i
			limit := i + maxBlockScanLines
			if limit > len(lines) {
				limit = len(lines)
			}
			for j := i + 1; j < limit; j++ {
				trimmed := strings.TrimSpace(lines[j])
				if trimmed == "" || strings.HasPrefix(trimmed, "#") {
					continue
				}
				if leadingSpaces(lines[j]) <= baseIndent {
					break
				}
				end = j
			}
			spans = append(spans, SymbolSpan{
				Name:      name,
				QualName:  name,
				Kind:      p.label,
				StartLine: i + 1,
				EndLine:   end + 1,
				Signature: strings.TrimSpace(l),
			})
			break
		}
	}
	return spans
}

func leadingSpaces(s string) int {
	n := 0
	for i := 0; i < len(s); i++ {
		if s[i] == ' ' {
			n++
		} else if s[i] == '\t' {
			n += 4
		} else {
			break
		}
	}
	return n
}

func extractMarkdownSymbols(lines []string) []SymbolSpan {
	type heading struct {
		level int
		title string
		line  int
	}
	var hs []heading
	for i, l := range lines {
		if m := mdPattern.FindStringSubmatch(l); m != nil {
			hs = append(hs, heading{
				level: len(m[1]),
				title: strings.TrimSpace(m[2]),
				line:  i + 1,
			})
		}
	}
	spans := make([]SymbolSpan, len(hs))
	for i, h := range hs {
		end := len(lines)
		for j := i + 1; j < len(hs); j++ {
			if hs[j].level <= h.level {
				end = hs[j].line - 1
				break
			}
		}
		if end < h.line {
			end = h.line
		}
		spans[i] = SymbolSpan{
			Name:      h.title,
			QualName:  h.title,
			Kind:      "section",
			StartLine: h.line,
			EndLine:   end,
			Signature: strings.Repeat("#", h.level) + " " + h.title,
		}
	}
	return spans
}

// resolveSymbol matches query against extracted spans by QualName or Name.
// Returns matched spans; when empty, returns up to 5 closest suggestions.
func resolveSymbol(spans []SymbolSpan, query string) ([]SymbolSpan, []string) {
	q := strings.TrimSpace(query)
	var exactQual, exactName []SymbolSpan
	for _, s := range spans {
		if s.QualName == q {
			exactQual = append(exactQual, s)
		} else if s.Name == q {
			exactName = append(exactName, s)
		}
	}
	if len(exactQual) > 0 {
		return exactQual, nil
	}
	if len(exactName) > 0 {
		return exactName, nil
	}
	// Case-insensitive exact match fallback before suggestions.
	ql := strings.ToLower(q)
	var ciMatches []SymbolSpan
	for _, s := range spans {
		if strings.ToLower(s.QualName) == ql || strings.ToLower(s.Name) == ql {
			ciMatches = append(ciMatches, s)
		}
	}
	if len(ciMatches) > 0 {
		return ciMatches, nil
	}
	var suggestions []string
	seen := make(map[string]bool)
	for _, s := range spans {
		if strings.Contains(strings.ToLower(s.QualName), ql) || strings.Contains(ql, strings.ToLower(s.Name)) {
			if !seen[s.QualName] {
				seen[s.QualName] = true
				suggestions = append(suggestions, fmt.Sprintf("%s@%d", s.QualName, s.StartLine))
				if len(suggestions) >= 5 {
					break
				}
			}
		}
	}
	return nil, suggestions
}

// buildSkeletonOutline renders a compact grouped symbol index (e.g.
// "types: Foo@17, Bar@25" / "methods(Registry): Call@240, Stats@355")
// reducing outline bytes ~3-4x vs full signature mode.
func buildSkeletonOutline(relPath, content string) string {
	lines := strings.Split(content, "\n")
	spans := extractSymbols(relPath, content)
	if len(spans) == 0 {
		return buildOutline(relPath, content)
	}

	var (
		types     []string
		funcs     []string
		consts    []string
		vars      []string
		classes   []string
		impls     []string
		sections  []string
		other     []string
		recvOrder []string
		byRecv    = make(map[string][]string)
	)

	for _, s := range spans {
		entry := fmt.Sprintf("%s@%d", s.Name, s.StartLine)
		switch s.Kind {
		case "type":
			types = append(types, entry)
		case "func", "fn", "def":
			funcs = append(funcs, entry)
		case "method":
			if s.Receiver != "" {
				if _, ok := byRecv[s.Receiver]; !ok {
					recvOrder = append(recvOrder, s.Receiver)
				}
				byRecv[s.Receiver] = append(byRecv[s.Receiver], entry)
			} else {
				funcs = append(funcs, entry)
			}
		case "const":
			consts = append(consts, entry)
		case "var":
			vars = append(vars, entry)
		case "class":
			classes = append(classes, entry)
		case "impl", "mod":
			impls = append(impls, entry)
		case "section":
			sections = append(sections, entry)
		default:
			other = append(other, entry)
		}
	}

	var out []string
	out = append(out, fmt.Sprintf("(%d lines, %d symbols)", len(lines), len(spans)))
	emit := func(label string, items []string) {
		if len(items) == 0 {
			return
		}
		if len(items) > 40 {
			items = append(items[:40], fmt.Sprintf("+%d more", len(items)-40))
		}
		out = append(out, label+": "+strings.Join(items, ", "))
	}
	emit("types", types)
	emit("classes", classes)
	emit("impls", impls)
	emit("funcs", funcs)
	for _, r := range recvOrder {
		emit("methods("+r+")", byRecv[r])
	}
	emit("consts", consts)
	emit("vars", vars)
	emit("sections", sections)
	emit("other", other)
	return strings.Join(out, "\n")
}
