package tools

import (
	"context"
	"encoding/json"
	"mcp-gate/internal/config"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func newTestRegistry(t *testing.T) (*Registry, *config.State, string) {
	t.Helper()
	home := t.TempDir()
	proj := t.TempDir()
	cfg, err := config.NewState(home)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := cfg.SetProject(proj); err != nil {
		t.Fatal(err)
	}
	return NewRegistry(cfg), cfg, proj
}

func TestApplyEditsAndReadSlices(t *testing.T) {
	reg, _, proj := newTestRegistry(t)
	ctx := context.Background()

	// Create file via apply_edits
	raw := `{"edits":[{"path":"app.go","create":"package main\n\nfunc Hello() string {\n\treturn \"hi\"\n}\n"}]}`
	if _, err := reg.Call(ctx, "apply_edits", json.RawMessage(raw)); err != nil {
		t.Fatal(err)
	}
	// Dry-run edit should not modify file
	dry := `{"dryRun":true,"edits":[{"path":"app.go","hunks":[{"target":"\"hi\"","replacement":"\"bye\""}]}]}`
	out, err := reg.Call(ctx, "apply_edits", json.RawMessage(dry))
	if err != nil || !strings.Contains(out, "Dry run") {
		t.Fatalf("unexpected dry run result: %s err=%v", out, err)
	}
	data, _ := os.ReadFile(filepath.Join(proj, "app.go"))
	if !strings.Contains(string(data), `"hi"`) {
		t.Fatal("dryRun unexpectedly modified file")
	}
	// Real edit with diff output
	edit := `{"diff":true,"edits":[{"path":"app.go","hunks":[{"target":"\"hi\"","replacement":"\"world\""}]}]}`
	editOut, err := reg.Call(ctx, "apply_edits", json.RawMessage(edit))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(editOut, "-\treturn \"hi\"") || !strings.Contains(editOut, "+\treturn \"world\"") {
		t.Fatalf("expected compact diff in apply_edits output:\n%s", editOut)
	}
	// Read slices + outline
	sl, err := reg.Call(ctx, "read_slices", json.RawMessage(`{"outlines":["app.go"],"lineRanges":["app.go:3-5"]}`))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(sl, "func Hello") || !strings.Contains(sl, `"world"`) {
		t.Fatalf("unexpected read_slices output:\n%s", sl)
	}
}

func TestReadSlicesBarePath(t *testing.T) {
	reg, _, proj := newTestRegistry(t)
	_ = os.WriteFile(filepath.Join(proj, "short.go"), []byte("package p\nvar A = 1\nvar B = 2\n"), 0o644)
	var longBuf strings.Builder
	for i := 1; i <= 260; i++ {
		if i > 1 {
			longBuf.WriteByte('\n')
		}
		longBuf.WriteString("line ")
		longBuf.WriteString(strings.Repeat("x", 4))
	}
	_ = os.WriteFile(filepath.Join(proj, "long.go"), []byte(longBuf.String()), 0o644)

	out, err := reg.Call(context.Background(), "read_slices", json.RawMessage(`{"lineRanges":["short.go","long.go","short.go:"],"maxChars":20000}`))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "### short.go:1-4 (of 4)") && !strings.Contains(out, "### short.go:1-3 (of 3)") {
		t.Fatalf("expected short.go full slice header, got:\n%s", out)
	}
	if !strings.Contains(out, "### long.go:1-200 (of 260)") {
		t.Fatalf("expected long.go capped at 200 of 260, got:\n%s", out)
	}
	if strings.Contains(out, " 201 |") {
		t.Fatalf("did not expect line 201 in bare path slice:\n%s", out)
	}
	if !strings.Contains(out, "### Slice: short.go:\n[error]") {
		t.Fatalf("expected error for trailing colon spec, got:\n%s", out)
	}
}

func TestBatchSearchGlobAndFuzzy(t *testing.T) {
	reg, _, proj := newTestRegistry(t)
	_ = os.WriteFile(filepath.Join(proj, "alpha.go"), []byte("package p\nconst Needle = 42\n"), 0o644)
	_ = os.WriteFile(filepath.Join(proj, "beta.ts"), []byte("export const val = 'Needle'\n"), 0o644)

	out, err := reg.Call(context.Background(), "batch_search", json.RawMessage(`{
		"queries":[
			{"type":"text","pattern":"Needle"},
			{"type":"glob","pattern":"*.ts"},
			{"type":"fuzzy","pattern":"alph"}
		]
	}`))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "alpha.go") || !strings.Contains(out, "beta.ts") {
		t.Fatalf("unexpected batch_search output:\n%s", out)
	}
}

func TestShellGatingAndAllowlist(t *testing.T) {
	reg, cfg, _ := newTestRegistry(t)
	ctx := context.Background()

	// Shell off by default
	if _, err := reg.Call(ctx, "execute_command", json.RawMessage(`{"command":"go version"}`)); err == nil {
		t.Fatal("expected shell command to fail when shell is disabled")
	}
	// probe_tools works even with shell OFF
	probe, err := reg.Call(ctx, "probe_tools", json.RawMessage(`{"names":["go"]}`))
	if err != nil || !strings.Contains(probe, `"found"`) {
		t.Fatalf("expected probe_tools to work with shell off: %s err=%v", probe, err)
	}
	// Turn shell ON (allowlist mode, rawShell OFF)
	on := true
	cfg.UpdateSettings(nil, &on, nil, nil, nil)
	res, err := reg.Call(ctx, "execute_command", json.RawMessage(`{"command":"go version"}`))
	if err != nil || !strings.Contains(res, "go version") {
		t.Fatalf("expected allowlisted go version to pass: %s err=%v", res, err)
	}
	// Metacharacters rejected in allowlist mode
	if _, err := reg.Call(ctx, "execute_command", json.RawMessage(`{"command":"echo hi | cat"}`)); err == nil {
		t.Fatal("expected pipeline to fail in allowlist mode")
	}
	// Non-allowlisted executable rejected
	if _, err := reg.Call(ctx, "execute_command", json.RawMessage(`{"command":"curl https://example.com"}`)); err == nil {
		t.Fatal("expected curl to fail in default allowlist")
	}
	// run_checks works in parallel
	checks, err := reg.Call(ctx, "run_checks", json.RawMessage(`{"commands":[{"name":"go-ver","command":"go version"},{"name":"echo","command":"echo ok"}]}`))
	if err != nil || !strings.Contains(checks, "PASS go-ver") || !strings.Contains(checks, "PASS echo") {
		t.Fatalf("unexpected run_checks output:\n%s err=%v", checks, err)
	}
}

func TestMoveDeleteAndAuditStats(t *testing.T) {
	reg, _, proj := newTestRegistry(t)
	ctx := context.Background()

	if _, err := reg.Call(ctx, "apply_edits", json.RawMessage(`{"edits":[{"path":"a.txt","create":"line1\nneedle\nline3\n"}]}`)); err != nil {
		t.Fatal(err)
	}
	// contextLines returns surrounding lines
	srch, err := reg.Call(ctx, "batch_search", json.RawMessage(`{"queries":[{"type":"text","pattern":"needle","contextLines":1}]}`))
	if err != nil || !strings.Contains(srch, "line1") || !strings.Contains(srch, "line3") {
		t.Fatalf("expected context lines in search output:\n%s err=%v", srch, err)
	}
	// move_file
	if _, err := reg.Call(ctx, "move_file", json.RawMessage(`{"from":"a.txt","to":"sub/b.txt"}`)); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(proj, "sub/b.txt")); err != nil {
		t.Fatalf("expected moved file sub/b.txt to exist: %v", err)
	}
	// delete_file refuses project root
	if _, err := reg.Call(ctx, "delete_file", json.RawMessage(`{"path":"."}`)); err == nil {
		t.Fatal("expected deleting project root to fail")
	}
	// delete_file removes file
	if _, err := reg.Call(ctx, "delete_file", json.RawMessage(`{"path":"sub/b.txt"}`)); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(proj, "sub/b.txt")); !os.IsNotExist(err) {
		t.Fatal("expected sub/b.txt to be deleted")
	}
	// Audit summary populated on OK call
	stats := reg.Stats()
	if len(stats.RecentCalls) == 0 || stats.RecentCalls[0].Detail != "sub/b.txt" {
		t.Fatalf("expected audit detail on recent call, got %+v", stats.RecentCalls)
	}
}

func TestMultiWorkspaceOptionBIsolation(t *testing.T) {
	home := t.TempDir()
	wsA := t.TempDir()
	wsB := t.TempDir()
	_ = os.WriteFile(filepath.Join(wsA, "secret.txt"), []byte("alpha"), 0o644)
	_ = os.WriteFile(filepath.Join(wsB, "secret.txt"), []byte("beta"), 0o644)

	cfg, err := config.NewState(home)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := cfg.AddWorkspace("alpha", wsA, false); err != nil {
		t.Fatal(err)
	}
	reg := NewRegistry(cfg)
	ctx := context.Background()

	// Single workspace: omitting workspace parameter succeeds automatically.
	outSingle, err := reg.Call(ctx, "read_file", json.RawMessage(`{"path":"secret.txt"}`))
	if err != nil || !strings.Contains(outSingle, "alpha") {
		t.Fatalf("single workspace auto-select failed: %s err=%v", outSingle, err)
	}
	// Single workspace: explicit unknown workspace still errors.
	if _, err := reg.Call(ctx, "read_file", json.RawMessage(`{"workspace":"missing","path":"secret.txt"}`)); err == nil {
		t.Fatal("expected unknown workspace error even in single-workspace mode")
	}
	// Schema in single-workspace mode keeps workspace optional.
	for _, tm := range reg.List() {
		if tm.Name == "read_file" {
			if req, ok := tm.InputSchema["required"].([]string); ok {
				for _, k := range req {
					if k == "workspace" {
						t.Fatal("workspace should be optional when only 1 workspace exists")
					}
				}
			}
		}
	}

	// Add second workspace: omitting workspace parameter MUST fail.
	if _, err := cfg.AddWorkspace("beta", wsB, false); err != nil {
		t.Fatal(err)
	}
	if _, err := reg.Call(ctx, "read_file", json.RawMessage(`{"path":"secret.txt"}`)); err == nil || !strings.Contains(err.Error(), "workspace parameter is required") {
		t.Fatalf("expected missing workspace error in multi-workspace mode, got %v", err)
	}
	// Schema in multi-workspace mode marks workspace required and lists names.
	foundRead := false
	for _, tm := range reg.List() {
		if tm.Name == "read_file" {
			foundRead = true
			hasReq := false
			if req, ok := tm.InputSchema["required"].([]string); ok {
				for _, k := range req {
					if k == "workspace" {
						hasReq = true
					}
				}
			}
			if !hasReq {
				t.Fatalf("expected workspace to be required in read_file schema: %+v", tm.InputSchema)
			}
		}
	}
	if !foundRead {
		t.Fatal("read_file not found in List()")
	}

	// list_workspaces works without workspace param.
	lw, err := reg.Call(ctx, "list_workspaces", json.RawMessage(`{}`))
	if err != nil || !strings.Contains(lw, `"alpha"`) || !strings.Contains(lw, `"beta"`) || !strings.Contains(lw, `"required": true`) {
		t.Fatalf("unexpected list_workspaces output: %s err=%v", lw, err)
	}

	// Explicit workspace routes cleanly to isolated directories.
	outA, err := reg.Call(ctx, "read_file", json.RawMessage(`{"workspace":"alpha","path":"secret.txt"}`))
	if err != nil || !strings.Contains(outA, "alpha") || strings.Contains(outA, "beta") {
		t.Fatalf("unexpected alpha read: %s err=%v", outA, err)
	}
	outB, err := reg.Call(ctx, "read_file", json.RawMessage(`{"workspace":"beta","path":"secret.txt"}`))
	if err != nil || !strings.Contains(outB, "beta") || strings.Contains(outB, "alpha") {
		t.Fatalf("unexpected beta read: %s err=%v", outB, err)
	}

	// Background job isolation across workspaces via manage_job.
	on := true
	cfg.UpdateSettings(nil, &on, nil, nil, nil)
	started, err := reg.Call(ctx, "manage_job", json.RawMessage(`{"workspace":"alpha","action":"start","command":"echo alpha-job"}`))
	if err != nil || !strings.Contains(started, "job-1") {
		t.Fatalf("failed to start job: %s err=%v", started, err)
	}
	// beta cannot inspect or stop alpha's job.
	if _, err := reg.Call(ctx, "manage_job", json.RawMessage(`{"workspace":"beta","action":"status","id":"job-1"}`)); err == nil {
		t.Fatal("expected beta manage_job status on alpha job to fail")
	}
	if _, err := reg.Call(ctx, "manage_job", json.RawMessage(`{"workspace":"beta","action":"stop","id":"job-1"}`)); err == nil {
		t.Fatal("expected beta manage_job stop on alpha job to fail")
	}
	// list filtered to beta does not include alpha's job.
	betaJobs, err := reg.Call(ctx, "manage_job", json.RawMessage(`{"workspace":"beta","action":"list"}`))
	if err != nil || strings.Contains(betaJobs, "job-1") {
		t.Fatalf("expected beta manage_job list to exclude job-1, got: %s err=%v", betaJobs, err)
	}
	// alpha can inspect its own job.
	alphaStatus, err := reg.Call(ctx, "manage_job", json.RawMessage(`{"workspace":"alpha","action":"status","id":"job-1"}`))
	if err != nil || !strings.Contains(alphaStatus, "job-1 [alpha]") {
		t.Fatalf("expected alpha manage_job status to succeed, got: %s err=%v", alphaStatus, err)
	}

	// Removing workspace down to 1 re-enables auto-select; removing the last one fails.
	if err := cfg.RemoveWorkspace("beta"); err != nil {
		t.Fatal(err)
	}
	if err := cfg.RemoveWorkspace("alpha"); err == nil {
		t.Fatal("expected removing the last workspace to fail")
	}
	outAfter, err := reg.Call(ctx, "read_file", json.RawMessage(`{"path":"secret.txt"}`))
	if err != nil || !strings.Contains(outAfter, "alpha") {
		t.Fatalf("expected auto-select after removing second workspace, got %s err=%v", outAfter, err)
	}
}

func TestSkillsDiscoveryFilteringAndJail(t *testing.T) {
	home := t.TempDir()
	proj := t.TempDir()
	dir1 := t.TempDir()
	dir2 := t.TempDir()

	// dir1 has "tdd" with references, scripts, and backup/recovery noise.
	tddDir := filepath.Join(dir1, "tdd")
	_ = os.MkdirAll(filepath.Join(tddDir, "references"), 0o755)
	_ = os.MkdirAll(filepath.Join(tddDir, "scripts"), 0o755)
	_ = os.WriteFile(filepath.Join(tddDir, "SKILL.md"), []byte("---\nname: tdd\ndescription: Red green loop\ncategory: engineering\ntrigger_keywords: test, tdd\n---\n# TDD Skill\n"), 0o644)
	_ = os.WriteFile(filepath.Join(tddDir, "SKILL.md.rea.backup"), []byte("stale backup"), 0o644)
	_ = os.WriteFile(filepath.Join(tddDir, "references", "guide.md"), []byte("guide body"), 0o644)
	_ = os.WriteFile(filepath.Join(tddDir, "references", "guide.md.recovery.123"), []byte("stale recovery"), 0o644)
	_ = os.WriteFile(filepath.Join(tddDir, "scripts", "check.mjs"), []byte("console.log(1)"), 0o644)

	// dir2 has duplicate "tdd" (should lose to dir1) and unique "unslop".
	tdd2 := filepath.Join(dir2, "tdd")
	_ = os.MkdirAll(tdd2, 0o755)
	_ = os.WriteFile(filepath.Join(tdd2, "SKILL.md"), []byte("---\nname: tdd\ndescription: Shadowed duplicate\n---\n# Shadow\n"), 0o644)
	unslop := filepath.Join(dir2, "unslop")
	_ = os.MkdirAll(unslop, 0o755)
	_ = os.WriteFile(filepath.Join(unslop, "SKILL.md"), []byte("---\nname: unslop\ndescription: Remove AI slop\ncategory: writing\n---\n# Unslop\n"), 0o644)

	cfg, err := config.NewState(home)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := cfg.SetProject(proj); err != nil {
		t.Fatal(err)
	}
	if _, err := cfg.AddSkillsDir(dir1); err != nil {
		t.Fatal(err)
	}
	if _, err := cfg.AddSkillsDir(dir2); err != nil {
		t.Fatal(err)
	}
	// Verify skills jail stays ON even if SkipJail is true for workspaces.
	skip := true
	cfg.UpdateSettings(nil, nil, nil, &skip, nil)

	reg := NewRegistry(cfg)
	ctx := context.Background()

	listOut, err := reg.Call(ctx, "list_skills", json.RawMessage(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(listOut, `"tdd"`) || !strings.Contains(listOut, `"Red green loop"`) || !strings.Contains(listOut, `"unslop"`) {
		t.Fatalf("unexpected list_skills output:\n%s", listOut)
	}
	if strings.Contains(listOut, "Shadowed duplicate") {
		t.Fatalf("expected first skillsDir to win duplicate name:\n%s", listOut)
	}
	if !strings.Contains(listOut, `"hasReferences": true`) || !strings.Contains(listOut, `"hasScripts": true`) {
		t.Fatalf("expected hasReferences/hasScripts flags:\n%s", listOut)
	}

	// Query filter works.
	filtered, err := reg.Call(ctx, "list_skills", json.RawMessage(`{"query":"slop"}`))
	if err != nil || !strings.Contains(filtered, `"unslop"`) || strings.Contains(filtered, `"tdd"`) {
		t.Fatalf("unexpected filtered list_skills:\n%s err=%v", filtered, err)
	}

	// read_skill SKILL.md lists supporting files and excludes backup/recovery noise.
	mdOut, err := reg.Call(ctx, "read_skill", json.RawMessage(`{"name":"tdd"}`))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(mdOut, "references/guide.md") || !strings.Contains(mdOut, "scripts/check.mjs") {
		t.Fatalf("expected supporting files listed:\n%s", mdOut)
	}
	if strings.Contains(mdOut, ".backup") || strings.Contains(mdOut, ".recovery") {
		t.Fatalf("backup/recovery files must be hidden:\n%s", mdOut)
	}

	// read_skill supporting reference works.
	refOut, err := reg.Call(ctx, "read_skill", json.RawMessage(`{"name":"tdd","file":"references/guide.md"}`))
	if err != nil || !strings.Contains(refOut, "guide body") {
		t.Fatalf("failed reading reference: %s err=%v", refOut, err)
	}
	// read_skill blocks backup files and path traversal even when SkipJail is true.
	if _, err := reg.Call(ctx, "read_skill", json.RawMessage(`{"name":"tdd","file":"SKILL.md.rea.backup"}`)); err == nil {
		t.Fatal("expected backup file read to fail")
	}
	if _, err := reg.Call(ctx, "read_skill", json.RawMessage(`{"name":"tdd","file":"../../etc/passwd"}`)); err == nil {
		t.Fatal("expected traversal outside skill dir to fail even when SkipJail is true")
	}

	// SkillInstructions builds a compact category-grouped catalog for MCP initialize.
	inst := reg.SkillInstructions()
	if !strings.Contains(inst, "Available skills (2):") || !strings.Contains(inst, "tdd") || !strings.Contains(inst, "unslop") {
		t.Fatalf("unexpected SkillInstructions:\n%s", inst)
	}

	// Registry.List dynamically populates read_skill.name enum with discovered skills.
	var foundReadSkill bool
	for _, tm := range reg.List() {
		if tm.Name != "read_skill" {
			continue
		}
		foundReadSkill = true
		if !strings.Contains(tm.Description, "(2 skills available)") {
			t.Fatalf("expected skill count in read_skill description, got %q", tm.Description)
		}
		props, _ := tm.InputSchema["properties"].(map[string]any)
		nameProp, _ := props["name"].(map[string]any)
		enumVals, _ := nameProp["enum"].([]string)
		if len(enumVals) != 2 {
			t.Fatalf("expected 2 enum skill names on read_skill, got %+v", enumVals)
		}
	}
	if !foundReadSkill {
		t.Fatal("read_skill missing from Registry.List()")
	}
}

func TestSkillInvocationClassificationAndRouter(t *testing.T) {
	reg, cfg, _ := newTestRegistry(t)
	ctx := context.Background()

	skillsDir := t.TempDir()
	writeSkill := func(name, content string) {
		dir := filepath.Join(skillsDir, name)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	writeSkill("skill-router", "---\nname: skill-router\ndescription: Route requests to hubs and leaves\ncategory: routing\n---\n# Router\n")
	writeSkill("diagnosing-bugs", "---\nname: diagnosing-bugs\ndescription: Systematic bug diagnosis\ncategory: debugging\n---\n# Debug\n")
	writeSkill("retro", "---\nname: retro\ndescription: Human-gated retrospective\ncategory: process\ndisable-model-invocation: true\n---\n# Retro\n")

	if _, err := cfg.AddSkillsDir(skillsDir); err != nil {
		t.Fatal(err)
	}

	// 1. SkillInstructions advertises model-invoked hubs + skill-router, excluding user-invoked names.
	inst := reg.SkillInstructions()
	for _, want := range []string{
		`read_skill("skill-router") FIRST`,
		"Model-invoked skills (2):",
		"skill-router",
		"diagnosing-bugs",
		"User-invoked skills (1 marked disable-model-invocation)",
	} {
		if !strings.Contains(inst, want) {
			t.Fatalf("expected %q in SkillInstructions:\n%s", want, inst)
		}
	}
	if strings.Contains(inst, "retro") {
		t.Fatalf("user-invoked skill name must not appear in auto-trigger SkillInstructions:\n%s", inst)
	}

	// 2. list_skills exposes disableModelInvocation metadata.
	listOut, err := reg.Call(ctx, "list_skills", json.RawMessage(`{}`))
	if err != nil {
		t.Fatalf("list_skills failed: %v", err)
	}
	if !strings.Contains(listOut, `"disableModelInvocation": true`) {
		t.Fatalf("expected disableModelInvocation flag in list_skills output:\n%s", listOut)
	}

	// 3. read_skill still keeps all 3 skills in enum and embeds routing/auto list in description
	// so clients that drop initialize.instructions (e.g. Gemini Web) still enforce Hub & Leaf rules.
	for _, tm := range reg.List() {
		if tm.Name != "read_skill" {
			continue
		}
		for _, want := range []string{
			`Call read_skill("skill-router") first for complex tasks.`,
			"Auto (2): diagnosing-bugs, skill-router.",
			"User-invoked (1): explicit/routed only.",
		} {
			if !strings.Contains(tm.Description, want) {
				t.Fatalf("expected %q in read_skill description, got %q", want, tm.Description)
			}
		}
		if strings.Contains(tm.Description, "retro") {
			t.Fatalf("user-invoked skill name must not appear in read_skill description: %q", tm.Description)
		}
		props, _ := tm.InputSchema["properties"].(map[string]any)
		nameProp, _ := props["name"].(map[string]any)
		enumVals, _ := nameProp["enum"].([]string)
		if len(enumVals) != 3 {
			t.Fatalf("expected all 3 skills in read_skill enum, got %+v", enumVals)
		}
	}
	if out, err := reg.Call(ctx, "read_skill", json.RawMessage(`{"name":"retro"}`)); err != nil || !strings.Contains(out, "# Retro") {
		t.Fatalf("expected explicit read_skill on user-invoked skill to succeed, got out=%q err=%v", out, err)
	}
}

func TestDiscoverSkillsCacheAndInvalidation(t *testing.T) {
	reg, cfg, _ := newTestRegistry(t)
	dir1 := t.TempDir()
	dir2 := t.TempDir()
	writeSkill := func(base, name string) {
		d := filepath.Join(base, name)
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(d, "SKILL.md"), []byte("---\nname: "+name+"\ndescription: desc\n---\n# "+name+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	writeSkill(dir1, "alpha")
	if _, err := cfg.AddSkillsDir(dir1); err != nil {
		t.Fatal(err)
	}
	first := reg.DiscoverSkills()
	if len(first) != 1 || first[0].Name != "alpha" {
		t.Fatalf("unexpected initial skills: %+v", first)
	}
	// Mutating the returned slice must not corrupt cached entries.
	first[0].Name = "mutated"
	// Adding a new skill within TTL hits cache until TTL expires or skillsDirs changes.
	writeSkill(dir1, "beta")
	cached := reg.DiscoverSkills()
	if len(cached) != 1 || cached[0].Name != "alpha" {
		t.Fatalf("expected isolated cached result [alpha], got %+v", cached)
	}
	// Changing skillsDirs immediately invalidates the cache.
	writeSkill(dir2, "gamma")
	if _, err := cfg.AddSkillsDir(dir2); err != nil {
		t.Fatal(err)
	}
	refreshed := reg.DiscoverSkills()
	if len(refreshed) != 3 {
		t.Fatalf("expected cache invalidation on skillsDirs change (3 skills), got %+v", refreshed)
	}
}

func TestToolAnnotationsAndDynamicFiltering(t *testing.T) {
	reg, cfg, _ := newTestRegistry(t)

	// With default settings (ReadOnly=false, ShellEnabled=false), shell tools must be hidden.
	listDefault := make(map[string]bool)
	for _, tm := range reg.List() {
		listDefault[tm.Name] = true
	}
	for _, hidden := range []string{"execute_command", "run_checks", "manage_job"} {
		if listDefault[hidden] {
			t.Fatalf("expected shell tool %q to be hidden when ShellEnabled=false", hidden)
		}
	}
	for _, removed := range []string{"search_files", "read_files", "write_file", "write_files", "edit_file", "get_current_project", "start_job", "job_status", "stop_job", "list_jobs"} {
		if listDefault[removed] {
			t.Fatalf("legacy tool %q should have been removed", removed)
		}
	}

	// Enable ReadOnly=true: write tools must also be hidden.
	ro := true
	cfg.UpdateSettings(&ro, nil, nil, nil, nil)
	for _, tm := range reg.List() {
		if tm.Name == "apply_edits" || tm.Name == "delete_file" || tm.Name == "move_file" || tm.Name == "git_commit" {
			t.Fatalf("expected write tool %q to be hidden in ReadOnly mode", tm.Name)
		}
	}

	// Enable Write + Shell: all active tools appear with accurate annotations.
	ro, sh := false, true
	cfg.UpdateSettings(&ro, &sh, nil, nil, nil)
	byName := make(map[string]map[string]any)
	for _, tm := range reg.List() {
		byName[tm.Name] = tm.Annotations
	}
	check := func(name string, wantRO, wantDest bool) {
		t.Helper()
		ann, ok := byName[name]
		if !ok {
			t.Fatalf("missing tool %q", name)
		}
		if ann["readOnlyHint"] != wantRO || ann["destructiveHint"] != wantDest {
			t.Fatalf("%s: got readOnlyHint=%v destructiveHint=%v, want %v/%v", name, ann["readOnlyHint"], ann["destructiveHint"], wantRO, wantDest)
		}
	}
	check("read_file", true, false)
	check("read_slices", true, false)
	check("batch_search", true, false)
	check("list_skills", true, false)
	check("apply_edits", false, true)
	check("delete_file", false, true)
	check("move_file", false, true)
	check("execute_command", false, true)
	check("run_checks", false, true)
	check("manage_job", false, true)
}
