package server

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestServeStdioFastProfileAndCalls(t *testing.T) {
	srv, cfg := newTestServer(t)
	ro, sh := false, true
	cfg.UpdateSettings(&ro, &sh, nil, nil, nil)
	if err := srv.tools.SetToolFilter("fast", nil); err != nil {
		t.Fatal(err)
	}

	// Seed a file inside the test workspace so read_slices works over stdio.
	ws := cfg.ListWorkspaces()[0]
	if err := os.WriteFile(filepath.Join(ws.Path, "hello.txt"), []byte("line1\nline2\nline3\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	input := strings.Join([]string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-03-26"}}`,
		`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/list"}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"read_slices","arguments":{"lineRanges":["hello.txt:1-2"]}}}`,
		`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"read_file","arguments":{"path":"hello.txt"}}}`,
	}, "\n") + "\n"

	var out bytes.Buffer
	if err := srv.ServeStdio(context.Background(), strings.NewReader(input), &out); err != nil {
		t.Fatalf("ServeStdio failed: %v", err)
	}

	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) != 4 {
		t.Fatalf("expected 4 JSON-RPC responses (notification produces none), got %d:\n%s", len(lines), out.String())
	}

	byID := make(map[int]map[string]any)
	for _, line := range lines {
		var m map[string]any
		if err := json.Unmarshal([]byte(line), &m); err != nil {
			t.Fatalf("invalid JSON line %q: %v", line, err)
		}
		byID[int(m["id"].(float64))] = m
	}

	// Check tools/list response: compact fast profile, excludes read_file/execute_command.
	listBytes, _ := json.Marshal(byID[2]["result"])
	if len(listBytes) > 7000 {
		t.Fatalf("fast profile tools/list unexpectedly large: %d B", len(listBytes))
	}
	listStr := string(listBytes)
	for _, want := range []string{`"batch_search"`, `"read_slices"`, `"apply_edits"`, `"run_checks"`, `"git_commit"`} {
		if !strings.Contains(listStr, want) {
			t.Fatalf("fast profile missing %s in %s", want, listStr)
		}
	}
	for _, drop := range []string{`"read_file"`, `"execute_command"`, `"delete_file"`, `"fetch_url"`} {
		if strings.Contains(listStr, drop) {
			t.Fatalf("fast profile should not expose %s", drop)
		}
	}

	// Check read_slices succeeded.
	call3, _ := json.Marshal(byID[3]["result"])
	if !strings.Contains(string(call3), "line1") || !strings.Contains(string(call3), `"isError":false`) {
		t.Fatalf("read_slices failed over stdio: %s", call3)
	}

	// Check filtered-out tool (read_file) is rejected cleanly.
	call4, _ := json.Marshal(byID[4]["result"])
	if !strings.Contains(string(call4), `"isError":true`) || !strings.Contains(string(call4), "disabled by active tool profile") {
		t.Fatalf("expected read_file to be blocked by fast profile, got: %s", call4)
	}
}
