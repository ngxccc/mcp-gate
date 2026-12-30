package snapshot

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestBuildAndFormat(t *testing.T) {
	dir := t.TempDir()
	mustWrite := func(rel, content string) {
		t.Helper()
		p := filepath.Join(dir, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatalf("mkdir: %v", err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatalf("write: %v", err)
		}
	}
	mustWrite("go.mod", "module demo\n\ngo 1.24\n")
	mustWrite("package.json", `{"scripts":{"build":"vite build","test":"vitest"}}`)
	mustWrite("bun.lock", "")
	mustWrite("tsconfig.json", "{}")
	mustWrite("cmd/app/main.go", "package main\n")
	mustWrite("internal/core/core.go", "package core\n")
	mustWrite("node_modules/pkg/index.js", "")

	text, err := Build(context.Background(), Options{
		ProjectDir: dir,
		MaxBytes:   1800,
		Timeout:    250 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	for _, want := range []string{"# Project Snapshot:", "Go", "TS (bun)", "cmd/", "internal/", "build", "test"} {
		if !strings.Contains(text, want) {
			t.Errorf("expected %q in snapshot:\n%s", want, text)
		}
	}
	if strings.Contains(text, "node_modules") {
		t.Errorf("node_modules should be excluded:\n%s", text)
	}

	hookJSON, err := Format(FormatAgyHook, text)
	if err != nil {
		t.Fatalf("Format(agy-hook): %v", err)
	}
	var env AgyHookEnvelope
	if err := json.Unmarshal([]byte(hookJSON), &env); err != nil {
		t.Fatalf("unmarshal agy-hook: %v\nraw=%s", err, hookJSON)
	}
	if len(env.InjectSteps) != 1 || env.InjectSteps[0].SystemMessage.SystemMessage != text {
		t.Fatalf("unexpected envelope: %+v", env)
	}

	// Empty text in agy-hook mode fails open to "{}".
	emptyHook, err := Format(FormatAgyHook, "")
	if err != nil || emptyHook != "{}" {
		t.Fatalf("expected fail-open {}, got %q err=%v", emptyHook, err)
	}
}

func TestBuildRespectsMaxBytes(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"alpha_service", "beta_service", "gamma_service", "delta_service", "epsilon_service", "zeta_service", "eta_service", "theta_service", "iota_service", "kappa_service", "lambda_service", "mu_service"} {
		_ = os.MkdirAll(filepath.Join(dir, name), 0o755)
	}
	_ = os.WriteFile(filepath.Join(dir, "package.json"), []byte(`{"scripts":{"a_long_script_name":"x","b_long_script_name":"x","c_long_script_name":"x","d_long_script_name":"x","e_long_script_name":"x","f_long_script_name":"x","g_long_script_name":"x","h_long_script_name":"x"}}`), 0o644)

	text, err := Build(context.Background(), Options{
		ProjectDir: dir,
		MaxBytes:   256,
		Timeout:    250 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	if len(text) > 256 {
		t.Fatalf("snapshot length %d exceeds MaxBytes 256:\n%s", len(text), text)
	}
}

func TestBuildDetectsGateBoard(t *testing.T) {
	dir := t.TempDir()
	dbDir := filepath.Join(dir, ".gate-board")
	if err := os.MkdirAll(dbDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dbDir, "board.db"), []byte{}, 0o644); err != nil {
		t.Fatal(err)
	}

	text, err := Build(context.Background(), Options{
		ProjectDir: dir,
		MaxBytes:   1800,
		Timeout:    250 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	if !strings.Contains(text, "- GateBoard: active (.gate-board/board.db") || !strings.Contains(text, "use gate_board tool") {
		t.Fatalf("expected GateBoard directive in snapshot:\n%s", text)
	}
}
