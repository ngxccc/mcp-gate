package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func buildTestBinary(tb testing.TB) string {
	tb.Helper()
	binName := "mcp-gate"
	if runtime.GOOS == "windows" {
		binName += ".exe"
	}
	binPath := filepath.Join(tb.TempDir(), binName)
	cmd := exec.Command("go", "build", "-o", binPath, ".")
	if out, err := cmd.CombinedOutput(); err != nil {
		tb.Fatalf("go build failed: %v\n%s", err, string(out))
	}
	return binPath
}

func TestE2EBinaryCLIAndStdio(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping binary E2E test in -short mode")
	}
	bin := buildTestBinary(t)

	// Build a realistic temporary project fixture.
	proj := t.TempDir()
	writeFile := func(rel, content string) {
		t.Helper()
		p := filepath.Join(proj, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", rel, err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatalf("write %s: %v", rel, err)
		}
	}
	writeFile("src/auth.ts", `import { verifyJwt } from './jwt'
export function authenticate(token: string) {
  return verifyJwt(token)
}
`)
	writeFile("src/auth.test.ts", `import { authenticate } from './auth'
describe('authenticate', () => {
  it('verifies token', () => {
    authenticate('abc')
  })
})
`)
	writeFile("src/jwt.ts", `export function verifyJwt(t: string) { return t.length > 0 }
`)
	writeFile("package-lock.json", `{"name":"authenticate"}`+"\n")
	writeFile("schema.sql", `CREATE TABLE sessions (id BIGSERIAL PRIMARY KEY);`+"\n")

	tFile := filepath.Join(t.TempDir(), "telemetry.jsonl")

	// 1. E2E: mcp-gate cli batch_search (symbol + related + auto-skip noise) with --json.
	t.Run("cli_batch_search_json_and_telemetry", func(t *testing.T) {
		start := time.Now()
		cmd := exec.Command(bin, "cli",
			"--project", proj,
			"--telemetry-file", tFile,
			"--json",
			"batch_search",
			`{"queries":[{"type":"symbol","pattern":"authenticate"},{"type":"related","pattern":"src/auth.ts"}]}`,
		)
		out, err := cmd.CombinedOutput()
		elapsed := time.Since(start)
		if err != nil {
			t.Fatalf("cli batch_search failed (%v): %s", err, string(out))
		}
		t.Logf("cli batch_search cold-start wall time: %v", elapsed)

		var env cliJSONEnvelope
		if err := json.Unmarshal(out, &env); err != nil {
			t.Fatalf("unmarshal json envelope: %v\nraw=%s", err, string(out))
		}
		if !env.OK {
			t.Fatalf("expected ok=true, got %+v", env)
		}
		if !strings.Contains(env.Output, "Definitions:") || !strings.Contains(env.Output, "src/auth.ts:2") {
			t.Errorf("expected definition in src/auth.ts:2, got:\n%s", env.Output)
		}
		if strings.Contains(env.Output, "package-lock.json") {
			t.Errorf("expected package-lock.json to be skipped, got:\n%s", env.Output)
		}
		if !strings.Contains(env.Output, "src/auth.test.ts") || !strings.Contains(env.Output, "src/jwt.ts") {
			t.Errorf("expected related test & import files, got:\n%s", env.Output)
		}

		// Verify unified telemetry log captured the CLI invocation.
		tRaw, err := os.ReadFile(tFile)
		if err != nil {
			t.Fatalf("read telemetry file: %v", err)
		}
		if !strings.Contains(string(tRaw), `"tool":"batch_search"`) {
			t.Errorf("expected telemetry entry for batch_search, got:\n%s", string(tRaw))
		}
	})

	// 2. E2E: mcp-gate cli quick_outline on SQL + test file.
	t.Run("cli_quick_outline_sql_and_tests", func(t *testing.T) {
		cmd := exec.Command(bin, "cli",
			"--project", proj,
			"--no-telemetry",
			"quick_outline",
			`{"paths":["schema.sql","src/auth.test.ts"]}`,
		)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("cli quick_outline failed (%v): %s", err, string(out))
		}
		s := string(out)
		if !strings.Contains(s, "[table]: CREATE TABLE sessions") || !strings.Contains(s, "[suite]: describe('authenticate'") {
			t.Errorf("unexpected outline output:\n%s", s)
		}
	})

	// 3. E2E: mcp-gate cli --read-only blocks apply_edits.
	t.Run("cli_read_only_blocks_write", func(t *testing.T) {
		cmd := exec.Command(bin, "cli",
			"--project", proj,
			"--read-only",
			"--no-telemetry",
			"apply_edits",
			`{"edits":[{"path":"blocked.txt","create":"nope"}]}`,
		)
		if out, err := cmd.CombinedOutput(); err == nil {
			t.Fatalf("expected error in --read-only mode, got success:\n%s", string(out))
		}
		if _, err := os.Stat(filepath.Join(proj, "blocked.txt")); !os.IsNotExist(err) {
			t.Fatalf("blocked.txt should not exist")
		}
	})

	// 4. E2E: mcp-gate stdio --profile fast over real OS pipes.
	t.Run("stdio_fast_profile_roundtrip", func(t *testing.T) {
		cmd := exec.Command(bin, "stdio", "--profile", "fast", "--shell", "--no-telemetry", proj)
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

		reqs := []string{
			`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-03-26","capabilities":{},"clientInfo":{"name":"e2e","version":"1.0"}}}`,
			`{"jsonrpc":"2.0","id":2,"method":"tools/list"}`,
			`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"batch_search","arguments":{"queries":[{"type":"symbol","pattern":"verifyJwt"}]}}}`,
		}
		for _, r := range reqs {
			if _, err := stdin.Write([]byte(r + "\n")); err != nil {
				t.Fatalf("write request: %v", err)
			}
		}
		_ = stdin.Close()

		var lines []string
		sc := bufio.NewScanner(stdout)
		sc.Buffer(make([]byte, 0, 64*1024), 2*1024*1024)
		for sc.Scan() {
			if line := strings.TrimSpace(sc.Text()); line != "" {
				lines = append(lines, line)
			}
		}
		if err := cmd.Wait(); err != nil {
			t.Fatalf("stdio exit error: %v\nstderr=%s", err, stderr.String())
		}
		if len(lines) != 3 {
			t.Fatalf("expected 3 JSON-RPC responses, got %d:\n%s", len(lines), strings.Join(lines, "\n"))
		}

		// Index responses by JSON-RPC id because stdio dispatches requests concurrently.
		byID := make(map[int]string, len(lines))
		for _, line := range lines {
			var env struct {
				ID int `json:"id"`
			}
			if err := json.Unmarshal([]byte(line), &env); err != nil {
				t.Fatalf("unmarshal rpc envelope: %v\nline=%s", err, line)
			}
			byID[env.ID] = line
		}
		listLine, ok := byID[2]
		if !ok {
			t.Fatalf("missing tools/list response (id=2):\n%s", strings.Join(lines, "\n"))
		}
		callLine, ok := byID[3]
		if !ok {
			t.Fatalf("missing tools/call response (id=3):\n%s", strings.Join(lines, "\n"))
		}

		// Check tools/list payload size and tool count.
		var listResp struct {
			ID     int `json:"id"`
			Result struct {
				Tools []struct {
					Name string `json:"name"`
				} `json:"tools"`
			} `json:"result"`
		}
		if err := json.Unmarshal([]byte(listLine), &listResp); err != nil {
			t.Fatalf("unmarshal tools/list: %v", err)
		}
		expectedFastTools := 7
		if _, err := exec.LookPath("ast-grep"); err == nil {
			expectedFastTools = 8
		} else if sgPath, err := exec.LookPath("sg"); err == nil {
			if out, verr := exec.Command(sgPath, "--version").CombinedOutput(); verr == nil &&
				strings.Contains(strings.ToLower(string(out)), "ast-grep") {
				expectedFastTools = 8
			}
		}
		if len(listResp.Result.Tools) != expectedFastTools {
			t.Fatalf("expected %d fast-profile tools, got %d (raw=%s)", expectedFastTools, len(listResp.Result.Tools), listLine)
		}
		if len(listLine) > 6*1024 {
			t.Fatalf("stdio fast tools/list response %d B exceeds 6 KB", len(listLine))
		}
		if !strings.Contains(callLine, "src/jwt.ts:1") {
			t.Fatalf("expected verifyJwt definition in tools/call response, got:\n%s", callLine)
		}
	})

	// 5. E2E: mcp-gate snapshot (--format text & --format agy-hook).
	t.Run("snapshot_text_and_agy_hook", func(t *testing.T) {
		cmd := exec.Command(bin, "snapshot", "--project", proj, "--format", "agy-hook")
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("snapshot agy-hook failed (%v): %s", err, string(out))
		}
		var env struct {
			InjectSteps []struct {
				SystemMessage struct {
					SystemMessage string `json:"systemMessage"`
				} `json:"systemMessage"`
			} `json:"injectSteps"`
		}
		if err := json.Unmarshal(out, &env); err != nil {
			t.Fatalf("unmarshal snapshot hook: %v\nraw=%s", err, string(out))
		}
		if len(env.InjectSteps) != 1 || !strings.Contains(env.InjectSteps[0].SystemMessage.SystemMessage, "src/") {
			t.Fatalf("unexpected snapshot hook payload: %s", string(out))
		}

		// Stdin JSON cwd (as passed by Antigravity SessionStart hook when process cwd is plugin dir).
		pluginDir := t.TempDir()
		cmdStdin := exec.Command(bin, "snapshot", "--format", "agy-hook")
		cmdStdin.Dir = pluginDir
		cmdStdin.Stdin = strings.NewReader(`{"cwd":"` + filepath.ToSlash(proj) + `"}`)
		outStdin, err := cmdStdin.CombinedOutput()
		if err != nil {
			t.Fatalf("snapshot stdin cwd failed (%v): %s", err, string(outStdin))
		}
		if !strings.Contains(string(outStdin), filepath.Base(proj)) || !strings.Contains(string(outStdin), "src/") {
			t.Fatalf("expected snapshot from stdin cwd (%s), got: %s", proj, string(outStdin))
		}

		// Fail-open on nonexistent dir in agy-hook mode.
		cmdFail := exec.Command(bin, "snapshot", "--project", filepath.Join(proj, "does-not-exist"), "--format", "agy-hook")
		outFail, err := cmdFail.CombinedOutput()
		if err != nil {
			t.Fatalf("expected fail-open exit 0, got %v: %s", err, string(outFail))
		}
		if strings.TrimSpace(string(outFail)) != "{}" {
			t.Fatalf("expected fail-open {}, got %q", string(outFail))
		}
	})

	// 6. E2E: mcp-gate init agy --dest & init omp --print.
	t.Run("init_agy_install_and_omp_print", func(t *testing.T) {
		dest := filepath.Join(t.TempDir(), "agy-plugin")
		cmd := exec.Command(bin, "init", "agy", "--dest", dest, "--profile", "fast")
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("init agy failed (%v): %s", err, string(out))
		}
		for _, rel := range []string{"plugin.json", "mcp_config.json", "hooks.json", "rules/AGENTS.md"} {
			raw, err := os.ReadFile(filepath.Join(dest, filepath.FromSlash(rel)))
			if err != nil {
				t.Fatalf("missing generated %s: %v", rel, err)
			}
			if strings.HasSuffix(rel, ".json") && !json.Valid(raw) {
				t.Fatalf("invalid JSON in %s:\n%s", rel, string(raw))
			}
		}

		cmdPrint := exec.Command(bin, "init", "omp", "--print")
		outPrint, err := cmdPrint.CombinedOutput()
		if err != nil {
			t.Fatalf("init omp --print failed (%v): %s", err, string(outPrint))
		}
		if !strings.Contains(string(outPrint), "=== mcp.json ===") || !strings.Contains(string(outPrint), "=== AGENTS.md ===") {
			t.Fatalf("unexpected init omp --print output:\n%s", string(outPrint))
		}
	})
}

func BenchmarkCLIColdStart(b *testing.B) {
	bin := buildTestBinary(b)
	proj := b.TempDir()
	_ = os.WriteFile(filepath.Join(proj, "main.go"), []byte("package main\n\nfunc ColdStartTarget() {}\n"), 0o644)

	b.ResetTimer()
	for b.Loop() {
		cmd := exec.Command(bin, "cli",
			"--project", proj,
			"--no-telemetry",
			"batch_search",
			`{"queries":[{"type":"symbol","pattern":"ColdStartTarget"}]}`,
		)
		if out, err := cmd.CombinedOutput(); err != nil {
			b.Fatalf("cli failed: %v\n%s", err, string(out))
		}
	}
}

func BenchmarkSnapshotAgyHook(b *testing.B) {
	bin := buildTestBinary(b)
	b.ResetTimer()
	for b.Loop() {
		cmd := exec.Command(bin, "snapshot", "--project", "../..", "--format", "agy-hook")
		if out, err := cmd.CombinedOutput(); err != nil {
			b.Fatalf("snapshot failed: %v\n%s", err, string(out))
		}
	}
}
