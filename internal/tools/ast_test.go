package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func withMockAstGrep(t *testing.T, look func(string) (string, error), probe func(string) (string, error)) {
	t.Helper()
	origLook := astLookPath
	origProbe := astProbeVersion
	astLookPath = look
	if probe != nil {
		astProbeVersion = probe
	}
	resetAstGrepDetectionCache()
	t.Cleanup(func() {
		astLookPath = origLook
		astProbeVersion = origProbe
		resetAstGrepDetectionCache()
	})
}

func hasToolInList(list []ToolMeta, name string) bool {
	for _, m := range list {
		if m.Name == name {
			return true
		}
	}
	return false
}

func TestAstEditOmittedWhenBinaryAbsent(t *testing.T) {
	withMockAstGrep(t, func(string) (string, error) {
		return "", exec.ErrNotFound
	}, nil)

	reg, _, _ := newTestRegistry(t)
	if hasToolInList(reg.List(), "ast_edit") {
		t.Fatalf("ast_edit must be omitted from tools/list when ast-grep/sg is absent")
	}
	if _, err := reg.Call(context.Background(), "ast_edit", json.RawMessage(`{"pattern":"foo()"}`)); err == nil {
		t.Fatalf("expected error calling ast_edit when binary is absent")
	}
}

func TestAstEditRejectsShadowUtilsSGAndAcceptsAstGrepSG(t *testing.T) {
	// 1. /usr/bin/sg from shadow-utils must NOT trigger ast_edit exposure.
	withMockAstGrep(t, func(name string) (string, error) {
		if name == "sg" {
			return "/usr/bin/sg", nil
		}
		return "", exec.ErrNotFound
	}, func(string) (string, error) {
		return "sg: invalid option -- '-'", errors.New("exit status 1")
	})

	reg, _, _ := newTestRegistry(t)
	if hasToolInList(reg.List(), "ast_edit") {
		t.Fatalf("shadow-utils sg must not expose ast_edit")
	}

	// 2. sg returning ast-grep version MUST expose ast_edit.
	withMockAstGrep(t, func(name string) (string, error) {
		if name == "sg" {
			return "/usr/local/bin/sg", nil
		}
		return "", exec.ErrNotFound
	}, func(string) (string, error) {
		return "ast-grep 0.36.0\n", nil
	})
	if !hasToolInList(reg.List(), "ast_edit") {
		t.Fatalf("ast-grep sg must expose ast_edit")
	}
}

func TestAstEditHiddenInReadOnlyMode(t *testing.T) {
	withMockAstGrep(t, func(name string) (string, error) {
		if name == "ast-grep" {
			return "/usr/local/bin/ast-grep", nil
		}
		return "", exec.ErrNotFound
	}, nil)

	reg, cfg, _ := newTestRegistry(t)
	if !hasToolInList(reg.List(), "ast_edit") {
		t.Fatalf("expected ast_edit in writable mode")
	}
	ro := true
	cfg.UpdateSettings(&ro, nil, nil, nil, nil)
	if hasToolInList(reg.List(), "ast_edit") {
		t.Fatalf("ast_edit must be hidden when ReadOnly is enabled")
	}
	if _, err := reg.Call(context.Background(), "ast_edit", json.RawMessage(`{"pattern":"foo()"}`)); err == nil || !strings.Contains(err.Error(), "read-only") {
		t.Fatalf("expected read-only error, got %v", err)
	}
}

func TestApplyAstByteReplacementsNestedAndMulti(t *testing.T) {
	src := "a := foo(bar(1))\nb := foo(2)\n"
	r1 := "baz(bar(1))"
	rInner := "IGNORED"
	r2 := "baz(2)"
	matches := []astGrepMatch{
		{Range: astGrepRange{ByteOffset: astGrepByteOffset{Start: 5, End: 16}}, Replacement: &r1},
		{Range: astGrepRange{ByteOffset: astGrepByteOffset{Start: 9, End: 15}}, Replacement: &rInner}, // nested inside r1
		{Range: astGrepRange{ByteOffset: astGrepByteOffset{Start: 22, End: 28}}, Replacement: &r2},
	}

	got, applied, err := applyAstByteReplacements(src, matches)
	if err != nil {
		t.Fatalf("applyAstByteReplacements failed: %v", err)
	}
	if applied != 2 {
		t.Fatalf("applied = %d, want 2", applied)
	}
	want := "a := baz(bar(1))\nb := baz(2)\n"
	if got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}

func writeFakeAstGrepScript(t *testing.T, payloadJSON string) string {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("shell mock script test runs on POSIX")
	}
	scriptDir := t.TempDir()
	dataFile := filepath.Join(scriptDir, "payload.json")
	if err := os.WriteFile(dataFile, []byte(payloadJSON), 0o600); err != nil {
		t.Fatal(err)
	}
	binPath := filepath.Join(scriptDir, "ast-grep")
	script := fmt.Sprintf("#!/bin/sh\ncat %q\n", dataFile)
	if err := os.WriteFile(binPath, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return binPath
}

func TestAstEditSearchDryRunRewriteJailAndSpill(t *testing.T) {
	reg, _, dir := newTestRegistry(t)
	ctx := context.Background()

	src := "package main\n\n// This comment adds context lines for diff budget and spill testing in ast_edit.\nfunc a() {\n\toldCall(1)\n}\n\n// Another contextual comment block separating the second call site cleanly.\nfunc b() {\n\toldCall(2)\n}\n"
	filePath := filepath.Join(dir, "sample.go")
	if err := os.WriteFile(filePath, []byte(src), 0o755); err != nil {
		t.Fatal(err)
	}

	idx1 := strings.Index(src, "oldCall(1)")
	idx2 := strings.Index(src, "oldCall(2)")
	payload := fmt.Sprintf(`[
  {"text":"oldCall(1)","replacement":"newCall(1)","file":"sample.go","range":{"byteOffset":{"start":%d,"end":%d},"start":{"line":4,"column":1},"end":{"line":4,"column":11}}},
  {"text":"oldCall(2)","replacement":"newCall(2)","file":"sample.go","range":{"byteOffset":{"start":%d,"end":%d},"start":{"line":9,"column":1},"end":{"line":9,"column":11}}}
]`, idx1, idx1+len("oldCall(1)"), idx2, idx2+len("oldCall(2)"))

	fakeBin := writeFakeAstGrepScript(t, payload)
	withMockAstGrep(t, func(name string) (string, error) {
		if name == "ast-grep" {
			return fakeBin, nil
		}
		return "", exec.ErrNotFound
	}, nil)

	// 1. Path jail enforcement on input path.
	if _, err := reg.Call(ctx, "ast_edit", json.RawMessage(`{"pattern":"oldCall($X)","path":"../outside"}`)); err == nil {
		t.Fatalf("expected path jail error for ../outside")
	}

	// 2. Structural search mode (no rewrite) with maxMatches=1.
	searchOut, err := reg.Call(ctx, "ast_edit", json.RawMessage(`{"pattern":"oldCall($X)","language":"go","maxMatches":1}`))
	if err != nil {
		t.Fatalf("ast_edit search failed: %v", err)
	}
	if !strings.Contains(searchOut, "AST search: 2 match(es) (showing first 1)") || !strings.Contains(searchOut, "sample.go:5:2 | oldCall(1)") {
		t.Fatalf("unexpected search output:\n%s", searchOut)
	}

	// 3. Dry-run rewrite must show multi-hunk diff and NOT modify disk.
	dryOut, err := reg.Call(ctx, "ast_edit", json.RawMessage(`{"pattern":"oldCall($X)","rewrite":"newCall($X)","language":"go","dryRun":true}`))
	if err != nil {
		t.Fatalf("ast_edit dryRun failed: %v", err)
	}
	for _, want := range []string{"AST rewrite [DRY-RUN]: 2 replacement(s) across 1 file(s)", "-	oldCall(1)", "+	newCall(1)", "-	oldCall(2)", "+	newCall(2)"} {
		if !strings.Contains(dryOut, want) {
			t.Fatalf("dryRun output missing %q:\n%s", want, dryOut)
		}
	}
	afterDry, _ := os.ReadFile(filePath)
	if string(afterDry) != src {
		t.Fatalf("dryRun unexpectedly modified file on disk")
	}

	// 4. Tight inline budget + spill:true spills full diff to .mcp-gate/spill/.
	spillOut, err := reg.Call(ctx, "ast_edit", json.RawMessage(`{"pattern":"oldCall($X)","rewrite":"newCall($X)","dryRun":true,"maxChars":220,"spill":true}`))
	if err != nil {
		t.Fatalf("ast_edit spill dryRun failed: %v", err)
	}
	if !strings.Contains(spillOut, ".mcp-gate/spill/") {
		t.Fatalf("expected spill notice in output:\n%s", spillOut)
	}

	// 5. Real rewrite modifies file atomically and preserves 0755 mode.
	applyOut, err := reg.Call(ctx, "ast_edit", json.RawMessage(`{"pattern":"oldCall($X)","rewrite":"newCall($X)","language":"go"}`))
	if err != nil {
		t.Fatalf("ast_edit apply failed: %v", err)
	}
	if !strings.Contains(applyOut, "AST rewrite [APPLIED]: 2 replacement(s) across 1 file(s)") {
		t.Fatalf("unexpected apply output:\n%s", applyOut)
	}
	afterApply, _ := os.ReadFile(filePath)
	wantAfter := strings.ReplaceAll(src, "oldCall(", "newCall(")
	if string(afterApply) != wantAfter {
		t.Fatalf("file content after apply = %q, want %q", string(afterApply), wantAfter)
	}
	info, err := os.Stat(filePath)
	if err != nil {
		t.Fatal(err)
	}
	if mode := info.Mode().Perm(); mode != 0o755 {
		t.Fatalf("file mode after apply = %04o, want 0755", mode)
	}
}

func TestAstEditRejectsOutOfJailMatchOutput(t *testing.T) {
	reg, _, _ := newTestRegistry(t)
	payload := `[{"text":"x","replacement":"y","file":"../../etc/passwd","range":{"byteOffset":{"start":0,"end":1},"start":{"line":0,"column":0},"end":{"line":0,"column":1}}}]`
	fakeBin := writeFakeAstGrepScript(t, payload)
	withMockAstGrep(t, func(name string) (string, error) {
		if name == "ast-grep" {
			return fakeBin, nil
		}
		return "", exec.ErrNotFound
	}, nil)

	_, err := reg.Call(context.Background(), "ast_edit", json.RawMessage(`{"pattern":"x","rewrite":"y"}`))
	if err == nil || !strings.Contains(err.Error(), "outside workspace jail") {
		t.Fatalf("expected workspace jail error, got %v", err)
	}
}

func TestAstEditRealBinaryIfInstalled(t *testing.T) {
	resetAstGrepDetectionCache()
	if !isAstGrepAvailable() {
		t.Skip("ast-grep (sg) not installed on PATH")
	}
	reg, _, dir := newTestRegistry(t)
	ctx := context.Background()
	src := "package main\n\nfunc main() {\n\toldCall(\"hi\")\n}\n"
	p := filepath.Join(dir, "main.go")
	if err := os.WriteFile(p, []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}
	out, err := reg.Call(ctx, "ast_edit", json.RawMessage(`{"pattern":"oldCall($X)","rewrite":"newCall($X)","language":"go","dryRun":true}`))
	if err != nil {
		t.Fatalf("real ast-grep dryRun failed: %v", err)
	}
	if !strings.Contains(out, "+	newCall(\"hi\")") {
		t.Fatalf("unexpected real ast-grep diff:\n%s", out)
	}
}

func TestFormatMissingOptionalToolsTip(t *testing.T) {
	// All present -> empty tip.
	withMockAstGrep(t, func(name string) (string, error) {
		return "/usr/bin/" + name, nil
	}, nil)
	if tip := FormatMissingOptionalToolsTip(); tip != "" {
		t.Fatalf("expected empty tip when all tools present, got %q", tip)
	}

	// Missing ast-grep and fd -> concise tip naming only missing ones.
	withMockAstGrep(t, func(name string) (string, error) {
		if name == "rg" {
			return "/usr/bin/rg", nil
		}
		return "", exec.ErrNotFound
	}, nil)
	tip := FormatMissingOptionalToolsTip()
	if !strings.Contains(tip, "ast-grep (enables ast_edit)") || !strings.Contains(tip, "fd (faster file discovery)") || strings.Contains(tip, "rg (") {
		t.Fatalf("unexpected missing tools tip: %q", tip)
	}
}
