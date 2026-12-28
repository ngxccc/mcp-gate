package tools

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func initTestGitRepo(t *testing.T, dir string) {
	t.Helper()
	run := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v failed: %v\n%s", args, err, out)
		}
	}
	run("init")
	run("config", "user.email", "test@example.com")
	run("config", "user.name", "Test User")
	if err := os.WriteFile(filepath.Join(dir, "main.go"), []byte("package main\n\nfunc a() int {\n\treturn 1\n}\n\n\n\n\n\n\n\n\n\nfunc b() int {\n\treturn 2\n}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "README.md"), []byte("# demo\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	run("add", "-A")
	run("commit", "-m", "chore: initial commit")
}

func TestGitCommitContextAndSelectiveHunkCommit(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	reg, cfg, proj := newTestRegistry(t)
	initTestGitRepo(t, proj)
	ctx := context.Background()

	// Modify two separated regions in main.go (produces 2 hunks) and README.md.
	updated := "package main\n\nfunc a() int {\n\treturn 10\n}\n\n\n\n\n\n\n\n\n\nfunc b() int {\n\treturn 20\n}\n"
	if err := os.WriteFile(filepath.Join(proj, "main.go"), []byte(updated), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(proj, "README.md"), []byte("# demo\n\nUpdated docs.\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	// 1. Inspect commit context
	ctxOut, err := reg.Call(ctx, "git_commit_context", json.RawMessage(`{"recentCount":5}`))
	if err != nil {
		t.Fatalf("git_commit_context failed: %v", err)
	}
	var parsed struct {
		Branch        string           `json:"branch"`
		RecentCommits []string         `json:"recentCommits"`
		Files         []parsedFileDiff `json:"files"`
	}
	if err := json.Unmarshal([]byte(ctxOut), &parsed); err != nil {
		t.Fatalf("invalid json: %v\n%s", err, ctxOut)
	}
	if parsed.Branch == "" || len(parsed.RecentCommits) != 1 {
		t.Fatalf("unexpected branch/recent: %+v", parsed)
	}
	var mainHunks int
	for _, f := range parsed.Files {
		if f.Path == "main.go" {
			mainHunks = len(f.Hunks)
		}
	}
	if mainHunks != 2 {
		t.Fatalf("expected 2 hunks in main.go, got %d", mainHunks)
	}

	// 2. Dry-run with type mismatch (docs without doc file) should return valid=false
	badOut, err := reg.Call(ctx, "git_commit", json.RawMessage(`{
		"type":"docs",
		"summary":"update main",
		"files":["main.go"],
		"dryRun":true
	}`))
	if err != nil {
		t.Fatalf("unexpected error on validation response: %v", err)
	}
	if !strings.Contains(badOut, `"valid": false`) || !strings.Contains(badOut, "documentation file") {
		t.Fatalf("expected docs validation error, got:\n%s", badOut)
	}

	// 3. Dry-run valid commit should not commit
	dryOut, err := reg.Call(ctx, "git_commit", json.RawMessage(`{
		"type":"fix",
		"scope":"core",
		"summary":"fix(core): return 10 from a.",
		"hunks":[{"path":"main.go","indices":[1]}],
		"dryRun":true
	}`))
	if err != nil {
		t.Fatalf("dryRun failed: %v", err)
	}
	if !strings.Contains(dryOut, `"valid": true`) || !strings.Contains(dryOut, `"committed": false`) || !strings.Contains(dryOut, `"fix(core): return 10 from a"`) {
		t.Fatalf("unexpected dryRun output:\n%s", dryOut)
	}

	// 4. Real selective hunk commit (only hunk #1 of main.go)
	commitOut, err := reg.Call(ctx, "git_commit", json.RawMessage(`{
		"type":"fix",
		"scope":"core",
		"summary":"return 10 from a",
		"details":["update a() return value"],
		"hunks":[{"path":"main.go","indices":[1]}]
	}`))
	if err != nil {
		t.Fatalf("git_commit hunk failed: %v", err)
	}
	if !strings.Contains(commitOut, `"committed": true`) {
		t.Fatalf("expected committed=true, got:\n%s", commitOut)
	}

	// Hunk #2 (return 20) should still remain unstaged in main.go!
	diffOut, err := reg.Call(ctx, "git_diff", json.RawMessage(`{"path":"main.go"}`))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(diffOut, "+	return 10") || !strings.Contains(diffOut, "+	return 20") {
		t.Fatalf("expected only hunk #2 to remain unstaged, got:\n%s", diffOut)
	}

	// 5. Read-only mode blocks git_commit
	ro := true
	cfg.UpdateSettings(&ro, nil, nil, nil, nil)
	if _, err := reg.Call(ctx, "git_commit", json.RawMessage(`{"type":"docs","summary":"update readme","files":["README.md"]}`)); err == nil {
		t.Fatal("expected read-only mode to block git_commit")
	}
}

func TestGitSplitCommitTopoOrderAndMultiHunk(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	reg, _, proj := newTestRegistry(t)
	initTestGitRepo(t, proj)
	ctx := context.Background()

	// Hunk #1 inserts 2 extra lines in a(), shifting line numbers for hunk #2 in b().
	updated := "package main\n\nfunc a() int {\n\tx := 5\n\ty := 5\n\treturn x + y\n}\n\n\n\n\n\n\n\n\n\nfunc b() int {\n\treturn 20\n}\n"
	if err := os.WriteFile(filepath.Join(proj, "main.go"), []byte(updated), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(proj, "README.md"), []byte("# demo\n\nDocumented a and b.\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	plan := `{
		"dryRun": true,
		"commits": [
			{"type":"docs","summary":"document a and b","files":["README.md"],"dependencies":[1,2]},
			{"type":"fix","scope":"b","summary":"return 20 from b","hunks":[{"path":"main.go","indices":[2]}],"dependencies":[2]},
			{"type":"feat","scope":"a","summary":"compute 10 in a","hunks":[{"path":"main.go","indices":[1]}]}
		]
	}`
	dryOut, err := reg.Call(ctx, "git_commit", json.RawMessage(plan))
	if err != nil {
		t.Fatalf("dryRun split failed: %v", err)
	}
	var dryParsed struct {
		Valid     bool  `json:"valid"`
		Committed bool  `json:"committed"`
		Order     []int `json:"order"`
	}
	if err := json.Unmarshal([]byte(dryOut), &dryParsed); err != nil {
		t.Fatalf("invalid dryRun json: %v\n%s", err, dryOut)
	}
	if !dryParsed.Valid || dryParsed.Committed || len(dryParsed.Order) != 3 || dryParsed.Order[0] != 2 || dryParsed.Order[1] != 1 || dryParsed.Order[2] != 0 {
		t.Fatalf("expected valid order [2 1 0], got %+v\n%s", dryParsed, dryOut)
	}

	// Execute for real
	realPlan := strings.Replace(plan, `"dryRun": true`, `"dryRun": false`, 1)
	out, err := reg.Call(ctx, "git_commit", json.RawMessage(realPlan))
	if err != nil {
		t.Fatalf("git_split_commit failed: %v", err)
	}
	if !strings.Contains(out, `"committed": true`) || !strings.Contains(out, `"count": 3`) {
		t.Fatalf("unexpected split commit output:\n%s", out)
	}

	// Working tree should now be completely clean
	st, err := reg.Call(ctx, "git_status", json.RawMessage(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(st, "main.go") || strings.Contains(st, "README.md") {
		t.Fatalf("expected clean working tree after split commit, got:\n%s", st)
	}

	// Verify commit history order (newest -> oldest: docs -> fix(b) -> feat(a) -> initial)
	cmd := exec.Command("git", "log", "--format=%s", "-n", "4")
	cmd.Dir = proj
	logBytes, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(logBytes)), "\n")
	want := []string{"docs: document a and b", "fix(b): return 20 from b", "feat(a): compute 10 in a", "chore: initial commit"}
	for i := range want {
		if i >= len(lines) || lines[i] != want[i] {
			t.Fatalf("commit log mismatch:\ngot:  %v\nwant: %v", lines, want)
		}
	}
}

func TestGitSplitCommitValidationErrors(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	reg, _, proj := newTestRegistry(t)
	initTestGitRepo(t, proj)
	ctx := context.Background()

	_ = os.WriteFile(filepath.Join(proj, "README.md"), []byte("# demo\nchanged\n"), 0o644)

	// Cycle detection + duplicate file claim
	cycleOut, err := reg.Call(ctx, "git_commit", json.RawMessage(`{
		"dryRun": true,
		"commits": [
			{"type":"docs","summary":"first","files":["README.md"],"dependencies":[1]},
			{"type":"docs","summary":"second","files":["README.md"],"dependencies":[0]}
		]
	}`))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !strings.Contains(cycleOut, `"valid": false`) || !strings.Contains(cycleOut, "circular dependency") || !strings.Contains(cycleOut, "already claimed") {
		t.Fatalf("expected cycle + duplicate file errors, got:\n%s", cycleOut)
	}
}
