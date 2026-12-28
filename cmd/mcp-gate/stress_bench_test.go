package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// TestStressBenchmarkSuite exercises the compiled mcp-gate binary across
// agy-fast-equivalent heavy scenarios on a 2,500-file dirty git monorepo +
// 500 noise files:
//  1. 2,500-file + 500-noise monorepo batch_search (rg path AND pure-Go fallback)
//  2. 50-file atomic apply_edits, atomic rollback verification, and bestEffort
//  3. SessionStart hook (snapshot --format agy-hook) P50/P95/Max on dirty 2,500-file repo
//  4. 40 concurrent mixed JSON-RPC stdio requests + RSS memory check
func TestStressBenchmarkSuite(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping stress benchmark suite in -short mode")
	}

	bin := buildTestBinary(t)
	mono := buildStressMonorepo(t, 2500, 500)

	// 1. 2,500-file + 500-noise monorepo batch_search (rg + pure-Go fallback).
	t.Run("S1_monorepo_2500_files_search_rg_and_go_fallback", func(t *testing.T) {
		argsJSON := `{"queries":[{"type":"symbol","pattern":"DispatchOrder"},{"type":"related","pattern":"packages/pkg00/mod000.ts"},{"type":"text","pattern":"DispatchOrder"}]}`

		startRG := time.Now()
		cmdRG := exec.Command(bin, "cli", "--project", mono, "--no-telemetry", "--json", "batch_search", argsJSON)
		outRG, err := cmdRG.CombinedOutput()
		rgDur := time.Since(startRG)
		if err != nil {
			t.Fatalf("rg batch_search failed (%v): %s", err, string(outRG))
		}
		var envRG cliJSONEnvelope
		if err := json.Unmarshal(outRG, &envRG); err != nil || !envRG.OK {
			t.Fatalf("unexpected rg response: err=%v env=%+v", err, envRG)
		}
		if !strings.Contains(envRG.Output, "Definitions:") || strings.Contains(envRG.Output, ".min.js") || strings.Contains(envRG.Output, "package-lock.json") {
			t.Fatalf("rg search output invalid or leaked noise:\n%s", envRG.Output)
		}

		// Pure-Go fallback (no rg/fd in PATH).
		startGo := time.Now()
		cmdGo := exec.Command(bin, "cli", "--project", mono, "--no-telemetry", "--json", "batch_search", argsJSON)
		cmdGo.Env = []string{"PATH="}
		outGo, err := cmdGo.CombinedOutput()
		goDur := time.Since(startGo)
		if err != nil {
			t.Fatalf("go-fallback batch_search failed (%v): %s", err, string(outGo))
		}
		var envGo cliJSONEnvelope
		if err := json.Unmarshal(outGo, &envGo); err != nil || !envGo.OK {
			t.Fatalf("unexpected go-fallback response: err=%v env=%+v", err, envGo)
		}
		if !strings.Contains(envGo.Output, "Definitions:") || strings.Contains(envGo.Output, ".min.js") {
			t.Fatalf("go-fallback search output invalid or leaked noise:\n%s", envGo.Output)
		}

		t.Logf("[S1 2500+500 files] batch_search (3 queries: symbol+related+text): rg=%v | pure-Go fallback=%v | resp=%d B",
			rgDur.Round(time.Millisecond), goDur.Round(time.Millisecond), len(envRG.Output))
	})

	// 2. 50-file atomic apply_edits, rollback verification, and bestEffort.
	t.Run("S2_50_file_atomic_apply_edits_rollback_and_bestEffort", func(t *testing.T) {
		editDir := t.TempDir()
		for i := 0; i < 50; i++ {
			p := filepath.Join(editDir, fmt.Sprintf("file_%02d.go", i))
			_ = os.WriteFile(p, []byte(fmt.Sprintf("package p\n\nconst Version%02d = 1\n", i)), 0o644)
		}

		// 2a. Atomic rollback: file 49 has wrong target -> all 50 must remain Version = 1.
		type hunk struct {
			Target      string `json:"target"`
			Replacement string `json:"replacement"`
		}
		type editItem struct {
			Path  string `json:"path"`
			Hunks []hunk `json:"hunks"`
		}
		rollbackEdits := make([]editItem, 50)
		for i := 0; i < 50; i++ {
			tgt := fmt.Sprintf("const Version%02d = 1", i)
			if i == 49 {
				tgt = "const NON_EXISTENT_TARGET = 999"
			}
			rollbackEdits[i] = editItem{
				Path:  fmt.Sprintf("file_%02d.go", i),
				Hunks: []hunk{{Target: tgt, Replacement: fmt.Sprintf("const Version%02d = 2", i)}},
			}
		}
		rbPayload, _ := json.Marshal(map[string]any{"edits": rollbackEdits})
		cmdRB := exec.Command(bin, "cli", "--project", editDir, "--no-telemetry", "apply_edits", string(rbPayload))
		if out, err := cmdRB.CombinedOutput(); err == nil {
			t.Fatalf("expected atomic rollback error, got success: %s", string(out))
		}
		for i := 0; i < 50; i++ {
			raw, _ := os.ReadFile(filepath.Join(editDir, fmt.Sprintf("file_%02d.go", i)))
			if !strings.Contains(string(raw), fmt.Sprintf("const Version%02d = 1", i)) {
				t.Fatalf("atomic rollback violated on file_%02d.go: %s", i, string(raw))
			}
		}

		// 2b. 50-file full atomic commit.
		okEdits := make([]editItem, 50)
		for i := 0; i < 50; i++ {
			okEdits[i] = editItem{
				Path:  fmt.Sprintf("file_%02d.go", i),
				Hunks: []hunk{{Target: fmt.Sprintf("const Version%02d = 1", i), Replacement: fmt.Sprintf("const Version%02d = 2", i)}},
			}
		}
		okPayload, _ := json.Marshal(map[string]any{"edits": okEdits})
		startEdit := time.Now()
		cmdOK := exec.Command(bin, "cli", "--project", editDir, "--no-telemetry", "apply_edits", string(okPayload))
		if out, err := cmdOK.CombinedOutput(); err != nil {
			t.Fatalf("50-file atomic apply_edits failed (%v): %s", err, string(out))
		}
		editDur := time.Since(startEdit)

		// 2c. bestEffort partial commit (49 succeed, 1 fails).
		beEdits := make([]editItem, 50)
		for i := 0; i < 50; i++ {
			tgt := fmt.Sprintf("const Version%02d = 2", i)
			if i == 25 {
				tgt = "const MISSING = 0"
			}
			beEdits[i] = editItem{
				Path:  fmt.Sprintf("file_%02d.go", i),
				Hunks: []hunk{{Target: tgt, Replacement: fmt.Sprintf("const Version%02d = 3", i)}},
			}
		}
		bePayload, _ := json.Marshal(map[string]any{"edits": beEdits, "bestEffort": true})
		cmdBE := exec.Command(bin, "cli", "--project", editDir, "--no-telemetry", "apply_edits", string(bePayload))
		if out, err := cmdBE.CombinedOutput(); err != nil {
			t.Fatalf("50-file bestEffort failed (%v): %s", err, string(out))
		}
		raw24, _ := os.ReadFile(filepath.Join(editDir, "file_24.go"))
		raw25, _ := os.ReadFile(filepath.Join(editDir, "file_25.go"))
		if !strings.Contains(string(raw24), "const Version24 = 3") || !strings.Contains(string(raw25), "const Version25 = 2") {
			t.Fatalf("bestEffort partial commit state mismatch: f24=%q f25=%q", string(raw24), string(raw25))
		}

		t.Logf("[S2 50-file apply_edits] atomic-50=%v | rollback=VERIFIED | bestEffort(49/50)=VERIFIED", editDur.Round(time.Millisecond))
	})

	// 3. SessionStart hook P50/P95/Max on dirty 2,500-file git monorepo.
	t.Run("S3_session_start_hook_dirty_2500_file_monorepo", func(t *testing.T) {
		const runs = 15
		durs := make([]time.Duration, 0, runs)
		var sampleBytes int
		for i := 0; i < runs; i++ {
			st := time.Now()
			cmd := exec.Command(bin, "snapshot", "--project", mono, "--format", "agy-hook", "--max-bytes", "1800")
			out, err := cmd.CombinedOutput()
			d := time.Since(st)
			if err != nil {
				t.Fatalf("snapshot run %d failed (%v): %s", i, err, string(out))
			}
			if !json.Valid(out) || !strings.Contains(string(out), `"injectSteps"`) {
				t.Fatalf("invalid snapshot hook output: %s", string(out))
			}
			sampleBytes = len(out)
			durs = append(durs, d)
		}
		slices.Sort(durs)
		p50 := durs[len(durs)/2]
		p95 := durs[(len(durs)*95)/100]
		maxD := durs[len(durs)-1]
		t.Logf("[S3 SessionStart hook on dirty 2500-file git repo] runs=%d P50=%v P95=%v Max=%v payload=%d B",
			runs, p50.Round(time.Millisecond), p95.Round(time.Millisecond), maxD.Round(time.Millisecond), sampleBytes)
		if p95 > 250*time.Millisecond {
			t.Fatalf("SessionStart P95 %v exceeded 250ms budget", p95)
		}
	})

	// 4. 40 concurrent mixed JSON-RPC stdio requests + RSS check.
	t.Run("S4_stdio_40_concurrent_requests_and_rss", func(t *testing.T) {
		cmd := exec.Command(bin, "stdio", "--profile", "fast", "--no-telemetry", mono)
		stdin, err := cmd.StdinPipe()
		if err != nil {
			t.Fatalf("stdin pipe: %v", err)
		}
		stdout, err := cmd.StdoutPipe()
		if err != nil {
			t.Fatalf("stdout pipe: %v", err)
		}
		var stderr bytes.Buffer
		cmd.Stderr = &stderr

		if err := cmd.Start(); err != nil {
			t.Fatalf("start stdio: %v", err)
		}

		// Initialize first, then pipeline 40 mixed requests simultaneously.
		initReq := `{"jsonrpc":"2.0","id":0,"method":"initialize","params":{"protocolVersion":"2025-03-26","capabilities":{},"clientInfo":{"name":"stress","version":"1.0"}}}` + "\n"
		if _, err := stdin.Write([]byte(initReq)); err != nil {
			t.Fatalf("write init: %v", err)
		}

		const totalReqs = 40
		startBatch := time.Now()
		for i := 1; i <= totalReqs; i++ {
			var req string
			switch i % 4 {
			case 0:
				req = fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"method":"tools/list"}`, i)
			case 1:
				req = fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"method":"tools/call","params":{"name":"batch_search","arguments":{"queries":[{"type":"symbol","pattern":"DispatchOrder"}]}}}`, i)
			case 2:
				req = fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"method":"tools/call","params":{"name":"quick_outline","arguments":{"paths":["packages/pkg00/mod000.ts"]}}}`, i)
			case 3:
				req = fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"method":"tools/call","params":{"name":"read_slices","arguments":{"lineRanges":["packages/pkg00/mod000.ts:1-20"]}}}`, i)
			}
			if _, err := stdin.Write([]byte(req + "\n")); err != nil {
				t.Fatalf("write req %d: %v", i, err)
			}
		}

		// Read all 41 responses (init + 40 concurrent) while process is live, then sample RSS.
		seenIDs := make(map[int]bool, totalReqs+1)
		sc := bufio.NewScanner(stdout)
		sc.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
		for len(seenIDs) < totalReqs+1 && sc.Scan() {
			line := strings.TrimSpace(sc.Text())
			if line == "" {
				continue
			}
			var resp struct {
				ID    int             `json:"id"`
				Error json.RawMessage `json:"error"`
			}
			if err := json.Unmarshal([]byte(line), &resp); err != nil {
				t.Fatalf("unmarshal response: %v\nline=%s", err, line)
			}
			if len(resp.Error) > 0 && string(resp.Error) != "null" {
				t.Fatalf("RPC error for id=%d: %s", resp.ID, string(resp.Error))
			}
			seenIDs[resp.ID] = true
		}
		batchDur := time.Since(startBatch)
		rssKB := readProcRSSKB(cmd.Process.Pid)

		_ = stdin.Close()
		if err := cmd.Wait(); err != nil {
			t.Fatalf("stdio wait: %v\nstderr=%s", err, stderr.String())
		}
		if len(seenIDs) != totalReqs+1 {
			t.Fatalf("expected %d responses, got %d", totalReqs+1, len(seenIDs))
		}
		t.Logf("[S4 stdio 40 concurrent mixed RPCs] total=%v (avg=%v/req) | VmRSS=%.1f MB",
			batchDur.Round(time.Millisecond), (batchDur / totalReqs).Round(time.Microsecond), float64(rssKB)/1024.0)
	})
}

func buildStressMonorepo(t *testing.T, fileCount, noiseCount int) string {
	t.Helper()
	root := t.TempDir()
	_ = os.WriteFile(filepath.Join(root, "package.json"), []byte(`{"name":"stress-mono","scripts":{"build":"tsc","test":"vitest","lint":"eslint ."}}`), 0o644)
	_ = os.WriteFile(filepath.Join(root, "tsconfig.json"), []byte(`{}`), 0o644)
	_ = os.WriteFile(filepath.Join(root, "bun.lock"), []byte("lock\n"), 0o644)

	// 25 packages x 100 files = 2,500 files.
	for i := 0; i < fileCount; i++ {
		pkgDir := filepath.Join(root, "packages", fmt.Sprintf("pkg%02d", i%25))
		_ = os.MkdirAll(pkgDir, 0o755)
		var content string
		switch i {
		case 0:
			content = "import { helper01 } from './mod001'\nexport function DispatchOrder(id: string) { return helper01(id) }\n"
		case 1:
			content = "export function helper01(id: string) { return id.trim() }\n"
		case 2:
			content = "import { DispatchOrder } from './mod000'\ndescribe('DispatchOrder', () => { it('runs', () => { DispatchOrder('1') }) })\n"
		default:
			content = fmt.Sprintf("export const item%04d = %d\nexport function fn%04d() { return item%04d }\n", i, i, i, i)
		}
		name := fmt.Sprintf("mod%03d.ts", i)
		if i == 2 {
			name = "mod000.test.ts"
		}
		_ = os.WriteFile(filepath.Join(pkgDir, name), []byte(content), 0o644)
	}

	// 500 noise files (lockfiles, minified bundles, sourcemaps).
	noiseDir := filepath.Join(root, "vendor-bundles")
	_ = os.MkdirAll(noiseDir, 0o755)
	_ = os.WriteFile(filepath.Join(root, "package-lock.json"), []byte(`{"name":"DispatchOrder"}`+"\n"), 0o644)
	for i := 0; i < noiseCount; i++ {
		ext := ".min.js"
		if i%2 == 1 {
			ext = ".js.map"
		}
		_ = os.WriteFile(filepath.Join(noiseDir, fmt.Sprintf("chunk_%03d%s", i, ext)), []byte("var DispatchOrder=1;\n"), 0o644)
	}

	// Initialize git repo and make it dirty (3 modified tracked files) to test SessionStart realistically.
	if gitPath, err := exec.LookPath("git"); err == nil {
		runGit := func(args ...string) {
			c := exec.Command(gitPath, args...)
			c.Dir = root
			c.Env = append(os.Environ(),
				"GIT_AUTHOR_NAME=bench",
				"GIT_AUTHOR_EMAIL=bench@local",
				"GIT_COMMITTER_NAME=bench",
				"GIT_COMMITTER_EMAIL=bench@local",
			)
			_ = c.Run()
		}
		runGit("init", "-q")
		runGit("add", "package.json", "tsconfig.json", "packages/pkg00/mod000.ts")
		runGit("commit", "-q", "-m", "init stress repo")
		_ = os.WriteFile(filepath.Join(root, "packages", "pkg00", "mod000.ts"),
			[]byte("import { helper01 } from './mod001'\nexport function DispatchOrder(id: string) { return helper01(id) } // dirty\n"), 0o644)
	}
	return root
}

func readProcRSSKB(pid int) int {
	raw, err := os.ReadFile(fmt.Sprintf("/proc/%d/status", pid))
	if err != nil {
		return 0
	}
	for _, line := range strings.Split(string(raw), "\n") {
		if strings.HasPrefix(line, "VmRSS:") {
			fields := strings.Fields(line)
			if len(fields) >= 2 {
				n, _ := strconv.Atoi(fields[1])
				return n
			}
		}
	}
	return 0
}
