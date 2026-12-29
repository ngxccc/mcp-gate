package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

func TestUTF8LineBoundaryAndHeadTailFold(t *testing.T) {
	// Multi-byte UTF-8 (Vietnamese + emoji) must never produce invalid UTF-8.
	multi := strings.Repeat("Xin chào thế giới 🚀 dòng dữ liệu dài\n", 120)
	cut := cutUTF8LineBoundary(multi, 250)
	if !utf8.ValidString(cut) || len(cut) > 250 {
		t.Fatalf("invalid cut: valid=%v len=%d", utf8.ValidString(cut), len(cut))
	}
	tail := tailUTF8LineBoundary(multi, 250)
	if !utf8.ValidString(tail) || len(tail) > 250 {
		t.Fatalf("invalid tail: valid=%v len=%d", utf8.ValidString(tail), len(tail))
	}

	// Head-tail folding must preserve both head header and tail failure summary.
	var logBuf strings.Builder
	logBuf.WriteString("=== RUN TestSuiteStart\n")
	for i := 0; i < 400; i++ {
		fmt.Fprintf(&logBuf, "noise line %04d: verbose compilation or test output padding...\n", i)
	}
	logBuf.WriteString("--- FAIL: TestCriticalAssertion (0.01s)\n    expected 42, got 0\nFAIL\tmcp-gate/pkg\t0.123s\n")

	folded := foldHeadTail(logBuf.String(), 1200, 0.25)
	if !utf8.ValidString(folded) {
		t.Fatal("folded output is not valid UTF-8")
	}
	if len(folded) > 1200 {
		t.Fatalf("folded len %d exceeds budget 1200", len(folded))
	}
	if !strings.Contains(folded, "TestSuiteStart") {
		t.Fatalf("folded output missing head:\n%s", folded)
	}
	if !strings.Contains(folded, "FAIL: TestCriticalAssertion") || !strings.Contains(folded, "expected 42, got 0") {
		t.Fatalf("folded output missing tail failure summary:\n%s", folded)
	}
	if !strings.Contains(folded, "folded ") || !strings.Contains(folded, "lines omitted") {
		t.Fatalf("folded output missing omission marker:\n%s", folded)
	}
}

func TestInlineBudgetDefaultCapAndSpillToFile(t *testing.T) {
	reg, cfg, dir := newTestRegistry(t)
	ctx := context.Background()

	big := strings.Repeat("0123456789abcdef0123456789abcdef\n", 600) // ~19.8 KB
	if err := os.WriteFile(filepath.Join(dir, "huge.log"), []byte(big), 0o644); err != nil {
		t.Fatal(err)
	}

	// 1. Default read_file enforces DefaultInlineBytes (~8.8 KB) without writing any spill file.
	out, err := reg.Call(ctx, "read_file", json.RawMessage(`{"path":"huge.log"}`))
	if err != nil {
		t.Fatalf("read_file failed: %v", err)
	}
	if len(out) > DefaultInlineBytes {
		t.Fatalf("read_file len = %d, want <= %d", len(out), DefaultInlineBytes)
	}
	if _, err := os.Stat(filepath.Join(dir, SpillDirRel)); !os.IsNotExist(err) {
		t.Fatal("read_file without spill:true must not create .mcp-gate/spill")
	}

	// 2. Opt-in spill:true writes full output to .mcp-gate/spill and adds .gitignore.
	spilledOut, err := reg.Call(ctx, "read_file", json.RawMessage(`{"path":"huge.log","spill":true}`))
	if err != nil {
		t.Fatalf("read_file spill failed: %v", err)
	}
	if len(spilledOut) > DefaultInlineBytes {
		t.Fatalf("spilled read_file len = %d, want <= %d", len(spilledOut), DefaultInlineBytes)
	}
	if !strings.Contains(spilledOut, ".mcp-gate/spill/") {
		t.Fatalf("expected spill path in footer, got:\n%s", spilledOut[len(spilledOut)-200:])
	}
	gi, err := os.ReadFile(filepath.Join(dir, ".mcp-gate", ".gitignore"))
	if err != nil || strings.TrimSpace(string(gi)) != "*" {
		t.Fatalf("expected .mcp-gate/.gitignore with '*', got %q err=%v", string(gi), err)
	}
	entries, err := os.ReadDir(filepath.Join(dir, SpillDirRel))
	if err != nil || len(entries) != 1 {
		t.Fatalf("expected 1 spill file, got %d err=%v", len(entries), err)
	}
	spillRel := SpillDirRel + "/" + entries[0].Name()
	sliceOut, err := reg.Call(ctx, "read_slices", json.RawMessage(fmt.Sprintf(`{"lineRanges":[%q]}`, spillRel+":1-5")))
	if err != nil || !strings.Contains(sliceOut, "0123456789abcdef") {
		t.Fatalf("failed to inspect spilled file via read_slices: %v\n%s", err, sliceOut)
	}

	// 3. Read-only mode must NOT write new spill files even when spill:true is passed.
	ro := true
	cfg.UpdateSettings(&ro, nil, nil, nil, nil)
	roOut, err := reg.Call(ctx, "read_file", json.RawMessage(`{"path":"huge.log","spill":true}`))
	if err != nil {
		t.Fatalf("read_file in read-only mode failed: %v", err)
	}
	if !strings.Contains(roOut, "read-only") {
		t.Fatalf("expected read-only spill notice, got tail: %s", roOut[len(roOut)-120:])
	}
	entriesAfter, _ := os.ReadDir(filepath.Join(dir, SpillDirRel))
	if len(entriesAfter) != 1 {
		t.Fatalf("expected no new spill file in read-only mode, got %d", len(entriesAfter))
	}
}

func TestPruneSpillDirTTLAndMaxFiles(t *testing.T) {
	dir := t.TempDir()
	spillAbs := filepath.Join(dir, SpillDirRel)
	if err := os.MkdirAll(spillAbs, 0o700); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	// Create 1 expired file + 35 recent files.
	oldFile := filepath.Join(spillAbs, "old.txt")
	_ = os.WriteFile(oldFile, []byte("old"), 0o600)
	_ = os.Chtimes(oldFile, now.Add(-2*SpillTTL), now.Add(-2*SpillTTL))

	for i := 0; i < SpillMaxFiles+3; i++ {
		p := filepath.Join(spillAbs, fmt.Sprintf("f-%02d.txt", i))
		_ = os.WriteFile(p, []byte("x"), 0o600)
		mt := now.Add(-time.Duration(SpillMaxFiles+3-i) * time.Second)
		_ = os.Chtimes(p, mt, mt)
	}

	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	pruneSpillDir(root, now)

	entries, err := os.ReadDir(spillAbs)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != SpillMaxFiles-1 {
		t.Fatalf("expected %d files after prune, got %d", SpillMaxFiles-1, len(entries))
	}
	if _, err := os.Stat(oldFile); !os.IsNotExist(err) {
		t.Fatal("expired spill file was not pruned")
	}
}

func TestReadSlicesSymbolLookupMultiLang(t *testing.T) {
	reg, _, dir := newTestRegistry(t)
	ctx := context.Background()

	goSrc := `package demo

type Cache[K comparable, V any] struct {
	items map[K]V
}

func (c *Cache[K, V]) Get(k K) (V, bool) {
	v, ok := c.items[k]
	return v, ok
}

func Helper(x int) int {
	return x * 2
}
`
	tsSrc := `export interface User {
  id: string;
  name: string;
}

export function greetUser(u: User): string {
  const brace = "{ not a real brace }";
  return brace + u.name;
}
`
	pySrc := `class Worker:
    def run(self):
        return "running"

def standalone(n):
    total = 0
    for i in range(n):
        total += i
    return total
`
	mdSrc := `# Overview
Intro text.

## Architecture
Details here.

### Details
Sub details.

## Usage
Run it.
`
	_ = os.WriteFile(filepath.Join(dir, "cache.go"), []byte(goSrc), 0o644)
	_ = os.WriteFile(filepath.Join(dir, "user.ts"), []byte(tsSrc), 0o644)
	_ = os.WriteFile(filepath.Join(dir, "worker.py"), []byte(pySrc), 0o644)
	_ = os.WriteFile(filepath.Join(dir, "doc.md"), []byte(mdSrc), 0o644)

	out, err := reg.Call(ctx, "read_slices", json.RawMessage(`{
		"lineRanges": [
			"cache.go::Cache.Get,Helper,MissingSym",
			"user.ts::greetUser",
			"worker.py::standalone",
			"doc.md::Architecture"
		]
	}`))
	if err != nil {
		t.Fatalf("read_slices failed: %v", err)
	}
	for _, want := range []string{
		"cache.go::Cache.Get",
		"v, ok := c.items[k]",
		"cache.go::Helper",
		"return x * 2",
		"cache.go::MissingSym",
		"symbol not found",
		"user.ts::greetUser",
		"return brace + u.name;",
		"worker.py::standalone",
		"return total",
		"doc.md::Architecture",
		"Sub details.",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("read_slices missing %q in:\n%s", want, out)
		}
	}
	// Ensure doc.md::Architecture did not bleed into "## Usage".
	if strings.Contains(out, "Run it.") {
		t.Fatalf("markdown section bled past next equal-level heading:\n%s", out)
	}
}

func TestQuickOutlineSkeletonMode(t *testing.T) {
	reg, _, dir := newTestRegistry(t)
	ctx := context.Background()

	var b strings.Builder
	b.WriteString("package demo\n\ntype Service struct{ name string }\n\n")
	for i := 1; i <= 15; i++ {
		fmt.Fprintf(&b, "func (s *Service) Method%02d(ctx string, arg1 int, arg2 string) (string, error) {\n\treturn s.name, nil\n}\n\n", i)
	}
	_ = os.WriteFile(filepath.Join(dir, "service.go"), []byte(b.String()), 0o644)

	full, err := reg.Call(ctx, "quick_outline", json.RawMessage(`{"paths":["service.go"],"mode":"full"}`))
	if err != nil {
		t.Fatalf("full outline failed: %v", err)
	}
	skel, err := reg.Call(ctx, "quick_outline", json.RawMessage(`{"paths":["service.go"],"mode":"skeleton"}`))
	if err != nil {
		t.Fatalf("skeleton outline failed: %v", err)
	}
	if len(skel) >= len(full) {
		t.Fatalf("expected skeleton (%d B) < full (%d B)\nskeleton:\n%s", len(skel), len(full), skel)
	}
	if !strings.Contains(skel, "types: Service@") || !strings.Contains(skel, "methods(Service): Method01@") {
		t.Fatalf("unexpected skeleton format:\n%s", skel)
	}
}

func TestBatchSearchFileTypeAndMtimeSort(t *testing.T) {
	reg, _, dir := newTestRegistry(t)
	ctx := context.Background()

	oldPath := filepath.Join(dir, "aaa_old.go")
	newPath := filepath.Join(dir, "zzz_new.go")
	tsPath := filepath.Join(dir, "other.ts")
	_ = os.WriteFile(oldPath, []byte("package demo\nconst Needle = 1\n"), 0o644)
	_ = os.WriteFile(newPath, []byte("package demo\nconst Needle = 2\n"), 0o644)
	_ = os.WriteFile(tsPath, []byte("export const Needle = 3;\n"), 0o644)

	oldTime := time.Now().Add(-2 * time.Hour)
	newTime := time.Now()
	_ = os.Chtimes(oldPath, oldTime, oldTime)
	_ = os.Chtimes(newPath, newTime, newTime)

	// 1. fileType=go must exclude other.ts, and sortBy=mtime must put zzz_new.go before aaa_old.go.
	out, err := reg.Call(ctx, "batch_search", json.RawMessage(`{
		"queries": [
			{"type":"text","pattern":"Needle","fileType":"go","sortBy":"mtime"}
		]
	}`))
	if err != nil {
		t.Fatalf("batch_search failed: %v", err)
	}
	if strings.Contains(out, "other.ts") {
		t.Fatalf("fileType=go leaked other.ts:\n%s", out)
	}
	idxNew := strings.Index(out, "zzz_new.go")
	idxOld := strings.Index(out, "aaa_old.go")
	if idxNew < 0 || idxOld < 0 || idxNew > idxOld {
		t.Fatalf("expected zzz_new.go before aaa_old.go under sortBy=mtime:\n%s", out)
	}

	// 2. Pure-Go search fallback must match the same behavior.
	ws, _ := reg.cfg.ResolveWorkspace("")
	wsCtx := WithWorkspace(ctx, ws)
	exts, _ := resolveFileTypeExts("go")
	goOut, err := reg.runGoSearch(wsCtx, dir, searchQuery{
		Type:     "text",
		Pattern:  "Needle",
		FileType: "go",
		SortBy:   "mtime",
	}, exts, true, 40)
	if err != nil {
		t.Fatalf("runGoSearch failed: %v", err)
	}
	if strings.Contains(goOut, "other.ts") {
		t.Fatalf("runGoSearch fileType=go leaked other.ts:\n%s", goOut)
	}
	if strings.Index(goOut, "zzz_new.go") > strings.Index(goOut, "aaa_old.go") {
		t.Fatalf("runGoSearch sortBy=mtime order wrong:\n%s", goOut)
	}

	// 3. Invalid fileType (flag injection attempt) must be rejected cleanly.
	badOut, err := reg.Call(ctx, "batch_search", json.RawMessage(`{
		"queries": [{"type":"text","pattern":"Needle","fileType":"--pre=sh"}]
	}`))
	if err != nil {
		t.Fatalf("batch_search unexpected top-level error: %v", err)
	}
	if !strings.Contains(badOut, "invalid fileType") {
		t.Fatalf("expected invalid fileType error, got:\n%s", badOut)
	}
}

func TestRunChecksHeadTailPreservesTailFailure(t *testing.T) {
	reg, cfg, dir := newTestRegistry(t)
	ctx := context.Background()
	ro, sh := false, true
	cfg.UpdateSettings(&ro, &sh, nil, nil, []string{"go"})

	// Create a failing Go test that emits >4 KB of log lines before failing at the tail.
	_ = os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module faildemo\n\ngo 1.24\n"), 0o644)
	testSrc := `package faildemo

import (
	"fmt"
	"testing"
)

func TestNoisyFailure(t *testing.T) {
	for i := 0; i < 120; i++ {
		fmt.Printf("noisy setup line %03d: 0123456789abcdef0123456789abcdef\n", i)
	}
	t.Fatal("TAIL_FAILURE_SENTINEL: assertion broke at the end")
}
`
	_ = os.WriteFile(filepath.Join(dir, "fail_test.go"), []byte(testSrc), 0o644)

	out, err := reg.Call(ctx, "run_checks", json.RawMessage(`{
		"commands": [{"name":"unit","command":"go test -v ./..."}],
		"maxChars": 1500
	}`))
	if err != nil {
		t.Fatalf("run_checks failed: %v", err)
	}
	if len(out) > 1500 {
		t.Fatalf("run_checks len = %d, want <= 1500", len(out))
	}
	if !strings.Contains(out, "TAIL_FAILURE_SENTINEL") {
		t.Fatalf("run_checks head-tail fold dropped tail failure sentinel:\n%s", out)
	}
}

func TestRunChecksDynamicBudgetAndExecuteCommandOverride(t *testing.T) {
	reg, cfg, dir := newTestRegistry(t)
	ctx := context.Background()
	ro, sh := false, true
	cfg.UpdateSettings(&ro, &sh, nil, nil, []string{"go"})

	_ = os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module budgetdemo\n\ngo 1.24\n"), 0o644)
	testSrc := `package budgetdemo

import (
	"fmt"
	"testing"
)

func TestPass(t *testing.T) {}

func TestFailMedium(t *testing.T) {
	for i := 0; i < 80; i++ {
		fmt.Printf("mid line %03d: 0123456789abcdef0123456789abcdef0123456789\n", i)
	}
	t.Fatal("MEDIUM_FAIL_END")
}
`
	_ = os.WriteFile(filepath.Join(dir, "demo_test.go"), []byte(testSrc), 0o644)

	// 1. In a 3-check batch (2 PASS + 1 FAIL ~4.6 KB), the failing command must NOT be
	// choked by the old 2500 B per-command cap because the total fits in DefaultInlineBytes (8.8 KB).
	out, err := reg.Call(ctx, "run_checks", json.RawMessage(`{
		"commands": [
			{"name":"p1","command":"go test -run TestPass ./..."},
			{"name":"p2","command":"go test -run TestPass ./..."},
			{"name":"f1","command":"go test -v -run TestFailMedium ./..."}
		]
	}`))
	if err != nil {
		t.Fatalf("run_checks failed: %v", err)
	}
	if strings.Contains(out, "folded ") || strings.Contains(out, "[truncated") {
		t.Fatalf("expected single failing check (~4.6 KB) in 3-check batch not to truncate:\n%s", out)
	}
	if !strings.Contains(out, "mid line 040") || !strings.Contains(out, "MEDIUM_FAIL_END") {
		t.Fatalf("expected full middle and tail output from failing check:\n%s", out)
	}

	// 2. execute_command honors maxChars above DefaultInlineBytes and spill:true.
	bigTest := `package budgetdemo

import (
	"fmt"
	"testing"
)

func TestBig(t *testing.T) {
	for i := 0; i < 240; i++ {
		fmt.Printf("big line %03d: 0123456789abcdef0123456789abcdef0123456789\n", i)
	}
}
`
	_ = os.WriteFile(filepath.Join(dir, "big_test.go"), []byte(bigTest), 0o644)
	wideOut, err := reg.Call(ctx, "execute_command", json.RawMessage(`{
		"command":"go test -v -run TestBig ./...",
		"maxChars":20000
	}`))
	if err != nil {
		t.Fatalf("execute_command maxChars=20000 failed: %v", err)
	}
	if strings.Contains(wideOut, "[truncated") {
		t.Fatalf("expected execute_command with maxChars=20000 not to truncate (len=%d)", len(wideOut))
	}
	spilledOut, err := reg.Call(ctx, "execute_command", json.RawMessage(`{
		"command":"go test -v -run TestBig ./...",
		"maxChars":1500,
		"spill":true
	}`))
	if err != nil {
		t.Fatalf("execute_command spill failed: %v", err)
	}
	if !strings.Contains(spilledOut, ".mcp-gate/spill/") {
		t.Fatalf("expected spill path in execute_command output:\n%s", spilledOut)
	}
}

func TestReadSlicesNextRangeHint(t *testing.T) {
	kept := "### internal/app.go:1-120 (of 300)\n   1 | package app\n   2 | \n  45 | func foo() {}"
	got := readSlicesNextRangeHint(kept)
	want := "next: internal/app.go:46-120 or pass spill:true"
	if got != want {
		t.Fatalf("readSlicesNextRangeHint = %q, want %q", got, want)
	}
	if empty := readSlicesNextRangeHint("### internal/app.go:1-45 (of 45)\n  45 | end"); empty != "" {
		t.Fatalf("expected empty hint at end of range, got %q", empty)
	}
}

func TestReadSlicesBatchBudgetScaling(t *testing.T) {
	cases := [][2]int{
		{0, DefaultInlineBytes},
		{1, DefaultInlineBytes},
		{2, 13200},
		{3, 17600},
		{4, 22000},
		{5, DefaultBatchSliceCap},
		{10, DefaultBatchSliceCap},
	}
	for _, tc := range cases {
		if got := defaultReadSlicesBudget(tc[0]); got != tc[1] {
			t.Fatalf("defaultReadSlicesBudget(%d) = %d, want %d", tc[0], got, tc[1])
		}
	}

	reg, _, dir := newTestRegistry(t)
	ctx := context.Background()

	// Create 3 files (~4.2 KB each -> ~12.6 KB total): exceeds single-item 8.8 KB
	// default, but fits comfortably in the 3-item scaled default (17.6 KB).
	for i := 1; i <= 3; i++ {
		var b strings.Builder
		for line := 1; line <= 80; line++ {
			fmt.Fprintf(&b, "file%d_line_%03d_payload_0123456789abcdef0123456789\n", i, line)
		}
		if err := os.WriteFile(filepath.Join(dir, fmt.Sprintf("f%d.txt", i)), []byte(b.String()), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	out, err := reg.Call(ctx, "read_slices", json.RawMessage(`{"lineRanges":["f1.txt:1-80","f2.txt:1-80","f3.txt:1-80"]}`))
	if err != nil {
		t.Fatalf("read_slices batch failed: %v", err)
	}
	if strings.Contains(out, "[truncated") {
		t.Fatalf("expected 3-item batch (~12.6 KB) not to truncate under scaled default budget (len=%d)", len(out))
	}
	if !strings.Contains(out, "file3_line_080_payload") {
		t.Fatalf("expected final line of 3rd file in batch output")
	}

	// Explicit maxChars above the old 20 KB cap (up to MaxInlineOverride=32 KB) must be honored.
	big := strings.Repeat("0123456789abcdef0123456789abcdef0123456789abcdef\n", 550) // ~26.9 KB
	if err := os.WriteFile(filepath.Join(dir, "wide.txt"), []byte(big), 0o644); err != nil {
		t.Fatal(err)
	}
	wideOut, err := reg.Call(ctx, "read_slices", json.RawMessage(`{"lineRanges":["wide.txt:1-550"],"maxChars":30000}`))
	if err != nil {
		t.Fatalf("read_slices maxChars=30000 failed: %v", err)
	}
	if len(wideOut) <= 20000 || len(wideOut) > 30000 {
		t.Fatalf("expected maxChars=30000 to exceed old 20 KB cap and stay <=30 KB, got len=%d", len(wideOut))
	}
}

func TestScrubbedEnvStripsSecrets(t *testing.T) {
	base := []string{
		"PATH=/usr/bin",
		"HOME=/home/dev",
		"SSH_AUTH_SOCK=/tmp/agent.sock",
		"AWS_SECRET_ACCESS_KEY=supersecret",
		"OPENAI_API_KEY=sk-test",
		"CUSTOM_PASSWORD=pw",
		"MY_APP_API_KEY=abc",
		"GIT_CEILING_DIRECTORIES=/old",
	}
	got := scrubbedEnv(base, "GIT_CEILING_DIRECTORIES=/ws")
	joined := strings.Join(got, "\n")
	for _, keep := range []string{"PATH=/usr/bin", "HOME=/home/dev", "GIT_CEILING_DIRECTORIES=/ws"} {
		if !strings.Contains(joined, keep) {
			t.Fatalf("expected %q to remain in env:\n%s", keep, joined)
		}
	}
	for _, drop := range []string{"SSH_AUTH_SOCK", "AWS_SECRET_ACCESS_KEY", "OPENAI_API_KEY", "CUSTOM_PASSWORD", "MY_APP_API_KEY", "/old"} {
		if strings.Contains(joined, drop) {
			t.Fatalf("expected %q to be stripped from env:\n%s", drop, joined)
		}
	}
}
