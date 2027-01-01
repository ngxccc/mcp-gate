package tools

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os/exec"
	"strconv"
	"strings"
	"time"
)

type gbTaskArgs struct {
	Action             string   `json:"action"`
	Agent              string   `json:"agent"`
	TaskID             string   `json:"task_id"`
	Title              string   `json:"title"`
	Desc               string   `json:"desc"`
	Kind               string   `json:"kind"`
	Prio               *int     `json:"prio"`
	Scope              []string `json:"scope"`
	Dep                []string `json:"dep"`
	Proof              string   `json:"proof"`
	Cmd                []string `json:"cmd"`
	NoFindingsVerified bool     `json:"no_findings_verified"`
	NoAudit            bool     `json:"no_audit"`
	Ready              bool     `json:"ready"`
	State              string   `json:"state"`
	Lease              string   `json:"lease"`
	Reason             string   `json:"reason"`
	Claim              bool     `json:"claim"`
}

func (r *Registry) gateBoardTools() []ToolDef {
	return []ToolDef{
		{
			Name:        "gb_task",
			Description: "Typed gate-board task ops (list|show|create|claim|proof|finish|submit|close|release|block).",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"action":               map[string]any{"type": "string", "enum": []string{"list", "show", "create", "claim", "proof", "finish", "submit", "close", "release", "block"}},
					"agent":                map[string]any{"type": "string", "description": "Required for writes"},
					"task_id":              map[string]any{"type": "string"},
					"title":                map[string]any{"type": "string"},
					"desc":                 map[string]any{"type": "string"},
					"kind":                 map[string]any{"type": "string", "enum": []string{"code", "audit", "chore", "docs"}},
					"prio":                 map[string]any{"type": "integer"},
					"scope":                map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
					"dep":                  map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
					"proof":                map[string]any{"type": "string"},
					"cmd":                  map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "Argv for proof/finish"},
					"no_findings_verified": map[string]any{"type": "boolean"},
					"no_audit":             map[string]any{"type": "boolean"},
					"ready":                map[string]any{"type": "boolean"},
					"state":                map[string]any{"type": "string"},
					"lease":                map[string]any{"type": "string"},
					"reason":               map[string]any{"type": "string"},
					"claim":                map[string]any{"type": "boolean", "description": "Auto-claim on create"},
				},
				"required": []string{"action"},
			},
			Write: false,
			Run:   r.runGbTask,
		},
		{
			Name:        "gate_board",
			Description: "Run gate-board CLI for status|sync|finding|cov|review|lease|init (use gb_task for task ops).",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"args":  map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "CLI tokens (singular: task/finding)"},
					"agent": map[string]any{"type": "string", "description": "Required for writes"},
					"raw":   map[string]any{"type": "boolean"},
				},
				"required": []string{"args"},
			},
			Write: false,
			Run:   r.runGateBoard,
		},
	}
}

func normalizeGateBoardSubArgs(subArgs []string) []string {
	if len(subArgs) == 0 {
		return subArgs
	}
	out := append([]string(nil), subArgs...)
	switch out[0] {
	case "tasks":
		out[0] = "task"
	case "findings":
		out[0] = "finding"
	case "proof", "prove":
		if len(out) >= 2 && strings.HasPrefix(out[1], "T-") {
			out = append([]string{"task", "proof"}, out[1:]...)
		}
	}
	if len(out) >= 2 && out[0] == "task" && out[1] == "prove" {
		out[1] = "proof"
	}
	return out
}

func buildGbTaskSubArgs(a gbTaskArgs) ([]string, error) {
	act := strings.TrimSpace(a.Action)
	agent := strings.TrimSpace(a.Agent)
	tid := strings.TrimSpace(a.TaskID)

	requireAgent := func() error {
		if agent == "" {
			return fmt.Errorf("agent is required for gb_task(action=%q); next: retry gb_task with \"agent\":\"coder-1\"", act)
		}
		return nil
	}
	requireTaskID := func() error {
		if tid == "" {
			return fmt.Errorf("task_id is required for gb_task(action=%q); next: call gb_task({\"action\":\"list\"}) to find task_id", act)
		}
		return nil
	}

	switch act {
	case "list":
		out := []string{"task", "list"}
		if a.Ready {
			out = append(out, "--ready")
		}
		if s := strings.TrimSpace(a.State); s != "" {
			out = append(out, "--state", s)
		}
		if k := strings.TrimSpace(a.Kind); k != "" {
			out = append(out, "--kind", k)
		}
		return out, nil

	case "show":
		if err := requireTaskID(); err != nil {
			return nil, err
		}
		return []string{"task", "show", tid}, nil

	case "create":
		if err := requireAgent(); err != nil {
			return nil, err
		}
		title := strings.TrimSpace(a.Title)
		if title == "" {
			return nil, fmt.Errorf("title is required for gb_task(action=\"create\")")
		}
		out := []string{"task", "create", "--title", title}
		if d := strings.TrimSpace(a.Desc); d != "" {
			out = append(out, "--desc", d)
		}
		if k := strings.TrimSpace(a.Kind); k != "" {
			out = append(out, "--kind", k)
		}
		if a.Prio != nil {
			out = append(out, "--prio", strconv.Itoa(*a.Prio))
		}
		if len(a.Scope) > 0 {
			out = append(out, "--scope", strings.Join(a.Scope, ","))
		}
		if len(a.Dep) > 0 {
			out = append(out, "--dep", strings.Join(a.Dep, ","))
		}
		if p := strings.TrimSpace(a.Proof); p != "" {
			out = append(out, "--proof", p)
		}
		if a.NoAudit {
			out = append(out, "--no-audit")
		}
		return out, nil

	case "claim":
		if err := requireAgent(); err != nil {
			return nil, err
		}
		if err := requireTaskID(); err != nil {
			return nil, err
		}
		return []string{"task", "claim", tid}, nil

	case "proof":
		if err := requireAgent(); err != nil {
			return nil, err
		}
		if err := requireTaskID(); err != nil {
			return nil, err
		}
		if len(a.Cmd) == 0 {
			return nil, fmt.Errorf("cmd is required for gb_task(action=\"proof\"); next: pass \"cmd\":[\"<bin>\",\"<arg>...\"]")
		}
		out := make([]string, 0, 4+len(a.Cmd))
		out = append(out, "task", "proof", tid, "--")
		out = append(out, a.Cmd...)
		return out, nil

	case "finish":
		if err := requireAgent(); err != nil {
			return nil, err
		}
		if err := requireTaskID(); err != nil {
			return nil, err
		}
		if len(a.Cmd) == 0 {
			return nil, fmt.Errorf("cmd is required for gb_task(action=\"finish\"); next: pass \"cmd\":[\"<bin>\",\"<arg>...\"]")
		}
		out := []string{"task", "finish"}
		if l := strings.TrimSpace(a.Lease); l != "" {
			out = append(out, "--lease", l)
		}
		if a.NoFindingsVerified {
			out = append(out, "--no-findings-verified")
		}
		out = append(out, tid, "--")
		out = append(out, a.Cmd...)
		return out, nil

	case "submit":
		if err := requireAgent(); err != nil {
			return nil, err
		}
		if err := requireTaskID(); err != nil {
			return nil, err
		}
		out := []string{"task", "submit"}
		if l := strings.TrimSpace(a.Lease); l != "" {
			out = append(out, "--lease", l)
		}
		out = append(out, tid)
		return out, nil

	case "close":
		if err := requireAgent(); err != nil {
			return nil, err
		}
		if err := requireTaskID(); err != nil {
			return nil, err
		}
		out := []string{"task", "close"}
		if a.NoFindingsVerified {
			out = append(out, "--no-findings-verified")
		}
		out = append(out, tid)
		return out, nil

	case "release":
		if err := requireAgent(); err != nil {
			return nil, err
		}
		lease := strings.TrimSpace(a.Lease)
		if lease == "" {
			return nil, fmt.Errorf("lease is required for gb_task(action=\"release\"); next: pass \"lease\":\"<token>\" from claim output")
		}
		return []string{"task", "release", "--lease", lease}, nil

	case "block":
		if err := requireAgent(); err != nil {
			return nil, err
		}
		if err := requireTaskID(); err != nil {
			return nil, err
		}
		reason := strings.TrimSpace(a.Reason)
		if reason == "" {
			return nil, fmt.Errorf("reason is required for gb_task(action=\"block\")")
		}
		return []string{"task", "block", "--reason", reason, tid}, nil

	default:
		return nil, fmt.Errorf("unknown gb_task action %q; valid actions: list|show|create|claim|proof|finish|submit|close|release|block", act)
	}
}

func buildGateBoardArgs(repoPath, agent string, raw bool, subArgs []string) ([]string, error) {
	if len(subArgs) == 0 {
		return nil, fmt.Errorf("args must not be empty")
	}
	for _, a := range subArgs {
		if strings.ContainsRune(a, 0) {
			return nil, fmt.Errorf("args must not contain NUL bytes")
		}
	}
	out := []string{"--repo", repoPath}
	if a := strings.TrimSpace(agent); a != "" {
		out = append(out, "--agent", a)
	}
	if !raw {
		out = append(out, "--json")
	}
	out = append(out, subArgs...)
	return out, nil
}

func (r *Registry) execGateBoardCLI(ctx context.Context, repoPath, agent string, raw bool, subArgs []string) (string, error) {
	argv, err := buildGateBoardArgs(repoPath, agent, raw, subArgs)
	if err != nil {
		return "", err
	}
	bin, err := exec.LookPath("gate-board")
	if err != nil {
		return "", fmt.Errorf("gate-board binary not found on PATH: %w", err)
	}

	cctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	cmd := exec.CommandContext(cctx, bin, argv...)
	cmd.Dir = repoPath
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	runErr := cmd.Run()
	out := strings.TrimSpace(stdout.String())
	errOut := strings.TrimSpace(stderr.String())
	if runErr != nil {
		return "", formatGateBoardError(runErr, subArgs, agent, out, errOut)
	}
	if out == "" {
		return errOut, nil
	}
	return out, nil
}

type clientNameCtxKey struct{}

// WithClientName attaches the connected MCP client name to ctx for downstream
// tools (such as gate-board agent identity normalization).
func WithClientName(ctx context.Context, name string) context.Context {
	name = strings.TrimSpace(name)
	if name == "" {
		return ctx
	}
	return context.WithValue(ctx, clientNameCtxKey{}, name)
}

func clientNameFromCtx(ctx context.Context) string {
	if v, ok := ctx.Value(clientNameCtxKey{}).(string); ok {
		return strings.TrimSpace(v)
	}
	return ""
}

func isCanonicalRole(role string) bool {
	switch role {
	case "planner", "coder", "reviewer", "researcher":
		return true
	default:
		return false
	}
}

func slugifyClientName(raw string) string {
	s := strings.TrimSpace(raw)
	if idx := strings.IndexAny(s, "/("); idx > 0 {
		s = strings.TrimSpace(s[:idx])
	}
	s = strings.ToLower(s)
	var b strings.Builder
	prevDash := false
	for _, r := range s {
		switch {
		case (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9'):
			b.WriteRune(r)
			prevDash = false
		case !prevDash && b.Len() > 0:
			b.WriteByte('-')
			prevDash = true
		}
		if b.Len() >= 24 {
			break
		}
	}
	out := strings.Trim(b.String(), "-")
	if out == "" {
		return "mcp"
	}
	return out
}

func resolveGateBoardAgent(ctx context.Context, rawAgent, defaultRole string) string {
	ag := strings.TrimSpace(rawAgent)
	if strings.Contains(ag, ":") {
		return ag
	}
	client := slugifyClientName(clientNameFromCtx(ctx))
	if ag == "" {
		if defaultRole == "" {
			return ""
		}
		return defaultRole + ":" + client
	}
	lower := strings.ToLower(ag)
	if isCanonicalRole(lower) {
		return lower + ":" + client
	}
	return ag
}

func defaultGbTaskRole(action string, autoClaim bool) string {
	switch strings.TrimSpace(action) {
	case "create":
		if autoClaim {
			return "coder"
		}
		return "planner"
	case "claim", "proof", "finish", "submit", "close", "release", "block":
		return "coder"
	default:
		return ""
	}
}

func defaultGateBoardCLIRole(normArgs []string) string {
	if len(normArgs) == 0 {
		return ""
	}
	switch normArgs[0] {
	case "task":
		if len(normArgs) < 2 {
			return ""
		}
		switch normArgs[1] {
		case "create", "split", "plan":
			return "planner"
		case "claim", "proof", "finish", "submit", "close", "release", "block", "reopen", "archive":
			return "coder"
		default:
			return ""
		}
	case "review", "finding", "rebuttal":
		if len(normArgs) >= 2 && (normArgs[1] == "list" || normArgs[1] == "show") {
			return ""
		}
		return "reviewer"
	case "lease":
		if len(normArgs) >= 2 && normArgs[1] == "list" {
			return ""
		}
		return "coder"
	default:
		return ""
	}
}

func (r *Registry) runGbTask(ctx context.Context, raw json.RawMessage) (string, error) {
	ws, err := r.workspaceOf(ctx)
	if err != nil {
		return "", err
	}
	a, err := decodeArgs[gbTaskArgs](raw)
	if err != nil {
		return "", err
	}
	a.Agent = resolveGateBoardAgent(ctx, a.Agent, defaultGbTaskRole(a.Action, a.Claim))
	subArgs, err := buildGbTaskSubArgs(a)
	if err != nil {
		return "", err
	}
	out, err := r.execGateBoardCLI(ctx, ws.Path, a.Agent, false, subArgs)
	if err != nil {
		return "", err
	}
	if a.Action == "create" && a.Claim {
		tid := extractJSONTaskID(out)
		if tid == "" {
			return "", fmt.Errorf("created task but could not parse task id to auto-claim: %s", truncateRunes(out, 500))
		}
		claimOut, claimErr := r.execGateBoardCLI(ctx, ws.Path, a.Agent, false, []string{"task", "claim", tid})
		if claimErr != nil {
			return "", fmt.Errorf("task %s created (state=todo) but auto-claim failed: %w", tid, claimErr)
		}
		return mergeCreateClaimOutput(out, claimOut, tid, a.Agent), nil
	}
	return enrichGbTaskOutput(a.Action, a.TaskID, a.Agent, out), nil
}

func (r *Registry) runGateBoard(ctx context.Context, raw json.RawMessage) (string, error) {
	ws, err := r.workspaceOf(ctx)
	if err != nil {
		return "", err
	}
	a, err := decodeArgs[struct {
		Args  []string `json:"args"`
		Agent string   `json:"agent"`
		Raw   bool     `json:"raw"`
	}](raw)
	if err != nil {
		return "", err
	}
	normArgs := normalizeGateBoardSubArgs(a.Args)
	agent := resolveGateBoardAgent(ctx, a.Agent, defaultGateBoardCLIRole(normArgs))
	return r.execGateBoardCLI(ctx, ws.Path, agent, a.Raw, normArgs)
}

func gbTaskNextStep(action, taskID, agent string) string {
	tid := strings.TrimSpace(taskID)
	if tid == "" {
		tid = "<task-id>"
	}
	ag := strings.TrimSpace(agent)
	if ag == "" {
		ag = "coder-1"
	}
	switch action {
	case "create":
		return fmt.Sprintf(`gb_task({"action":"claim","task_id":%q,"agent":%q})`, tid, ag)
	case "claim":
		return fmt.Sprintf(`gb_task({"action":"finish","task_id":%q,"agent":%q,"cmd":["<test-cmd>"],"no_findings_verified":true})`, tid, ag)
	case "proof":
		return fmt.Sprintf(`gb_task({"action":"submit","task_id":%q,"agent":%q})`, tid, ag)
	case "submit":
		return fmt.Sprintf(`gb_task({"action":"close","task_id":%q,"agent":%q,"no_findings_verified":true})`, tid, ag)
	default:
		return ""
	}
}

func enrichGbTaskOutput(action, taskID, agent, out string) string {
	if out == "" {
		return out
	}
	if strings.HasPrefix(out, "{") {
		var obj map[string]any
		if err := json.Unmarshal([]byte(out), &obj); err == nil {
			if taskID == "" {
				if id, ok := obj["id"].(string); ok && id != "" {
					taskID = id
				} else if id, ok := obj["task_id"].(string); ok && id != "" {
					taskID = id
				}
			}
			if next := gbTaskNextStep(action, taskID, agent); next != "" {
				obj["next"] = next
				if b, err := json.Marshal(obj); err == nil {
					return string(b)
				}
			}
		}
		return out
	}
	if next := gbTaskNextStep(action, taskID, agent); next != "" {
		return out + "\nnext: call " + next
	}
	return out
}

func extractJSONTaskID(raw string) string {
	if !strings.HasPrefix(raw, "{") {
		return ""
	}
	var obj map[string]any
	if err := json.Unmarshal([]byte(raw), &obj); err != nil {
		return ""
	}
	if id, ok := obj["id"].(string); ok && id != "" {
		return id
	}
	if id, ok := obj["task_id"].(string); ok && id != "" {
		return id
	}
	return ""
}

func mergeCreateClaimOutput(createOut, claimOut, taskID, agent string) string {
	var created map[string]any
	if err := json.Unmarshal([]byte(createOut), &created); err != nil {
		return enrichGbTaskOutput("claim", taskID, agent, claimOut)
	}
	var claimed map[string]any
	if err := json.Unmarshal([]byte(claimOut), &claimed); err == nil {
		for _, k := range []string{"lease_token", "agent_id", "state", "expires_at"} {
			if v, ok := claimed[k]; ok {
				created[k] = v
			}
		}
	}
	if next := gbTaskNextStep("claim", taskID, agent); next != "" {
		created["next"] = next
	}
	if b, err := json.Marshal(created); err == nil {
		return string(b)
	}
	return claimOut
}

func extractTaskID(subArgs []string) string {
	for _, a := range subArgs {
		if strings.HasPrefix(a, "T-") {
			return a
		}
	}
	return "<task-id>"
}

func formatGateBoardError(runErr error, subArgs []string, agent, out, errOut string) error {
	var parts []string
	if errOut != "" {
		parts = append(parts, errOut)
	}
	if out != "" && out != errOut {
		parts = append(parts, truncateRunes(out, 2000))
	}
	msg := strings.Join(parts, "\n")
	hint := gateBoardErrorHint(subArgs, agent, msg)
	if msg != "" {
		return fmt.Errorf("gate-board failed: %w: %s%s", runErr, msg, hint)
	}
	return fmt.Errorf("gate-board failed: %w%s", runErr, hint)
}

func gateBoardErrorHint(subArgs []string, agent, errMsg string) string {
	lower := strings.ToLower(errMsg)
	tid := extractTaskID(subArgs)
	ag := strings.TrimSpace(agent)
	if ag == "" {
		ag = "coder-1"
	}

	if strings.Contains(lower, "err_task_proof_required") {
		return fmt.Sprintf("\nnext: call gb_task({\"action\":\"finish\",\"task_id\":%q,\"agent\":%q,\"cmd\":[\"<test-cmd>\"],\"no_findings_verified\":true}) or gb_task({\"action\":\"proof\",\"task_id\":%q,\"agent\":%q,\"cmd\":[\"<test-cmd>\"]})", tid, ag, tid, ag)
	}
	if strings.Contains(lower, "err_audit_required") {
		return fmt.Sprintf("\nnext: call gb_task({\"action\":\"close\",\"task_id\":%q,\"agent\":%q,\"no_findings_verified\":true}) if zero findings, or link verified findings first", tid, ag)
	}
	if strings.Contains(lower, "err_invalid_task_transition") {
		return fmt.Sprintf("\nnext: call gb_task({\"action\":\"show\",\"task_id\":%q}) to check state (flow: claim -> proof -> submit -> close, or claim -> finish)", tid)
	}
	if strings.Contains(lower, "unknown task subcommand") {
		return "\nnext: use gb_task with action in [list,show,create,claim,proof,finish,submit,close,release,block]"
	}
	if strings.Contains(lower, "gate_board_agent is required") || strings.Contains(lower, "--agent or gate_board_agent") {
		return "\nnext: retry with top-level JSON field \"agent\":\"coder-1\" on mutating gb_task/gate_board calls"
	}
	if strings.Contains(lower, "usage: task proof") || strings.Contains(lower, "run proof: exec:") {
		return fmt.Sprintf("\nnext: call gb_task({\"action\":\"proof\",\"task_id\":%q,\"agent\":%q,\"cmd\":[\"<bin>\",\"<arg>...\"]})", tid, ag)
	}
	if strings.Contains(lower, "executable proof required") {
		return "\nnext: pass \"proof\":\"<cmd>\" in gb_task({\"action\":\"create\",...}) or run gb_task({\"action\":\"proof\",...}) before closing"
	}
	if !strings.Contains(lower, "flag provided but not defined") && !strings.Contains(lower, "unknown command") {
		return ""
	}
	if len(subArgs) >= 1 && subArgs[0] == "task" {
		return "\nnext: use gb_task({\"action\":\"...\"}) instead of raw task flags"
	}
	if len(subArgs) >= 2 && subArgs[0] == "finding" && subArgs[1] == "resolve" {
		return "\nnext: call gate_board({\"args\":[\"finding\",\"resolve\",\"--decision\",\"confirm\",\"--rationale\",\"<text>\",\"<finding-id>\"],\"agent\":\"coder-1\"})"
	}
	return "\nnext: use gb_task for task ops, or gate_board with args starting with status|sync|finding|cov|review|rebuttal|review-pack|lease|serve|init"
}
