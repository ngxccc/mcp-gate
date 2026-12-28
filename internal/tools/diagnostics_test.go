package tools

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"
)

func TestApplyEditsBuiltinGoAndJSONDiagnostics(t *testing.T) {
	reg, _, _ := newTestRegistry(t)
	ctx := context.Background()

	// 1. Clean Go file -> zero diagnostic bloat.
	out, err := reg.Call(ctx, "apply_edits", json.RawMessage(`{"edits":[{"path":"ok.go","create":"package main\n\nfunc main() {}\n"}]}`))
	if err != nil {
		t.Fatalf("apply_edits ok.go failed: %v", err)
	}
	if strings.Contains(out, "DIAGNOSTICS") {
		t.Fatalf("clean Go file must not emit DIAGNOSTICS, got:\n%s", out)
	}

	// 2. Broken Go syntax -> immediate Tier 1 go/parser diagnostic.
	out, err = reg.Call(ctx, "apply_edits", json.RawMessage(`{"edits":[{"path":"bad.go","create":"package main\n\nfunc main( {\n}\n"}]}`))
	if err != nil {
		t.Fatalf("apply_edits bad.go failed: %v", err)
	}
	for _, want := range []string{"DIAGNOSTICS (", "bad.go:3:12 [ERROR] (go/parser)"} {
		if !strings.Contains(out, want) {
			t.Fatalf("expected %q in bad.go output, got:\n%s", want, out)
		}
	}

	// 3. Invalid JSON -> immediate Tier 1 json diagnostic with line/col.
	out, err = reg.Call(ctx, "apply_edits", json.RawMessage(`{"edits":[{"path":"bad.json","create":"{\n  \"a\": 1,\n}\n"}]}`))
	if err != nil {
		t.Fatalf("apply_edits bad.json failed: %v", err)
	}
	if !strings.Contains(out, "[ERROR] (json)") || !strings.Contains(out, "bad.json:") {
		t.Fatalf("expected json diagnostic, got:\n%s", out)
	}

	// 4. Dry-run must NOT emit post-edit diagnostics.
	out, err = reg.Call(ctx, "apply_edits", json.RawMessage(`{"dryRun":true,"edits":[{"path":"dry.go","create":"package main\nfunc broken( {\n"}]}`))
	if err != nil {
		t.Fatalf("apply_edits dryRun failed: %v", err)
	}
	if strings.Contains(out, "DIAGNOSTICS") {
		t.Fatalf("dryRun must not emit DIAGNOSTICS, got:\n%s", out)
	}
}

func TestFormatDiagnosticsPriorityAndBudget(t *testing.T) {
	var raw []Diagnostic
	raw = append(raw,
		Diagnostic{File: "a.go", Line: 10, Col: 1, Severity: DiagSeverityHint, Source: "lsp", Message: "hint ignored"},
		Diagnostic{File: "a.go", Line: 11, Col: 1, Severity: DiagSeverityInfo, Source: "lsp", Message: "info ignored"},
		Diagnostic{File: "b.go", Line: 5, Col: 2, Severity: DiagSeverityWarning, Source: "lsp", Message: "warn first added"},
		Diagnostic{File: "a.go", Line: 2, Col: 4, Severity: DiagSeverityError, Source: "lsp", Message: "error prioritized"},
		Diagnostic{File: "a.go", Line: 2, Col: 4, Severity: DiagSeverityError, Source: "lsp", Message: "error prioritized"}, // duplicate
	)
	for i := 0; i < 30; i++ {
		raw = append(raw, Diagnostic{
			File:     "many.go",
			Line:     i + 1,
			Col:      1,
			Severity: DiagSeverityWarning,
			Source:   "lsp",
			Message:  fmt.Sprintf("warning number %d with extra padding text to exercise the 2KB budget cap", i),
		})
	}

	out := formatDiagnostics(raw)
	if len(out) > MaxDiagnosticBytes {
		t.Fatalf("formatted diagnostics exceeded %d B: got %d B", MaxDiagnosticBytes, len(out))
	}
	if strings.Contains(out, "hint ignored") || strings.Contains(out, "info ignored") {
		t.Fatalf("INFO/HINT diagnostics must be filtered out:\n%s", out)
	}
	errPos := strings.Index(out, "error prioritized")
	warnPos := strings.Index(out, "warn first added")
	if errPos < 0 || warnPos < 0 || errPos > warnPos {
		t.Fatalf("errors must appear before warnings:\n%s", out)
	}
	if !strings.Contains(out, "more diagnostic(s)") {
		t.Fatalf("expected truncation summary when diagnostics exceed cap:\n%s", out)
	}
}

func TestLSPGracefulFallbackWhenNoBinary(t *testing.T) {
	reg, cfg, _ := newTestRegistry(t)
	cfg.SetLSPEnabled(true)
	reg.lsp.lookPath = func(string) (string, error) {
		return "", exec.ErrNotFound
	}
	t.Cleanup(func() { reg.StopAllLSP() })

	// Tier 1 Go syntax error still fires cleanly even when gopls is missing.
	out, err := reg.Call(context.Background(), "apply_edits", json.RawMessage(`{"edits":[{"path":"broken.go","create":"package main\nfunc x( {}\n"}]}`))
	if err != nil {
		t.Fatalf("apply_edits failed: %v", err)
	}
	if !strings.Contains(out, "[ERROR] (go/parser)") {
		t.Fatalf("expected Tier 1 fallback diagnostic, got:\n%s", out)
	}
	if len(reg.LSPActiveStatus()) != 0 {
		t.Fatalf("expected 0 active LSP servers when binary missing")
	}
}

func TestLSPClientLifecycleAndIdleAutoShutdown(t *testing.T) {
	reg, cfg, _ := newTestRegistry(t)
	cfg.SetLSPEnabled(true)

	// Point LSPManager at our pure-Go mock LSP subprocess (TestHelperMockLSPServer).
	t.Setenv("MCP_GATE_MOCK_LSP", "1")
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	reg.lsp.customCmd = func(serverKey string) (string, []string, bool) {
		if serverKey == "typescript" {
			return exe, []string{"-test.run=^TestHelperMockLSPServer$"}, true
		}
		return "", nil, false
	}
	reg.lsp.idleTimeout = 150 * time.Millisecond
	reg.lsp.diagTimeout = 2 * time.Second
	reg.lsp.coldStartWait = 3 * time.Second
	t.Cleanup(func() { reg.StopAllLSP() })

	ctx := context.Background()

	// 1. Create TS file with sentinel error -> lazy-starts mock LSP, sends didOpen, receives publishDiagnostics.
	out, err := reg.Call(ctx, "apply_edits", json.RawMessage(`{"edits":[{"path":"app.ts","create":"const x: number = BROKEN_TYPE;\n"}]}`))
	if err != nil {
		t.Fatalf("apply_edits create app.ts failed: %v", err)
	}
	if !strings.Contains(out, "DIAGNOSTICS (1 error(s), 0 warning(s)):") || !strings.Contains(out, "app.ts:1:19 [ERROR] (mock-lsp) cannot assign BROKEN_TYPE") {
		t.Fatalf("expected mock LSP error diagnostic, got:\n%s", out)
	}
	if active := reg.LSPActiveStatus(); len(active) != 1 || active[0].Language != "typescript" {
		t.Fatalf("expected 1 active typescript LSP session, got %+v", active)
	}

	// 2. Edit TS file to clean code -> sends didChange, mock LSP publishes empty diagnostics -> no DIAGNOSTICS block.
	out, err = reg.Call(ctx, "apply_edits", json.RawMessage(`{"edits":[{"path":"app.ts","hunks":[{"target":"BROKEN_TYPE","replacement":"42"}]}]}`))
	if err != nil {
		t.Fatalf("apply_edits fix app.ts failed: %v", err)
	}
	if strings.Contains(out, "DIAGNOSTICS") {
		t.Fatalf("expected clean output after fixing error, got:\n%s", out)
	}

	// 3. Wait past idleTimeout -> background reaper must shut down the idle LSP process automatically.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if len(reg.LSPActiveStatus()) == 0 {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if active := reg.LSPActiveStatus(); len(active) != 0 {
		t.Fatalf("expected idle LSP server to auto-shutdown, still active: %+v", active)
	}
}

func TestLSPRealGoplsIfInstalled(t *testing.T) {
	if _, err := exec.LookPath("gopls"); err != nil {
		t.Skip("gopls not installed on PATH")
	}
	reg, cfg, dir := newTestRegistry(t)
	cfg.SetLSPEnabled(true)
	reg.lsp.coldStartWait = 8 * time.Second
	reg.lsp.diagTimeout = 5 * time.Second
	t.Cleanup(func() { reg.StopAllLSP() })

	if err := os.WriteFile(dir+"/go.mod", []byte("module example.com/lsptest\n\ngo 1.24\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()

	// 1. Valid Go syntax, but a real type error (cannot use "wrong" as int value) that go/parser cannot catch.
	out, err := reg.Call(ctx, "apply_edits", json.RawMessage(`{"edits":[{"path":"main.go","create":"package main\n\nfunc main() {\n\tvar x int = \"wrong\"\n\t_ = x\n}\n"}]}`))
	if err != nil {
		t.Fatalf("apply_edits create main.go failed: %v", err)
	}
	if !strings.Contains(out, "DIAGNOSTICS (") || !strings.Contains(out, "[ERROR]") || strings.Contains(out, "(go/parser)") {
		t.Fatalf("expected real gopls type diagnostic (not go/parser), got:\n%s", out)
	}

	// 2. Fix the type error -> gopls should clear diagnostics.
	out, err = reg.Call(ctx, "apply_edits", json.RawMessage(`{"edits":[{"path":"main.go","hunks":[{"target":"\"wrong\"","replacement":"42"}]}]}`))
	if err != nil {
		t.Fatalf("apply_edits fix main.go failed: %v", err)
	}
	if strings.Contains(out, "DIAGNOSTICS") {
		t.Fatalf("expected clean output after fixing type error, got:\n%s", out)
	}
}

// TestHelperMockLSPServer acts as a minimal JSON-RPC 2.0 stdio LSP server when
// invoked as a subprocess with MCP_GATE_MOCK_LSP=1.
func TestHelperMockLSPServer(t *testing.T) {
	if os.Getenv("MCP_GATE_MOCK_LSP") != "1" {
		return
	}
	br := bufio.NewReader(os.Stdin)
	bw := bufio.NewWriter(os.Stdout)
	send := func(v any) {
		body, _ := json.Marshal(v)
		_, _ = fmt.Fprintf(bw, "Content-Length: %d\r\n\r\n", len(body))
		_, _ = bw.Write(body)
		_ = bw.Flush()
	}

	publish := func(uri, text string) {
		var diags []lspDiagnostic
		if idx := strings.Index(text, "BROKEN_TYPE"); idx >= 0 {
			diags = append(diags, lspDiagnostic{
				Range: lspRange{
					Start: lspPosition{Line: 0, Character: idx},
					End:   lspPosition{Line: 0, Character: idx + len("BROKEN_TYPE")},
				},
				Severity: DiagSeverityError,
				Source:   "mock-lsp",
				Message:  "cannot assign BROKEN_TYPE",
			})
		}
		send(map[string]any{
			"jsonrpc": "2.0",
			"method":  "textDocument/publishDiagnostics",
			"params": map[string]any{
				"uri":         uri,
				"diagnostics": diags,
			},
		})
	}

	for {
		body, err := readLSPMessage(br)
		if err != nil {
			os.Exit(0)
		}
		var req struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
			Params json.RawMessage `json:"params"`
		}
		if err := json.Unmarshal(body, &req); err != nil {
			continue
		}
		switch req.Method {
		case "initialize":
			var idVal any
			_ = json.Unmarshal(req.ID, &idVal)
			send(map[string]any{
				"jsonrpc": "2.0",
				"id":      idVal,
				"result":  map[string]any{"capabilities": map[string]any{"textDocumentSync": 1}},
			})
			// Send a server->client request to verify the client replies without stalling.
			send(map[string]any{
				"jsonrpc": "2.0",
				"id":      999,
				"method":  "workspace/configuration",
				"params":  map[string]any{"items": []any{}},
			})
		case "textDocument/didOpen":
			var p struct {
				TextDocument struct {
					URI  string `json:"uri"`
					Text string `json:"text"`
				} `json:"textDocument"`
			}
			_ = json.Unmarshal(req.Params, &p)
			publish(p.TextDocument.URI, p.TextDocument.Text)
		case "textDocument/didChange":
			var p struct {
				TextDocument struct {
					URI string `json:"uri"`
				} `json:"textDocument"`
				ContentChanges []struct {
					Text string `json:"text"`
				} `json:"contentChanges"`
			}
			_ = json.Unmarshal(req.Params, &p)
			if len(p.ContentChanges) > 0 {
				publish(p.TextDocument.URI, p.ContentChanges[0].Text)
			}
		case "shutdown":
			var idVal any
			_ = json.Unmarshal(req.ID, &idVal)
			send(map[string]any{"jsonrpc": "2.0", "id": idVal, "result": nil})
		case "exit":
			os.Exit(0)
		}
	}
}
