package tools

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"mcp-gate/internal/config"
)

func newSearchTestRegistry(t *testing.T) (*Registry, string) {
	t.Helper()
	dir := t.TempDir()
	cfg, err := config.NewEphemeralState(t.TempDir())
	if err != nil {
		t.Fatalf("NewEphemeralState: %v", err)
	}
	if _, err := cfg.AddWorkspace("proj", dir, true); err != nil {
		t.Fatalf("AddWorkspace: %v", err)
	}
	return NewRegistry(cfg), dir
}

func writeTestFile(t *testing.T, root, rel, content string) {
	t.Helper()
	p := filepath.Join(root, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", rel, err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatalf("write %s: %v", rel, err)
	}
}

func TestBatchSearchAutoSkipsNoiseFiles(t *testing.T) {
	reg, dir := newSearchTestRegistry(t)
	writeTestFile(t, dir, "src/app.ts", "export const uniqueTokenNeedle = 1\n")
	writeTestFile(t, dir, "package-lock.json", `{"name":"uniqueTokenNeedle"}`+"\n")
	writeTestFile(t, dir, "go.sum", "uniqueTokenNeedle v1.0.0\n")
	writeTestFile(t, dir, "dist-assets/vendor.min.js", "var uniqueTokenNeedle=1;\n")
	writeTestFile(t, dir, "dist-assets/app.js.map", `{"sources":["uniqueTokenNeedle"]}`+"\n")

	out, err := reg.Call(context.Background(), "batch_search", json.RawMessage(`{
		"workspace": "proj",
		"queries": [{"type": "text", "pattern": "uniqueTokenNeedle"}]
	}`))
	if err != nil {
		t.Fatalf("batch_search: %v", err)
	}
	if !strings.Contains(out, "src/app.ts") {
		t.Fatalf("expected src/app.ts in output, got:\n%s", out)
	}
	for _, noise := range []string{"package-lock.json", "go.sum", "vendor.min.js", "app.js.map"} {
		if strings.Contains(out, noise) {
			t.Errorf("expected noise file %s to be skipped by default, got:\n%s", noise, out)
		}
	}

	// Explicit glob override must still find lockfiles.
	outExplicit, err := reg.Call(context.Background(), "batch_search", json.RawMessage(`{
		"workspace": "proj",
		"queries": [{"type": "text", "pattern": "uniqueTokenNeedle", "glob": "go.sum"}]
	}`))
	if err != nil {
		t.Fatalf("batch_search explicit glob: %v", err)
	}
	if !strings.Contains(outExplicit, "go.sum") {
		t.Fatalf("expected explicit glob to find go.sum, got:\n%s", outExplicit)
	}
}

func TestBatchSearchSymbolMode(t *testing.T) {
	reg, dir := newSearchTestRegistry(t)
	writeTestFile(t, dir, "pkg/auth.go", `package pkg

func VerifySession(tok string) bool {
	return tok != ""
}
`)
	writeTestFile(t, dir, "pkg/handler.go", `package pkg

func Handle(tok string) bool {
	return VerifySession(tok)
}
`)

	out, err := reg.Call(context.Background(), "batch_search", json.RawMessage(`{
		"workspace": "proj",
		"queries": [{"type": "symbol", "pattern": "VerifySession"}]
	}`))
	if err != nil {
		t.Fatalf("symbol search: %v", err)
	}
	defIdx := strings.Index(out, "Definitions:")
	refIdx := strings.Index(out, "References:")
	if defIdx < 0 || refIdx < 0 || defIdx >= refIdx {
		t.Fatalf("expected Definitions before References, got:\n%s", out)
	}
	defsPart := out[defIdx:refIdx]
	refsPart := out[refIdx:]
	if !strings.Contains(defsPart, "pkg/auth.go:3") {
		t.Errorf("expected definition in pkg/auth.go:3, got:\n%s", defsPart)
	}
	if !strings.Contains(refsPart, "pkg/handler.go:4") {
		t.Errorf("expected reference in pkg/handler.go:4, got:\n%s", refsPart)
	}
}

func TestBatchSearchRelatedMode(t *testing.T) {
	reg, dir := newSearchTestRegistry(t)
	writeTestFile(t, dir, "src/auth.ts", `import { signToken } from './jwt'
export function login() { return signToken() }
`)
	writeTestFile(t, dir, "src/auth.test.ts", `import { login } from './auth'
describe('auth', () => { it('logs in', () => { login() }) })
`)
	writeTestFile(t, dir, "src/jwt.ts", `export function signToken() { return 'ok' }
`)
	writeTestFile(t, dir, "src/router.ts", `import { login } from './auth'
export const route = login
`)

	out, err := reg.Call(context.Background(), "batch_search", json.RawMessage(`{
		"workspace": "proj",
		"queries": [{"type": "related", "pattern": "src/auth.ts"}]
	}`))
	if err != nil {
		t.Fatalf("related search: %v", err)
	}
	for _, want := range []string{"Tests / Counterparts:", "src/auth.test.ts", "Imports:", "src/jwt.ts", "Imported by / References:", "src/router.ts"} {
		if !strings.Contains(out, want) {
			t.Errorf("expected %q in related output, got:\n%s", want, out)
		}
	}
}

func TestQuickOutlineTargetedLanguages(t *testing.T) {
	reg, dir := newSearchTestRegistry(t)
	writeTestFile(t, dir, "Card.vue", `<template>
  <div class="card"></div>
</template>
<script setup lang="ts">
const props = defineProps<{ title: string }>()
export function formatTitle(s: string) { return s }
</script>
<style scoped>
.card { color: red; }
</style>
`)
	writeTestFile(t, dir, "Counter.svelte", `<script lang="ts">
export let count = 0
function increment() { count += 1 }
</script>
<button>{count}</button>
`)
	writeTestFile(t, dir, "schema.sql", `CREATE TABLE IF NOT EXISTS users (
  id BIGSERIAL PRIMARY KEY
);
CREATE UNIQUE INDEX idx_users_id ON users(id);
CREATE OR REPLACE FUNCTION get_user() RETURNS void AS $$ BEGIN END; $$ LANGUAGE plpgsql;
`)
	writeTestFile(t, dir, "styles.scss", `:root { --bg: #fff; }
@media (max-width: 768px) {
  .container { display: block; }
}
.btn-primary {
  &:hover { opacity: 0.9; }
}
`)
	writeTestFile(t, dir, "ci.yaml", `name: CI
on:
  push:
jobs:
  build:
    runs-on: ubuntu-latest
`)
	writeTestFile(t, dir, "auth.test.ts", `describe('AuthService', () => {
  it('validates token', () => {
    expect(true).toBe(true)
  })
})
`)

	out, err := reg.Call(context.Background(), "quick_outline", json.RawMessage(`{
		"workspace": "proj",
		"paths": ["Card.vue", "Counter.svelte", "schema.sql", "styles.scss", "ci.yaml", "auth.test.ts"]
	}`))
	if err != nil {
		t.Fatalf("quick_outline: %v", err)
	}
	wants := []string{
		"[block]: <template>",
		"[macro]: const props = defineProps",
		"[func]: export function formatTitle",
		"[prop]: export let count = 0",
		"[table]: CREATE TABLE IF NOT EXISTS users",
		"[index]: CREATE UNIQUE INDEX idx_users_id",
		"[func]: CREATE OR REPLACE FUNCTION get_user",
		"[rule]: :root {",
		"[at-rule]: @media (max-width: 768px) {",
		"L5:   build",
		"[suite]: describe('AuthService'",
		"[test]: it('validates token'",
	}
	for _, w := range wants {
		if !strings.Contains(out, w) {
			t.Errorf("expected %q in outline output, got:\n%s", w, out)
		}
	}
}

func TestSchemaSizeBudget(t *testing.T) {
	const (
		maxFullBytes = 12 * 1024 // 12 KB
		maxFastBytes = 6 * 1024  // 6 KB
	)

	for _, tc := range []struct {
		profile string
		limit   int
	}{
		{profile: "full", limit: maxFullBytes},
		{profile: "fast", limit: maxFastBytes},
	} {
		t.Run(tc.profile, func(t *testing.T) {
			cfg, err := config.NewEphemeralState(t.TempDir())
			if err != nil {
				t.Fatalf("NewEphemeralState: %v", err)
			}
			if _, err := cfg.AddWorkspace("proj", t.TempDir(), true); err != nil {
				t.Fatalf("AddWorkspace: %v", err)
			}
			en := true
			cfg.UpdateSettings(nil, &en, nil, nil, nil)
			reg := NewRegistry(cfg)
			if err := reg.SetToolFilter(tc.profile, nil); err != nil {
				t.Fatalf("SetToolFilter(%s): %v", tc.profile, err)
			}
			payload := struct {
				Tools []ToolMeta `json:"tools"`
			}{Tools: reg.List()}
			raw, err := json.Marshal(payload)
			if err != nil {
				t.Fatalf("marshal tools/list: %v", err)
			}
			t.Logf("profile=%s tools=%d wire_bytes=%d (limit=%d, headroom=%d)",
				tc.profile, len(payload.Tools), len(raw), tc.limit, tc.limit-len(raw))
			if len(raw) > tc.limit {
				t.Fatalf("profile=%s wire schema %d B exceeds budget %d B", tc.profile, len(raw), tc.limit)
			}
		})
	}
}

func TestAllowAnyCwdDynamicResolution(t *testing.T) {
	reg, _ := newSearchTestRegistry(t)
	otherDir := t.TempDir()
	writeTestFile(t, otherDir, "hello.go", "package hi\n\nfunc DynamicCwdFunc() {}\n")

	// Without AllowAnyCwd, unregistered absolute path must fail (Gemini Web jail preserved).
	if _, err := reg.Call(context.Background(), "batch_search", json.RawMessage(`{"workspace":"`+filepath.ToSlash(otherDir)+`","queries":[{"type":"symbol","pattern":"DynamicCwdFunc"}]}`)); err == nil {
		t.Fatalf("expected error when allowAnyCwd is false")
	}

	// With AllowAnyCwd enabled, both `cwd` and absolute `workspace` paths resolve dynamically.
	reg.SetAllowAnyCwd(true)
	out, err := reg.Call(context.Background(), "batch_search", json.RawMessage(`{"cwd":"`+filepath.ToSlash(otherDir)+`","queries":[{"type":"symbol","pattern":"DynamicCwdFunc"}]}`))
	if err != nil {
		t.Fatalf("batch_search with cwd: %v", err)
	}
	if !strings.Contains(out, "hello.go:3") {
		t.Fatalf("expected hello.go:3 in output, got:\n%s", out)
	}

	out2, err := reg.Call(context.Background(), "batch_search", json.RawMessage(`{"workspace":"`+filepath.ToSlash(otherDir)+`","queries":[{"type":"symbol","pattern":"DynamicCwdFunc"}]}`))
	if err != nil {
		t.Fatalf("batch_search with absolute workspace: %v", err)
	}
	if !strings.Contains(out2, "hello.go:3") {
		t.Fatalf("expected hello.go:3 in output2, got:\n%s", out2)
	}
}
