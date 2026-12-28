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
