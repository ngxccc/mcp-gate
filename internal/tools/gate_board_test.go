package tools

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
)

func TestBuildGateBoardArgs(t *testing.T) {
	got, err := buildGateBoardArgs("/tmp/repo", "coder-1", false, []string{"task", "list", "--ready"})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	want := []string{"--repo", "/tmp/repo", "--agent", "coder-1", "--json", "task", "list", "--ready"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}

	gotRaw, err := buildGateBoardArgs("/tmp/repo", "", true, []string{"status"})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	wantRaw := []string{"--repo", "/tmp/repo", "status"}
	if !reflect.DeepEqual(gotRaw, wantRaw) {
		t.Fatalf("got %v, want %v", gotRaw, wantRaw)
	}

	if _, err := buildGateBoardArgs("/tmp/repo", "", false, nil); err == nil {
		t.Fatal("expected error for empty args")
	}
	if _, err := buildGateBoardArgs("/tmp/repo", "", false, []string{"ok\x00bad"}); err == nil {
		t.Fatal("expected error for NUL byte")
	}
}

func TestNormalizeGateBoardSubArgs(t *testing.T) {
	cases := []struct {
		in, want []string
	}{
		{[]string{"tasks", "list"}, []string{"task", "list"}},
		{[]string{"findings", "list"}, []string{"finding", "list"}},
		{[]string{"task", "prove", "T-1", "--", "go", "test"}, []string{"task", "proof", "T-1", "--", "go", "test"}},
		{[]string{"proof", "T-1", "--", "go", "test"}, []string{"task", "proof", "T-1", "--", "go", "test"}},
		{[]string{"status"}, []string{"status"}},
	}
	for _, tc := range cases {
		if got := normalizeGateBoardSubArgs(tc.in); !reflect.DeepEqual(got, tc.want) {
			t.Errorf("normalizeGateBoardSubArgs(%v) = %v, want %v", tc.in, got, tc.want)
		}
	}
}

func TestBuildGbTaskSubArgs(t *testing.T) {
	prio := 1
	cases := []struct {
		name string
		in   gbTaskArgs
		want []string
	}{
		{
			name: "list ready",
			in:   gbTaskArgs{Action: "list", Ready: true, State: "todo", Kind: "code"},
			want: []string{"task", "list", "--ready", "--state", "todo", "--kind", "code"},
		},
		{
			name: "create full",
			in: gbTaskArgs{
				Action: "create", Agent: "planner", Title: "Fix bug", Desc: "details",
				Kind: "code", Prio: &prio, Scope: []string{"a.go", "b.go"}, Dep: []string{"T-0"},
				Proof: "go test ./...", NoAudit: true,
			},
			want: []string{"task", "create", "--title", "Fix bug", "--desc", "details", "--kind", "code", "--prio", "1", "--scope", "a.go,b.go", "--dep", "T-0", "--proof", "go test ./...", "--no-audit"},
		},
		{
			name: "create omits prio when nil",
			in:   gbTaskArgs{Action: "create", Agent: "planner", Title: "No prio"},
			want: []string{"task", "create", "--title", "No prio"},
		},
		{
			name: "proof",
			in:   gbTaskArgs{Action: "proof", Agent: "coder-1", TaskID: "T-1", Cmd: []string{"go", "test", "./..."}},
			want: []string{"task", "proof", "T-1", "--", "go", "test", "./..."},
		},
		{
			name: "finish",
			in:   gbTaskArgs{Action: "finish", Agent: "coder-1", TaskID: "T-1", Lease: "tok", NoFindingsVerified: true, Cmd: []string{"go", "test"}},
			want: []string{"task", "finish", "--lease", "tok", "--no-findings-verified", "T-1", "--", "go", "test"},
		},
		{
			name: "close",
			in:   gbTaskArgs{Action: "close", Agent: "coder-1", TaskID: "T-1", NoFindingsVerified: true},
			want: []string{"task", "close", "--no-findings-verified", "T-1"},
		},
		{
			name: "release",
			in:   gbTaskArgs{Action: "release", Agent: "coder-1", Lease: "tok-1"},
			want: []string{"task", "release", "--lease", "tok-1"},
		},
		{
			name: "block",
			in:   gbTaskArgs{Action: "block", Agent: "coder-1", TaskID: "T-1", Reason: "waiting on API"},
			want: []string{"task", "block", "--reason", "waiting on API", "T-1"},
		},
	}
	for _, tc := range cases {
		got, err := buildGbTaskSubArgs(tc.in)
		if err != nil {
			t.Fatalf("%s: unexpected err: %v", tc.name, err)
		}
		if !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%s: got %v, want %v", tc.name, got, tc.want)
		}
	}

	// Validation errors
	if _, err := buildGbTaskSubArgs(gbTaskArgs{Action: "claim", TaskID: "T-1"}); err == nil || !strings.Contains(err.Error(), "agent is required") {
		t.Fatalf("expected agent required error, got %v", err)
	}
	if _, err := buildGbTaskSubArgs(gbTaskArgs{Action: "proof", Agent: "coder-1", TaskID: "T-1"}); err == nil || !strings.Contains(err.Error(), "cmd is required") {
		t.Fatalf("expected cmd required error, got %v", err)
	}
	if _, err := buildGbTaskSubArgs(gbTaskArgs{Action: "prove", Agent: "coder-1", TaskID: "T-1"}); err == nil || !strings.Contains(err.Error(), "unknown gb_task action") {
		t.Fatalf("expected unknown action error, got %v", err)
	}
}

func TestEnrichGbTaskOutput(t *testing.T) {
	created := enrichGbTaskOutput("create", "", "planner", `{"id":"T-abc","state":"todo"}`)
	if !strings.Contains(created, `"next":"gb_task({\"action\":\"claim\",\"task_id\":\"T-abc\",\"agent\":\"planner\"})"`) {
		t.Fatalf("expected create next hint with extracted id, got %s", created)
	}
	claimed := enrichGbTaskOutput("claim", "T-abc", "coder-1", `{"task_id":"T-abc","state":"claimed"}`)
	if !strings.Contains(claimed, `"action\":\"finish\"`) || !strings.Contains(claimed, `"no_findings_verified\":true`) {
		t.Fatalf("expected claim next hint for finish, got %s", claimed)
	}
	submitted := enrichGbTaskOutput("submit", "T-abc", "coder-1", "OK T-abc -> in_review")
	if !strings.Contains(submitted, `next: call gb_task({"action":"close","task_id":"T-abc","agent":"coder-1","no_findings_verified":true})`) {
		t.Fatalf("expected submit plain-text next hint, got %s", submitted)
	}
}

func TestMergeCreateClaimOutput(t *testing.T) {
	createOut := `{"id":"T-999","title":"Fix X","state":"todo"}`
	claimOut := `{"task_id":"T-999","lease_token":"tok-abc","agent_id":"coder-1","state":"claimed","expires_at":123456}`
	if gotID := extractJSONTaskID(createOut); gotID != "T-999" {
		t.Fatalf("extractJSONTaskID = %q, want T-999", gotID)
	}
	merged := mergeCreateClaimOutput(createOut, claimOut, "T-999", "coder-1")
	for _, want := range []string{`"id":"T-999"`, `"lease_token":"tok-abc"`, `"state":"claimed"`, `"action\":\"finish\"`, `"no_findings_verified\":true`} {
		if !strings.Contains(merged, want) {
			t.Fatalf("expected %s in merged output, got %s", want, merged)
		}
	}
}

func TestGateBoardErrorHint(t *testing.T) {
	h := gateBoardErrorHint([]string{"task", "create", "--priority", "1"}, "coder-1", "flag provided but not defined: -priority")
	if !strings.Contains(h, "gb_task") {
		t.Fatalf("expected gb_task hint for raw task flag error, got %q", h)
	}
	if got := gateBoardErrorHint([]string{"task", "prove", "T-1"}, "coder-1", `error: unknown task subcommand "prove"`); !strings.Contains(got, "gb_task") {
		t.Fatalf("expected gb_task hint for unknown task subcommand prove, got %q", got)
	}
	if got := gateBoardErrorHint([]string{"task", "submit", "T-42"}, "coder-1", "error: constraint failed: ERR_TASK_PROOF_REQUIRED: code task requires fresh passing executable proof"); !strings.Contains(got, `"task_id":"T-42"`) || !strings.Contains(got, `"action":"finish"`) {
		t.Fatalf("expected pre-filled finish/proof MCP hint for ERR_TASK_PROOF_REQUIRED, got %q", got)
	}
	if got := gateBoardErrorHint([]string{"task", "close", "T-42"}, "coder-1", "error: constraint failed: ERR_AUDIT_REQUIRED: task requires audit coverage"); !strings.Contains(got, `"no_findings_verified":true`) || !strings.Contains(got, `"task_id":"T-42"`) {
		t.Fatalf("expected pre-filled close MCP hint for ERR_AUDIT_REQUIRED, got %q", got)
	}
	if got := gateBoardErrorHint([]string{"task", "close", "T-42"}, "coder-1", "error: constraint failed: ERR_INVALID_TASK_TRANSITION (1811)"); !strings.Contains(got, `"action":"show"`) {
		t.Fatalf("expected show hint for ERR_INVALID_TASK_TRANSITION, got %q", got)
	}
	if got := gateBoardErrorHint([]string{"task", "proof", "T-1"}, "coder-1", `error: run proof: exec: "-cmd": executable file not found in $PATH`); !strings.Contains(got, `gb_task({"action":"proof"`) {
		t.Fatalf("expected gb_task proof hint for run proof exec error, got %q", got)
	}
	if got := gateBoardErrorHint([]string{"task", "create"}, "", "error: --agent or GATE_BOARD_AGENT is required"); !strings.Contains(got, `"agent":"coder-1"`) {
		t.Fatalf("expected agent hint for missing agent error, got %q", got)
	}
	if got := gateBoardErrorHint([]string{"tasks", "list"}, "", `error: unknown command "tasks"`); !strings.Contains(got, "gb_task") || !strings.Contains(got, "gate_board") {
		t.Fatalf("expected hybrid tool hint for unknown command tasks, got %q", got)
	}
}

func TestFormatGateBoardErrorIncludesStdoutDetails(t *testing.T) {
	err := formatGateBoardError(
		errors.New("exit status 2"),
		[]string{"task", "create"},
		"coder-1",
		`{"ok":false,"lint":{"issues":[{"code":"SCOPE_OVERLAP","message":"scope overlaps T-123"}]}}`,
		"error: task lint failed",
	)
	msg := err.Error()
	if !strings.Contains(msg, "error: task lint failed") || !strings.Contains(msg, "SCOPE_OVERLAP") {
		t.Fatalf("expected both stderr and stdout lint report in error, got:\n%s", msg)
	}
}

func TestResolveGateBoardAgent(t *testing.T) {
	ctxAgy := WithClientName(context.Background(), "Antigravity")
	ctxClaude := WithClientName(context.Background(), "Claude Code")
	ctxUA := WithClientName(context.Background(), "Gemini/2.5 (Web)")
	ctxEmpty := context.Background()

	cases := []struct {
		name        string
		ctx         context.Context
		rawAgent    string
		defaultRole string
		want        string
	}{
		{"explicit role:instance kept verbatim", ctxAgy, "coder:deepseek-2", "coder", "coder:deepseek-2"},
		{"explicit role:instance kept even with empty ctx", ctxEmpty, "reviewer:claude", "coder", "reviewer:claude"},
		{"short canonical role expanded", ctxAgy, "coder", "planner", "coder:antigravity"},
		{"short canonical role case-insensitive", ctxClaude, "Reviewer", "coder", "reviewer:claude-code"},
		{"short canonical role with UA stripped", ctxUA, "researcher", "", "researcher:gemini"},
		{"short canonical role fallback mcp", ctxEmpty, "planner", "", "planner:mcp"},
		{"empty agent infers default role", ctxAgy, "", "planner", "planner:antigravity"},
		{"empty agent infers coder fallback mcp", ctxEmpty, "", "coder", "coder:mcp"},
		{"empty agent stays empty on read-only", ctxAgy, "", "", ""},
		{"legacy custom agent preserved", ctxAgy, "coder-1", "coder", "coder-1"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := resolveGateBoardAgent(tc.ctx, tc.rawAgent, tc.defaultRole); got != tc.want {
				t.Errorf("resolveGateBoardAgent(%q, %q) = %q, want %q", tc.rawAgent, tc.defaultRole, got, tc.want)
			}
		})
	}
}

func TestDefaultGateBoardRoles(t *testing.T) {
	if got := defaultGbTaskRole("create", false); got != "planner" {
		t.Errorf("defaultGbTaskRole(create, false) = %q, want planner", got)
	}
	if got := defaultGbTaskRole("create", true); got != "coder" {
		t.Errorf("defaultGbTaskRole(create, true) = %q, want coder", got)
	}
	for _, act := range []string{"claim", "proof", "finish", "submit", "close", "release", "block"} {
		if got := defaultGbTaskRole(act, false); got != "coder" {
			t.Errorf("defaultGbTaskRole(%q) = %q, want coder", act, got)
		}
	}
	for _, act := range []string{"list", "show"} {
		if got := defaultGbTaskRole(act, false); got != "" {
			t.Errorf("defaultGbTaskRole(%q) = %q, want empty", act, got)
		}
	}

	cliCases := []struct {
		args []string
		want string
	}{
		{[]string{"status"}, ""},
		{[]string{"task", "list"}, ""},
		{[]string{"task", "create"}, "planner"},
		{[]string{"task", "split"}, "planner"},
		{[]string{"task", "claim", "T-1"}, "coder"},
		{[]string{"review", "submit", "T-1"}, "reviewer"},
		{[]string{"review", "list"}, ""},
		{[]string{"finding", "create"}, "reviewer"},
		{[]string{"finding", "list"}, ""},
		{[]string{"rebuttal", "create"}, "reviewer"},
		{[]string{"lease", "renew"}, "coder"},
		{[]string{"lease", "list"}, ""},
	}
	for _, tc := range cliCases {
		if got := defaultGateBoardCLIRole(tc.args); got != tc.want {
			t.Errorf("defaultGateBoardCLIRole(%v) = %q, want %q", tc.args, got, tc.want)
		}
	}
}
