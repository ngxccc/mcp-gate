package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"go/parser"
	"go/scanner"
	"go/token"
	"path/filepath"
	"slices"
	"strings"
)

const (
	MaxDiagnosticBytes = 2048
	MaxDiagnosticItems = 20

	DiagSeverityError   = 1
	DiagSeverityWarning = 2
	DiagSeverityInfo    = 3
	DiagSeverityHint    = 4
)

// Diagnostic represents a single compiler, typechecker, or syntax issue.
type Diagnostic struct {
	File     string
	Line     int // 1-based
	Col      int // 1-based
	Severity int // 1=ERROR, 2=WARN, 3=INFO, 4=HINT
	Source   string
	Message  string
}

type editedFile struct {
	abs     string
	rel     string
	content []byte
}

// checkBuiltinSyntax runs zero-cost in-process syntax validation (<1ms) for
// languages supported directly by Go's standard library (.go and .json).
func checkBuiltinSyntax(rel string, content []byte) []Diagnostic {
	switch strings.ToLower(filepath.Ext(rel)) {
	case ".go":
		return checkGoSyntax(rel, content)
	case ".json":
		return checkJSONSyntax(rel, content)
	default:
		return nil
	}
}

func checkGoSyntax(rel string, content []byte) []Diagnostic {
	fset := token.NewFileSet()
	_, err := parser.ParseFile(fset, rel, content, parser.AllErrors)
	if err == nil {
		return nil
	}
	var errList scanner.ErrorList
	if errors.As(err, &errList) {
		out := make([]Diagnostic, 0, len(errList))
		for _, e := range errList {
			out = append(out, Diagnostic{
				File:     rel,
				Line:     e.Pos.Line,
				Col:      e.Pos.Column,
				Severity: DiagSeverityError,
				Source:   "go/parser",
				Message:  e.Msg,
			})
		}
		return out
	}
	return []Diagnostic{{
		File:     rel,
		Line:     1,
		Col:      1,
		Severity: DiagSeverityError,
		Source:   "go/parser",
		Message:  err.Error(),
	}}
}

func checkJSONSyntax(rel string, content []byte) []Diagnostic {
	if json.Valid(content) {
		return nil
	}
	var v any
	err := json.Unmarshal(content, &v)
	if err == nil {
		return nil
	}
	line, col := 1, 1
	var se *json.SyntaxError
	if errors.As(err, &se) && se.Offset > 0 {
		line, col = offsetToLineCol(content, int(se.Offset))
	}
	return []Diagnostic{{
		File:     rel,
		Line:     line,
		Col:      col,
		Severity: DiagSeverityError,
		Source:   "json",
		Message:  err.Error(),
	}}
}

func offsetToLineCol(data []byte, offset int) (int, int) {
	if offset < 0 {
		offset = 0
	}
	if offset > len(data) {
		offset = len(data)
	}
	line, col := 1, 1
	for i := 0; i < offset; i++ {
		if data[i] == '\n' {
			line++
			col = 1
		} else {
			col++
		}
	}
	return line, col
}

// collectPostEditDiagnostics runs Tier 1 built-in syntax checks and (when enabled)
// Tier 2 opt-in LSP diagnostics on written files, returning a compact formatted block
// or "" when no errors/warnings were found.
func (r *Registry) collectPostEditDiagnostics(ctx context.Context, files []editedFile) string {
	if len(files) == 0 {
		return ""
	}
	ws, wsErr := r.workspaceOf(ctx)
	lspEnabled := r.cfg != nil && r.cfg.Snapshot().LSPEnabled && wsErr == nil && r.lsp != nil

	var all []Diagnostic
	for _, f := range files {
		builtin := checkBuiltinSyntax(f.rel, f.content)
		var lspDiags []Diagnostic
		if lspEnabled {
			if d, ok := r.lsp.DiagnoseFile(ctx, ws.Path, f.abs, f.rel, f.content); ok {
				lspDiags = d
			}
		}
		if len(lspDiags) > 0 {
			all = append(all, lspDiags...)
		} else if len(builtin) > 0 {
			all = append(all, builtin...)
		}
	}
	return formatDiagnostics(all)
}

func formatDiagnostics(raw []Diagnostic) string {
	if len(raw) == 0 {
		return ""
	}
	// Keep only ERROR and WARN to avoid noisy hints/info in tool output.
	filtered := make([]Diagnostic, 0, len(raw))
	seen := make(map[string]struct{}, len(raw))
	for _, d := range raw {
		if d.Severity <= 0 {
			d.Severity = DiagSeverityError
		}
		if d.Severity > DiagSeverityWarning {
			continue
		}
		d.Message = strings.TrimSpace(strings.ReplaceAll(d.Message, "\n", " "))
		if d.Message == "" {
			continue
		}
		key := fmt.Sprintf("%s:%d:%d:%d:%s", d.File, d.Line, d.Col, d.Severity, d.Message)
		if _, dup := seen[key]; dup {
			continue
		}
		seen[key] = struct{}{}
		filtered = append(filtered, d)
	}
	if len(filtered) == 0 {
		return ""
	}

	slices.SortFunc(filtered, func(a, b Diagnostic) int {
		if a.Severity != b.Severity {
			return a.Severity - b.Severity
		}
		if c := strings.Compare(a.File, b.File); c != 0 {
			return c
		}
		if a.Line != b.Line {
			return a.Line - b.Line
		}
		return a.Col - b.Col
	})

	errCount, warnCount := 0, 0
	for _, d := range filtered {
		if d.Severity == DiagSeverityError {
			errCount++
		} else {
			warnCount++
		}
	}

	var b strings.Builder
	fmt.Fprintf(&b, "DIAGNOSTICS (%d error(s), %d warning(s)):", errCount, warnCount)
	shown := 0
	for _, d := range filtered {
		if shown >= MaxDiagnosticItems {
			break
		}
		sev := "ERROR"
		if d.Severity == DiagSeverityWarning {
			sev = "WARN"
		}
		srcTag := ""
		if d.Source != "" {
			srcTag = " (" + d.Source + ")"
		}
		line := fmt.Sprintf("\n  %s:%d:%d [%s]%s %s", d.File, max(1, d.Line), max(1, d.Col), sev, srcTag, truncateRunes(d.Message, 180))
		if b.Len()+len(line)+48 > MaxDiagnosticBytes {
			break
		}
		b.WriteString(line)
		shown++
	}
	if shown < len(filtered) {
		fmt.Fprintf(&b, "\n  ... (+%d more diagnostic(s))", len(filtered)-shown)
	}
	return b.String()
}
