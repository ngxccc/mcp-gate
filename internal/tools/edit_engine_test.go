package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestApplyHunksNoLineDriftAndOverlapRejection(t *testing.T) {
	src := strings.Join([]string{
		"line 1",
		"alpha := 1",
		"line 3",
		"line 4",
		"line 5",
		"line 6",
		"line 7",
		"beta := 2",
		"line 9",
	}, "\n") + "\n"

	// Hunk 1 expands 1 line into 6 lines; Hunk 2 uses original line 8 bounds.
	out, err := applyHunks(src, []editHunk{
		{
			Target:      "alpha := 1",
			Replacement: "alpha := 10\n// a1\n// a2\n// a3\n// a4\n// a5",
			StartLine:   2,
			EndLine:     2,
		},
		{
			Target:      "beta := 2",
			Replacement: "beta := 20",
			StartLine:   8,
			EndLine:     8,
		},
	})
	if err != nil {
		t.Fatalf("multi-hunk edit failed: %v", err)
	}
	if !strings.Contains(out, "alpha := 10\n// a1") || !strings.Contains(out, "beta := 20") {
		t.Fatalf("unexpected multi-hunk output:\n%s", out)
	}

	// Overlapping hunks must fail cleanly.
	_, err = applyHunks(src, []editHunk{
		{Target: "line 3\nline 4", Replacement: "X"},
		{Target: "line 4\nline 5", Replacement: "Y"},
	})
	if err == nil || !strings.Contains(err.Error(), "overlaps") {
		t.Fatalf("expected overlap error, got: %v", err)
	}
}

func TestApplyEditsPreservesModeBOMCRLFAndSymlink(t *testing.T) {
	reg, _, dir := newTestRegistry(t)
	ctx := context.Background()

	// 1. Preserve 0o755 executable permission on Unix.
	scriptPath := filepath.Join(dir, "run.sh")
	if err := os.WriteFile(scriptPath, []byte("#!/bin/sh\necho old\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := reg.Call(ctx, "apply_edits", json.RawMessage(`{
		"edits":[{"path":"run.sh","hunks":[{"target":"echo old","replacement":"echo new"}]}]
	}`)); err != nil {
		t.Fatalf("edit run.sh failed: %v", err)
	}
	if runtime.GOOS != "windows" {
		st, err := os.Stat(scriptPath)
		if err != nil {
			t.Fatal(err)
		}
		if st.Mode().Perm() != 0o755 {
			t.Fatalf("expected perm 0755 preserved, got %04o", st.Mode().Perm())
		}
	}

	// 2. Preserve UTF-8 BOM + CRLF line endings when editing with LF targets.
	winPath := filepath.Join(dir, "win.txt")
	winOrig := utf8BOM + "first line\r\nsecond line\r\nthird line\r\n"
	if err := os.WriteFile(winPath, []byte(winOrig), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := reg.Call(ctx, "apply_edits", json.RawMessage(`{
		"edits":[{"path":"win.txt","hunks":[{"target":"first line\nsecond line","replacement":"first line\nupdated line"}]}]
	}`)); err != nil {
		t.Fatalf("edit win.txt failed: %v", err)
	}
	gotWin, _ := os.ReadFile(winPath)
	wantWin := utf8BOM + "first line\r\nupdated line\r\nthird line\r\n"
	if string(gotWin) != wantWin {
		t.Fatalf("BOM/CRLF not preserved:\ngot:  %q\nwant: %q", string(gotWin), wantWin)
	}

	// 3. Preserve in-workspace symlink instead of replacing it with a regular file.
	if runtime.GOOS != "windows" {
		realPath := filepath.Join(dir, "real.txt")
		linkPath := filepath.Join(dir, "link.txt")
		if err := os.WriteFile(realPath, []byte("hello real\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(realPath, linkPath); err != nil {
			t.Fatal(err)
		}
		if _, err := reg.Call(ctx, "apply_edits", json.RawMessage(`{
			"edits":[{"path":"link.txt","hunks":[{"target":"hello real","replacement":"hello linked"}]}]
		}`)); err != nil {
			t.Fatalf("edit link.txt failed: %v", err)
		}
		linfo, err := os.Lstat(linkPath)
		if err != nil || linfo.Mode()&os.ModeSymlink == 0 {
			t.Fatalf("expected link.txt to remain a symlink, mode=%v err=%v", linfo.Mode(), err)
		}
		realData, _ := os.ReadFile(realPath)
		if string(realData) != "hello linked\n" {
			t.Fatalf("expected real.txt updated through symlink, got %q", string(realData))
		}
	}
}

func TestApplyHunksBoundedDriftRecovery(t *testing.T) {
	var b strings.Builder
	for i := 1; i <= 120; i++ {
		if i == 30 {
			b.WriteString("const NearTarget = 1\n")
		} else if i == 105 {
			b.WriteString("const FarTarget = 2\n")
		} else {
			fmt.Fprintf(&b, "// filler line %d\n", i)
		}
	}
	src := b.String()

	// Within 50-line drift (requested L10-12, actual L30 -> 18 lines away): must succeed.
	out, err := applyHunks(src, []editHunk{{
		Target:      "const NearTarget = 1",
		Replacement: "const NearTarget = 99",
		StartLine:   10,
		EndLine:     12,
	}})
	if err != nil {
		t.Fatalf("expected <=50-line drift recovery to succeed, got: %v", err)
	}
	if !strings.Contains(out, "const NearTarget = 99") {
		t.Fatal("drift recovery did not apply replacement")
	}

	// Beyond 50-line drift (requested L10-12, actual L105 -> 93 lines away): must fail.
	_, err = applyHunks(src, []editHunk{{
		Target:      "const FarTarget = 2",
		Replacement: "const FarTarget = 99",
		StartLine:   10,
		EndLine:     12,
	}})
	if err == nil {
		t.Fatal("expected >50-line drift target to be rejected")
	}
}

func TestApplyHunksUnicodeAndIndentNormalization(t *testing.T) {
	src := "package demo\n\nfunc Greet() string {\n\t// say 'hello' - world\n\treturn \"hi\"\n}\n"

	// Target has smart quotes, em-dash, trailing space, and 4 spaces instead of tab.
	out, err := applyHunks(src, []editHunk{{
		Target:      "    // say \u2018hello\u2019 \u2014 world  \n    return \u201chi\u201d",
		Replacement: "    // say 'hello' - updated\n    return \"bye\"",
	}})
	if err != nil {
		t.Fatalf("normalized fallback failed: %v", err)
	}
	// Must preserve original tab indentation from the file!
	if !strings.Contains(out, "\t// say 'hello' - updated\n\treturn \"bye\"") {
		t.Fatalf("expected original tab indentation preserved, got:\n%s", out)
	}
}

func TestApplyHunksMismatchDiagnosticSnippet(t *testing.T) {
	src := "package p\n\nfunc ComputeTotal(items []int) int {\n\tsum := 0\n\treturn sum\n}\n"
	_, err := applyHunks(src, []editHunk{{
		Target:      "func ComputeTotal(items []int) int {\n\tsum := 100\n}",
		Replacement: "x",
	}})
	if err == nil {
		t.Fatal("expected mismatch error")
	}
	msg := err.Error()
	if !strings.Contains(msg, "closest near L3") || !strings.Contains(msg, "ComputeTotal") {
		t.Fatalf("expected closest-line snippet in error, got:\n%s", msg)
	}
}

func TestBuildMultiHunkDiffSeparatesDistantChanges(t *testing.T) {
	var oldB, newB strings.Builder
	for i := 1; i <= 80; i++ {
		if i == 3 {
			oldB.WriteString("valA = 1\n")
			newB.WriteString("valA = 2\n")
		} else if i == 75 {
			oldB.WriteString("valB = 10\n")
			newB.WriteString("valB = 20\n")
		} else {
			fmt.Fprintf(&oldB, "unchanged line %d\n", i)
			fmt.Fprintf(&newB, "unchanged line %d\n", i)
		}
	}
	diff := buildCompactDiff("sample.go", oldB.String(), newB.String(), true, 2)
	if strings.Count(diff, "@@ ") != 2 {
		t.Fatalf("expected 2 separate diff hunks, got:\n%s", diff)
	}
	if strings.Contains(diff, "unchanged line 40") {
		t.Fatalf("diff should not include distant unchanged middle lines:\n%s", diff)
	}
}

func TestApplyHunksTier4TrimmedLineFallback(t *testing.T) {
	// Case A: JSX block where LLM omitted leading indent on line 0 only.
	jsx := "export function Tab() {\n  return (\n    <div>\n            <div className=\"grid grid-cols-3 gap-3\">\n              <div className=\"space-y-1\">\n                <Label htmlFor=\"quote-hours\" className=\"text-xs\">\n                  Hours\n                </Label>\n              </div>\n            </div>\n    </div>\n  )\n}\n"
	out, err := applyHunks(jsx, []editHunk{{
		Target:      "<div className=\"grid grid-cols-3 gap-3\">\n              <div className=\"space-y-1\">\n                <Label htmlFor=\"quote-hours\" className=\"text-xs\">\n                  Hours\n                </Label>\n              </div>\n            </div>",
		Replacement: "<div className=\"grid grid-cols-3 gap-3\">\n              <Field label=\"Hours\" htmlFor=\"quote-hours\" />\n            </div>",
	}})
	if err != nil {
		t.Fatalf("tier 4 line-0 missing indent failed: %v", err)
	}
	wantA := "            <div className=\"grid grid-cols-3 gap-3\">\n              <Field label=\"Hours\" htmlFor=\"quote-hours\" />\n            </div>"
	if !strings.Contains(out, wantA) {
		t.Fatalf("expected line-0 indent restored without double-indenting lines 1..N, got:\n%s", out)
	}

	// Case B: Nested line indentation drifted by 2 spaces inside target block.
	outB, err := applyHunks(jsx, []editHunk{{
		Target:      "  <div className=\"grid grid-cols-3 gap-3\">\n      <div className=\"space-y-1\">\n        <Label htmlFor=\"quote-hours\" className=\"text-xs\">\n          Hours\n        </Label>\n      </div>\n  </div>",
		Replacement: "  <div className=\"grid grid-cols-3 gap-3\">\n    <Field label=\"Hours\" />\n  </div>",
	}})
	if err != nil {
		t.Fatalf("tier 4 drifted nested indent failed: %v", err)
	}
	wantB := "            <div className=\"grid grid-cols-3 gap-3\">\n              <Field label=\"Hours\" />\n            </div>"
	if !strings.Contains(outB, wantB) {
		t.Fatalf("expected drifted nested block re-indented to file base indent, got:\n%s", outB)
	}

	// Case C: Ambiguous trimmed match must still fail rather than guess.
	dup := "func f() {\n    foo()\n      bar()\n}\nfunc g() {\n  foo()\n  bar()\n}\n"
	_, err = applyHunks(dup, []editHunk{{
		Target:      "foo()\n    bar()",
		Replacement: "baz()",
	}})
	if err == nil || !strings.Contains(err.Error(), "trimmed target matched 2 times") {
		t.Fatalf("expected ambiguity error for duplicate trimmed match, got: %v", err)
	}
}

func TestApplyHunksTier5CollapsedWhitespace(t *testing.T) {
	// Case A: Markdown table row with differing column alignment spaces.
	md := "# Manual\n| #   | Rule                             | Status |\n| --- | -------------------------------- | ------ |\n| 11  | One bot checks all the others    | active |\n"
	out, err := applyHunks(md, []editHunk{{
		Target:      "| 11 | One bot checks all the others | active |",
		Replacement: "| 11  | One bot checks all the others    | done   |",
	}})
	if err != nil {
		t.Fatalf("tier 5 markdown table match failed: %v", err)
	}
	if !strings.Contains(out, "| 11  | One bot checks all the others    | done   |") {
		t.Fatalf("unexpected markdown table output:\n%s", out)
	}

	// Case B: Aligned struct fields with differing internal spacing, preserving file indent.
	goSrc := "type Cfg struct {\n\tHost    string\n\tTimeout int\n}\n"
	outB, err := applyHunks(goSrc, []editHunk{{
		Target:      "  Host string\n  Timeout int",
		Replacement: "  Host    string\n  Timeout int\n  Retries int",
	}})
	if err != nil {
		t.Fatalf("tier 5 aligned struct match failed: %v", err)
	}
	if !strings.Contains(outB, "\tHost    string\n\tTimeout int\n\tRetries int") {
		t.Fatalf("expected tab indent preserved on tier 5 edit, got:\n%s", outB)
	}

	// Case C: Ambiguous collapsed-whitespace match must still fail closed with context.
	dup := "func a() {\n\tx :=   1\n}\nfunc b() {\n\tx := 1\n}\n"
	_, err = applyHunks(dup, []editHunk{{
		Target:      "x  :=  1",
		Replacement: "x := 2",
	}})
	if err == nil || !strings.Contains(err.Error(), "whitespace-collapsed target matched 2 times") {
		t.Fatalf("expected ambiguity error for duplicate collapsed-ws match, got: %v", err)
	}
	if !strings.Contains(err.Error(), "func a()") || !strings.Contains(err.Error(), "func b()") {
		t.Fatalf("expected per-hit context in ambiguity error, got:\n%v", err)
	}
}

func TestApplyHunksMultiMatchContextAndDeepDiffDiagnostic(t *testing.T) {
	// 1. Exact multi-match error includes enclosing context for each hit.
	src := "func alpha() error {\n\treturn err\n}\n\nfunc beta() error {\n\treturn err\n}\n"
	_, err := applyHunks(src, []editHunk{{
		Target:      "\treturn err",
		Replacement: "\treturn nil",
	}})
	if err == nil || !strings.Contains(err.Error(), "target matched 2 times") {
		t.Fatalf("expected multi-match error, got: %v", err)
	}
	if !strings.Contains(err.Error(), `after "func alpha() error {"`) || !strings.Contains(err.Error(), `after "func beta() error {"`) {
		t.Fatalf("expected enclosing context in multi-match error, got:\n%v", err)
	}

	// 2. Deep multi-line mismatch pinpoints the exact diverging line instead of stopping at line 3.
	deep := strings.Join([]string{
		"func run() {",
		"\tstep1()",
		"\tstep2()",
		"\tstep3()",
		"\tstep4()",
		"\tactualStep5()",
		"\tstep6()",
		"}",
	}, "\n") + "\n"
	_, err = applyHunks(deep, []editHunk{{
		Target:      "func run() {\n\tstep1()\n\tstep2()\n\tstep3()\n\tstep4()\n\tstaleStep5()\n\tstep6()\n}",
		Replacement: "func run() {}",
	}})
	if err == nil {
		t.Fatal("expected mismatch error")
	}
	msg := err.Error()
	if !strings.Contains(msg, "first diff at target line 6 vs file L6") || !strings.Contains(msg, "actualStep5()") {
		t.Fatalf("expected deep-diff diagnostic centered on L6, got:\n%s", msg)
	}
}
