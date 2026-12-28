package tools

import (
	"context"
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

func TestGHPRCreateEditMergeView(t *testing.T) {
	reg, _, proj := newTestRegistry(t)
	ctx := context.Background()

	var gotDir string
	var gotArgs []string
	var gotStdin string
	var gotEnv []string

	orig := ghExecFunc
	t.Cleanup(func() { ghExecFunc = orig })
	ghExecFunc = func(_ context.Context, dir string, env []string, args []string, stdin string) (int, string, error) {
		gotDir = dir
		gotEnv = env
		gotArgs = append([]string(nil), args...)
		gotStdin = stdin
		return 0, "https://github.com/ngxccc/mcp-gate/pull/99", nil
	}

	// 1. create with multiline markdown body passed via stdin --body-file -
	body := "Summary line.\n\n## Changes\n- Added `gh_pr`\n- Preserved newlines"
	raw, _ := json.Marshal(map[string]any{
		"action": "create",
		"title":  "feat(tools): add gh_pr",
		"body":   body,
		"base":   "main",
		"draft":  true,
	})
	out, err := reg.Call(ctx, "gh_pr", raw)
	if err != nil {
		t.Fatalf("create failed: %v", err)
	}
	if out != "https://github.com/ngxccc/mcp-gate/pull/99" {
		t.Fatalf("unexpected output: %q", out)
	}
	if gotDir != proj {
		t.Fatalf("expected dir %q, got %q", proj, gotDir)
	}
	wantCreate := []string{"pr", "create", "--title", "feat(tools): add gh_pr", "--body-file", "-", "--base", "main", "--draft"}
	if !reflect.DeepEqual(gotArgs, wantCreate) {
		t.Fatalf("create args mismatch:\n got: %v\nwant: %v", gotArgs, wantCreate)
	}
	if gotStdin != body {
		t.Fatalf("stdin mismatch:\n got: %q\nwant: %q", gotStdin, body)
	}
	hasPromptDisabled := false
	for _, e := range gotEnv {
		if e == "GH_PROMPT_DISABLED=1" {
			hasPromptDisabled = true
			break
		}
	}
	if !hasPromptDisabled {
		t.Fatal("expected GH_PROMPT_DISABLED=1 in env")
	}

	// 2. edit with number and multiline body
	editRaw, _ := json.Marshal(map[string]any{
		"action": "edit",
		"number": 25,
		"body":   "Updated line 1\n\nUpdated line 2",
	})
	if _, err := reg.Call(ctx, "gh_pr", editRaw); err != nil {
		t.Fatalf("edit failed: %v", err)
	}
	wantEdit := []string{"pr", "edit", "25", "--body-file", "-"}
	if !reflect.DeepEqual(gotArgs, wantEdit) || gotStdin != "Updated line 1\n\nUpdated line 2" {
		t.Fatalf("edit mismatch: args=%v stdin=%q", gotArgs, gotStdin)
	}

	// 3. merge requires method
	if _, err := reg.Call(ctx, "gh_pr", json.RawMessage(`{"action":"merge","number":25}`)); err == nil || !strings.Contains(err.Error(), "method is required") {
		t.Fatalf("expected method required error, got %v", err)
	}
	if _, err := reg.Call(ctx, "gh_pr", json.RawMessage(`{"action":"merge","number":25,"method":"rebase","deleteBranch":true}`)); err != nil {
		t.Fatalf("merge failed: %v", err)
	}
	wantMerge := []string{"pr", "merge", "25", "--rebase", "--delete-branch"}
	if !reflect.DeepEqual(gotArgs, wantMerge) {
		t.Fatalf("merge args mismatch: got %v want %v", gotArgs, wantMerge)
	}

	// 4. view
	if _, err := reg.Call(ctx, "gh_pr", json.RawMessage(`{"action":"view","number":25}`)); err != nil {
		t.Fatalf("view failed: %v", err)
	}
	if !reflect.DeepEqual(gotArgs, []string{"pr", "view", "25"}) {
		t.Fatalf("view args mismatch: %v", gotArgs)
	}

	// 5. flag injection guard on base/head
	if _, err := reg.Call(ctx, "gh_pr", json.RawMessage(`{"action":"create","title":"x","base":"--repo=evil/repo"}`)); err == nil || !strings.Contains(err.Error(), "must not start with '-'") {
		t.Fatalf("expected flag injection rejection, got %v", err)
	}
}

func TestGHPRNotInFastProfile(t *testing.T) {
	reg, _, _ := newTestRegistry(t)
	if err := reg.SetToolFilter("fast", nil); err != nil {
		t.Fatal(err)
	}
	for _, meta := range reg.List() {
		if meta.Name == "gh_pr" {
			t.Fatal("gh_pr must not be exposed in fast profile")
		}
	}
}
