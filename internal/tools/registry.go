package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"mcp-gate/internal/config"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

type (
	workspaceCtxKey   struct{}
	callMetricsCtxKey struct{}
)

type callMetrics struct {
	mu        sync.Mutex
	truncated bool
}

func (m *callMetrics) markTruncated() {
	if m == nil {
		return
	}
	m.mu.Lock()
	m.truncated = true
	m.mu.Unlock()
}

func (m *callMetrics) isTruncated() bool {
	if m == nil {
		return false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.truncated
}

func markTruncated(ctx context.Context) {
	if m, ok := ctx.Value(callMetricsCtxKey{}).(*callMetrics); ok {
		m.markTruncated()
	}
}

// WithWorkspace binds a resolved workspace to a tool execution context.
func WithWorkspace(ctx context.Context, ws config.Workspace) context.Context {
	return context.WithValue(ctx, workspaceCtxKey{}, ws)
}

// WorkspaceFromContext extracts a workspace bound to ctx, if any.
func WorkspaceFromContext(ctx context.Context) (config.Workspace, bool) {
	ws, ok := ctx.Value(workspaceCtxKey{}).(config.Workspace)
	return ws, ok && ws.Path != ""
}

type ToolMeta struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	InputSchema map[string]any `json:"inputSchema"`
	Annotations map[string]any `json:"annotations,omitempty"`
}

type ToolDef struct {
	Name        string
	Description string
	InputSchema map[string]any
	ReadOnly    bool
	Destructive bool
	Write       bool
	Shell       bool
	OpenWorld   bool
	NoWorkspace bool
	Available   func() bool
	Run         func(ctx context.Context, raw json.RawMessage) (string, error)
}

type CallRecord struct {
	TS            string `json:"ts"`
	Tool          string `json:"tool"`
	Workspace     string `json:"workspace,omitempty"`
	OK            bool   `json:"ok"`
	MS            int64  `json:"ms"`
	US            int64  `json:"us"`
	RequestBytes  int    `json:"reqBytes,omitempty"`
	ResponseBytes int    `json:"respBytes,omitempty"`
	Truncated     bool   `json:"truncated,omitempty"`
	Detail        string `json:"detail,omitempty"`
}

type ToolStats struct {
	Calls              int64 `json:"calls"`
	Errors             int64 `json:"errors"`
	TotalResponseBytes int64 `json:"totalRespBytes"`
	MaxResponseBytes   int   `json:"maxRespBytes"`
	Truncated          int64 `json:"truncated"`
}

type StatsSnapshot struct {
	TotalCalls         int64                `json:"totalCalls"`
	TotalErrors        int64                `json:"totalErrors"`
	TotalResponseBytes int64                `json:"totalRespBytes"`
	TotalTruncated     int64                `json:"totalTruncated"`
	TelemetryDropped   int64                `json:"telemetryDropped,omitempty"`
	ByTool             map[string]ToolStats `json:"byTool,omitempty"`
	RecentCalls        []CallRecord         `json:"recentCalls"`
}

type Registry struct {
	cfg          *config.State
	tools        []ToolDef
	byKey        map[string]ToolDef
	allowedTools map[string]bool
	allowAnyCwd  bool

	mu             sync.Mutex
	totalCalls     int64
	totalErrors    int64
	totalRespBytes int64
	totalTruncated int64
	byTool         map[string]ToolStats
	recentCalls    []CallRecord

	jobsMu sync.Mutex
	jobs   map[string]*Job
	jobSeq int

	skillsMu       sync.Mutex
	skillsCacheKey string
	skillsCache    []SkillMeta
	skillsCacheAt  time.Time

	listMu       sync.Mutex
	listCacheKey string
	listCache    []ToolMeta

	lsp       *LSPManager
	telemetry atomic.Pointer[TelemetryLogger]
}

// SetAllowAnyCwd enables dynamic per-call directory resolution via `cwd`
// (or an absolute `workspace` path) for trusted local stdio/CLI hosts like agy/omp.
func (r *Registry) SetAllowAnyCwd(enabled bool) {
	r.allowAnyCwd = enabled
}

// SetTelemetryLogger attaches an optional async JSONL telemetry logger to the registry.
func (r *Registry) SetTelemetryLogger(tl *TelemetryLogger) {
	r.telemetry.Store(tl)
}

// TelemetryLogger returns the currently attached telemetry logger, if any.
func (r *Registry) TelemetryLogger() *TelemetryLogger {
	return r.telemetry.Load()
}

// CloseTelemetry flushes and closes the attached telemetry logger, if any.
func (r *Registry) CloseTelemetry(ctx context.Context) error {
	tl := r.telemetry.Swap(nil)
	if tl == nil {
		return nil
	}
	return tl.Close(ctx)
}

func NewRegistry(cfg *config.State) *Registry {
	r := &Registry{
		cfg:    cfg,
		byKey:  make(map[string]ToolDef),
		byTool: make(map[string]ToolStats),
		jobs:   make(map[string]*Job),
		lsp:    NewLSPManager(),
	}
	r.registerAll()
	for _, t := range r.tools {
		r.byKey[t.Name] = t
	}
	return r
}

// FastProfileTools is the compact high-leverage toolset for local coding agents
// (e.g. Antigravity / OMP) that already have built-in single-file/shell tools.
var FastProfileTools = []string{
	"batch_search",
	"read_slices",
	"quick_outline",
	"apply_edits",
	"ast_edit",
	"run_checks",
	"git_commit_context",
	"git_commit",
}

// SetToolFilter restricts exposed and callable tools by profile ("full" or
// "fast") or an explicit list of tool names (which overrides profile).
func (r *Registry) SetToolFilter(profile string, explicit []string) error {
	if len(explicit) > 0 {
		set := make(map[string]bool, len(explicit))
		for _, raw := range explicit {
			name := strings.TrimSpace(raw)
			if name == "" {
				continue
			}
			if _, ok := r.byKey[name]; !ok {
				return fmt.Errorf("unknown tool %q in --tools", name)
			}
			set[name] = true
		}
		if len(set) == 0 {
			return errors.New("--tools must specify at least one tool name")
		}
		r.allowedTools = set
		return nil
	}
	switch strings.ToLower(strings.TrimSpace(profile)) {
	case "", "full":
		r.allowedTools = nil
		return nil
	case "fast":
		set := make(map[string]bool, len(FastProfileTools))
		for _, name := range FastProfileTools {
			set[name] = true
		}
		r.allowedTools = set
		return nil
	default:
		return fmt.Errorf("unknown tool profile %q (expected full or fast)", profile)
	}
}

func (r *Registry) toolAllowed(name string) bool {
	if r.allowedTools == nil {
		return true
	}
	return r.allowedTools[name]
}

func (r *Registry) registerAll() {
	r.tools = append(r.tools, r.fileTools()...)
	r.tools = append(r.tools, r.astTools()...)
	r.tools = append(r.tools, r.searchTools()...)
	r.tools = append(r.tools, r.outlineTools()...)
	r.tools = append(r.tools, r.gitTools()...)
	r.tools = append(r.tools, r.worktreeTools()...)
	r.tools = append(r.tools, r.ghTools()...)
	r.tools = append(r.tools, r.commitTools()...)
	r.tools = append(r.tools, r.gateBoardTools()...)
	r.tools = append(r.tools, r.shellTools()...)
	r.tools = append(r.tools, r.networkTools()...)
	r.tools = append(r.tools, r.skillTools()...)
	r.tools = append(r.tools, r.miscTools()...)
}

func (r *Registry) List() []ToolMeta {
	snap := r.cfg.Snapshot()
	multiWS := len(snap.Workspaces) > 1
	wsNames := make([]string, len(snap.Workspaces))
	for i, w := range snap.Workspaces {
		wsNames[i] = w.Name
	}
	var wsDesc string
	if multiWS {
		wsDesc = "Workspace: " + strings.Join(wsNames, " | ")
	} else if len(wsNames) == 1 {
		wsDesc = fmt.Sprintf("Workspace (default: %s)", wsNames[0])
	} else {
		wsDesc = "Workspace name"
	}

	var skills []SkillMeta
	var availMask uint64
	for i, t := range r.tools {
		if t.Available != nil && t.Available() && i < 64 {
			availMask |= 1 << i
		}
		if t.Name == "read_skill" {
			skills = r.DiscoverSkills()
		}
	}
	var keyBuf strings.Builder
	fmt.Fprintf(&keyBuf, "%t|%t|%t|%t|%t|%d|%s", multiWS, r.allowAnyCwd, snap.SkipJail, snap.ShellEnabled, snap.ReadOnly, availMask, wsDesc)
	for _, s := range skills {
		keyBuf.WriteByte('|')
		keyBuf.WriteString(s.Name)
		if s.DisableModelInvocation {
			keyBuf.WriteByte('!')
		}
	}
	cacheKey := keyBuf.String()

	r.listMu.Lock()
	if r.listCacheKey == cacheKey && r.listCache != nil {
		cached := make([]ToolMeta, len(r.listCache))
		copy(cached, r.listCache)
		r.listMu.Unlock()
		return cached
	}
	r.listMu.Unlock()

	out := make([]ToolMeta, 0, len(r.tools))
	for i, t := range r.tools {
		if !r.toolAllowed(t.Name) {
			continue
		}
		if t.Name == "set_project" && !snap.SkipJail {
			continue
		}
		if t.Shell && !snap.ShellEnabled {
			continue
		}
		if t.Write && snap.ReadOnly {
			continue
		}
		if t.Available != nil {
			if i < 64 {
				if availMask&(1<<i) == 0 {
					continue
				}
			} else if !t.Available() {
				continue
			}
		}
		schema := t.InputSchema
		desc := t.Description
		if !t.NoWorkspace {
			if r.allowAnyCwd {
				schema = withCwdSchema(t.InputSchema)
			} else {
				schema = withWorkspaceSchema(t.InputSchema, wsDesc, multiWS)
			}
		}
		if t.Name == "read_skill" && len(skills) > 0 {
			schema, desc = withSkillEnumSchema(schema, desc, skills)
		}
		out = append(out, ToolMeta{
			Name:        t.Name,
			Description: desc,
			InputSchema: schema,
			Annotations: map[string]any{
				"readOnlyHint":    t.ReadOnly,
				"destructiveHint": !t.ReadOnly && t.Destructive,
				"openWorldHint":   t.OpenWorld,
			},
		})
	}
	r.listMu.Lock()
	r.listCacheKey = cacheKey
	r.listCache = make([]ToolMeta, len(out))
	copy(r.listCache, out)
	r.listMu.Unlock()
	return out
}

func withSkillEnumSchema(base map[string]any, desc string, skills []SkillMeta) (map[string]any, string) {
	names := make([]string, len(skills))
	var autoNames []string
	userCount := 0
	hasRouter := false
	for i, s := range skills {
		names[i] = s.Name
		if s.DisableModelInvocation {
			userCount++
			continue
		}
		if s.Name == "skill-router" {
			hasRouter = true
		}
		autoNames = append(autoNames, s.Name)
	}
	autoLabel := ""
	if len(autoNames) > 0 {
		const maxInlineAuto = 24
		shown := autoNames
		suffix := ""
		if len(shown) > maxInlineAuto {
			shown = shown[:maxInlineAuto]
			suffix = ", ..."
		}
		autoLabel = strings.Join(shown, ", ") + suffix
	}
	switch {
	case userCount > 0 && hasRouter:
		desc = fmt.Sprintf(`Call read_skill("skill-router") first for complex tasks. Auto (%d): %s. User-invoked (%d): explicit/routed only.`,
			len(autoNames), autoLabel, userCount)
	case userCount > 0 && len(autoNames) > 0:
		desc = fmt.Sprintf(`Load matching skill first. Auto (%d): %s. User-invoked (%d): explicit only.`,
			len(autoNames), autoLabel, userCount)
	case userCount > 0:
		desc = fmt.Sprintf(`Load skill SKILL.md (%d user-invoked): explicit only.`, userCount)
	case hasRouter:
		desc = fmt.Sprintf(`Call read_skill("skill-router") first for complex tasks. (%d skills available)`, len(names))
	default:
		desc = fmt.Sprintf("%s (%d skills available)", desc, len(names))
	}
	if len(names) > 128 {
		return base, desc
	}
	schema := maps.Clone(base)
	if schema == nil {
		schema = map[string]any{"type": "object"}
	}
	var props map[string]any
	if existing, ok := schema["properties"].(map[string]any); ok {
		props = maps.Clone(existing)
	} else {
		props = make(map[string]any)
	}
	nameProp := map[string]any{
		"type": "string",
		"enum": names,
	}
	props["name"] = nameProp
	schema["properties"] = props
	return schema, desc
}

func withWorkspaceSchema(base map[string]any, desc string, required bool) map[string]any {
	schema := maps.Clone(base)
	if schema == nil {
		schema = map[string]any{"type": "object"}
	}
	var props map[string]any
	if existing, ok := schema["properties"].(map[string]any); ok {
		props = maps.Clone(existing)
	} else {
		props = make(map[string]any)
	}
	props["workspace"] = map[string]any{
		"type":        "string",
		"description": desc,
	}
	schema["properties"] = props

	if required {
		var req []string
		switch v := schema["required"].(type) {
		case []string:
			req = slices.Clone(v)
		case []any:
			for _, item := range v {
				if s, ok := item.(string); ok {
					req = append(req, s)
				}
			}
		}
		if !slices.Contains(req, "workspace") {
			req = append(req, "workspace")
		}
		schema["required"] = req
	}
	return schema
}

func withCwdSchema(base map[string]any) map[string]any {
	schema := maps.Clone(base)
	if schema == nil {
		schema = map[string]any{"type": "object"}
	}
	var props map[string]any
	if existing, ok := schema["properties"].(map[string]any); ok {
		props = maps.Clone(existing)
	} else {
		props = make(map[string]any)
	}
	props["cwd"] = map[string]any{
		"type":        "string",
		"description": "Project directory path",
	}
	schema["properties"] = props
	return schema
}

func (r *Registry) workspaceOf(ctx context.Context) (config.Workspace, error) {
	if ws, ok := WorkspaceFromContext(ctx); ok {
		return ws, nil
	}
	return r.cfg.ResolveWorkspace("")
}

func extractWorkspaceAndCwdArgs(raw json.RawMessage) (string, string) {
	if len(raw) == 0 {
		return "", ""
	}
	var holder struct {
		Workspace string `json:"workspace"`
		Cwd       string `json:"cwd"`
	}
	if err := json.Unmarshal(raw, &holder); err != nil {
		return "", ""
	}
	return strings.TrimSpace(holder.Workspace), strings.TrimSpace(holder.Cwd)
}

func (r *Registry) resolveCallWorkspace(reqWS, reqCwd string) (config.Workspace, error) {
	if r.allowAnyCwd {
		dir := reqCwd
		if dir == "" && reqWS != "" && (filepath.IsAbs(reqWS) || strings.HasPrefix(reqWS, "~") || strings.ContainsAny(reqWS, `/\`) || reqWS == ".") {
			dir = reqWS
		}
		if dir != "" {
			if dir == "~" || strings.HasPrefix(dir, "~/") {
				if home, err := os.UserHomeDir(); err == nil {
					if dir == "~" {
						dir = home
					} else {
						dir = filepath.Join(home, dir[2:])
					}
				}
			}
			abs, err := filepath.Abs(dir)
			if err != nil {
				return config.Workspace{}, fmt.Errorf("invalid cwd %q: %w", dir, err)
			}
			info, err := os.Stat(abs)
			if err != nil || !info.IsDir() {
				return config.Workspace{}, fmt.Errorf("cwd directory not found: %s", abs)
			}
			return config.Workspace{Name: filepath.Base(abs), Path: abs}, nil
		}
	}
	return r.cfg.ResolveWorkspace(reqWS)
}

func (r *Registry) Count() int {
	return len(r.tools)
}

func (r *Registry) Names() []string {
	out := make([]string, len(r.tools))
	for i, t := range r.tools {
		out[i] = t.Name
	}
	return out
}

func (r *Registry) Call(ctx context.Context, name string, rawArgs json.RawMessage) (string, error) {
	if len(rawArgs) == 0 {
		rawArgs = json.RawMessage(`{}`)
	}
	reqBytes := len(rawArgs)
	reqWS, reqCwd := extractWorkspaceAndCwdArgs(rawArgs)

	tool, ok := r.byKey[name]
	if !ok {
		err := fmt.Errorf("unknown tool: %s", name)
		r.record(name, reqWS, false, 0, 0, reqBytes, 0, false, truncateRunes(err.Error(), 160))
		return "", err
	}
	if !r.toolAllowed(name) {
		err := fmt.Errorf("tool %s is disabled by active tool profile", name)
		r.record(name, reqWS, false, 0, 0, reqBytes, 0, false, truncateRunes(err.Error(), 160))
		return "", err
	}
	snap := r.cfg.Snapshot()
	if name == "set_project" && !snap.SkipJail {
		err := errors.New("set_project is disabled while folder jail is on; switch projects in the mcp-gate dashboard")
		r.record(name, reqWS, false, 0, 0, reqBytes, 0, false, truncateRunes(err.Error(), 160))
		return "", err
	}
	if tool.Write && snap.ReadOnly {
		err := errors.New("server is in read-only mode")
		r.record(name, reqWS, false, 0, 0, reqBytes, 0, false, truncateRunes(err.Error(), 160))
		return "", err
	}
	if tool.Shell && !snap.ShellEnabled {
		err := errors.New("shell is disabled (default). Ask the user to turn on Enable Shell in the mcp-gate dashboard")
		r.record(name, reqWS, false, 0, 0, reqBytes, 0, false, truncateRunes(err.Error(), 160))
		return "", err
	}
	if tool.Available != nil && !tool.Available() {
		err := fmt.Errorf("tool %s is currently unavailable (required external binary not found on PATH)", name)
		r.record(name, reqWS, false, 0, 0, reqBytes, 0, false, truncateRunes(err.Error(), 160))
		return "", err
	}

	wsName := ""
	if !tool.NoWorkspace {
		ws, err := r.resolveCallWorkspace(reqWS, reqCwd)
		if err != nil {
			r.record(name, reqWS, false, 0, 0, reqBytes, 0, false, truncateRunes(err.Error(), 160))
			return "", err
		}
		wsName = ws.Name
		ctx = WithWorkspace(ctx, ws)
	}

	metrics := &callMetrics{}
	ctx = context.WithValue(ctx, callMetricsCtxKey{}, metrics)

	t0 := time.Now()
	res, err := tool.Run(ctx, rawArgs)
	elapsed := time.Since(t0)
	ms := elapsed.Milliseconds()
	us := elapsed.Microseconds()
	detail := ""
	if err != nil {
		detail = truncateRunes(err.Error(), 160)
	} else {
		detail = truncateRunes(summarizeCallArgs(name, rawArgs), 120)
	}
	r.record(name, wsName, err == nil, ms, us, reqBytes, len(res), metrics.isTruncated(), detail)
	return res, err
}

func summarizeCallArgs(name string, raw json.RawMessage) string {
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil || len(m) == 0 {
		return ""
	}
	str := func(k string) string {
		if v, ok := m[k].(string); ok {
			return v
		}
		return ""
	}
	switch name {
	case "read_file", "list_directory", "get_file_info", "delete_file", "set_project":
		return str("path")
	case "move_file":
		return str("from") + " -> " + str("to")
	case "quick_outline":
		if arr, ok := m["paths"].([]any); ok {
			return fmt.Sprintf("%d file(s)", len(arr))
		}
	case "apply_edits":
		prefix := ""
		if dry, ok := m["dryRun"].(bool); ok && dry {
			prefix = "dryRun "
		}
		if arr, ok := m["edits"].([]any); ok {
			return fmt.Sprintf("%s%d file(s)", prefix, len(arr))
		}
	case "ast_edit":
		prefix := ""
		if dry, ok := m["dryRun"].(bool); ok && dry {
			prefix = "dryRun "
		}
		if lang := str("language"); lang != "" {
			prefix += lang + " "
		}
		if p := str("path"); p != "" {
			return prefix + p
		}
		return strings.TrimSpace(prefix + truncateRunes(str("pattern"), 50))
	case "read_slices":
		n := 0
		if arr, ok := m["slices"].([]any); ok {
			n += len(arr)
		}
		if arr, ok := m["lineRanges"].([]any); ok {
			n += len(arr)
		}
		if arr, ok := m["outlines"].([]any); ok {
			n += len(arr)
		}
		return fmt.Sprintf("%d item(s)", n)
	case "batch_search":
		if arr, ok := m["queries"].([]any); ok {
			return fmt.Sprintf("%d query(s)", len(arr))
		}
	case "execute_command":
		return truncateRunes(str("command"), 60)
	case "manage_job":
		act := str("action")
		if id := str("id"); id != "" {
			return act + " " + id
		}
		if cmd := str("command"); cmd != "" {
			return act + " " + truncateRunes(cmd, 50)
		}
		return act
	case "run_checks":
		if arr, ok := m["commands"].([]any); ok {
			return fmt.Sprintf("%d check(s)", len(arr))
		}
	case "fetch_url":
		return truncateRunes(str("url"), 60)
	case "git_diff":
		return str("path")
	case "list_skills":
		return truncateRunes(str("query"), 40)
	case "read_skill":
		if f := str("file"); f != "" {
			return str("name") + "/" + f
		}
		return str("name")
	}
	return ""
}

func (r *Registry) record(tool, workspace string, ok bool, ms, us int64, reqBytes, respBytes int, truncated bool, detail string) {
	rec := CallRecord{
		TS:            time.Now().UTC().Format(time.RFC3339),
		Tool:          tool,
		Workspace:     workspace,
		OK:            ok,
		MS:            ms,
		US:            us,
		RequestBytes:  reqBytes,
		ResponseBytes: respBytes,
		Truncated:     truncated,
		Detail:        detail,
	}

	r.mu.Lock()
	r.totalCalls++
	if !ok {
		r.totalErrors++
	}
	r.totalRespBytes += int64(respBytes)
	if truncated {
		r.totalTruncated++
	}
	ts := r.byTool[tool]
	ts.Calls++
	if !ok {
		ts.Errors++
	}
	ts.TotalResponseBytes += int64(respBytes)
	if respBytes > ts.MaxResponseBytes {
		ts.MaxResponseBytes = respBytes
	}
	if truncated {
		ts.Truncated++
	}
	r.byTool[tool] = ts

	r.recentCalls = append([]CallRecord{rec}, r.recentCalls...)
	if len(r.recentCalls) > 100 {
		r.recentCalls = r.recentCalls[:100]
	}
	r.mu.Unlock()

	if tl := r.telemetry.Load(); tl != nil {
		tl.Enqueue(rec)
	}
}

func (r *Registry) Stats() StatsSnapshot {
	r.mu.Lock()
	cp := make([]CallRecord, len(r.recentCalls))
	copy(cp, r.recentCalls)
	byTool := make(map[string]ToolStats, len(r.byTool))
	for k, v := range r.byTool {
		byTool[k] = v
	}
	snap := StatsSnapshot{
		TotalCalls:         r.totalCalls,
		TotalErrors:        r.totalErrors,
		TotalResponseBytes: r.totalRespBytes,
		TotalTruncated:     r.totalTruncated,
		ByTool:             byTool,
		RecentCalls:        cp,
	}
	r.mu.Unlock()
	if tl := r.telemetry.Load(); tl != nil {
		snap.TelemetryDropped = tl.Dropped()
	}
	return snap
}

func decodeArgs[T any](raw json.RawMessage) (T, error) {
	var v T
	if len(raw) == 0 {
		return v, nil
	}
	if err := json.Unmarshal(raw, &v); err != nil {
		return v, fmt.Errorf("invalid arguments: %w", err)
	}
	return v, nil
}

func truncateRunes(s string, max int) string {
	if len(s) <= max {
		return s
	}
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	return string(r[:max]) + "…"
}

func truncateBytes(s string, max int) string {
	if max <= 0 || len(s) <= max {
		return s
	}
	cut := max
	for cut > 0 && (s[cut]&0xC0) == 0x80 {
		cut--
	}
	return s[:cut] + "\n... [truncated]"
}

func truncateBytesCtx(ctx context.Context, s string, max int) string {
	if max <= 0 || len(s) <= max {
		return s
	}
	markTruncated(ctx)
	return truncateBytes(s, max)
}

func (r *Registry) StopAllJobs() {
	r.jobsMu.Lock()
	list := make([]*Job, 0, len(r.jobs))
	for _, j := range r.jobs {
		list = append(list, j)
	}
	r.jobsMu.Unlock()
	for _, j := range list {
		j.Stop()
	}
}

func (r *Registry) StopAllLSP() {
	if r.lsp != nil {
		r.lsp.CloseAll()
	}
}

func (r *Registry) LSPActiveStatus() []LSPServerStatus {
	if r.lsp == nil {
		return nil
	}
	return r.lsp.ActiveStatus()
}

func (r *Registry) LSPAvailableServers() map[string]string {
	if r.lsp == nil {
		return nil
	}
	return r.lsp.AvailableServers()
}

func (r *Registry) miscTools() []ToolDef {
	return []ToolDef{
		{
			Name:        "list_workspaces",
			Description: "List registered workspaces (name and path).",
			InputSchema: map[string]any{"type": "object", "properties": map[string]any{}},
			ReadOnly:    true,
			NoWorkspace: true,
			Run: func(ctx context.Context, _ json.RawMessage) (string, error) {
				list := r.cfg.ListWorkspaces()
				out, _ := json.MarshalIndent(map[string]any{
					"count":      len(list),
					"required":   len(list) > 1,
					"workspaces": list,
				}, "", "  ")
				return string(out), nil
			},
		},
		{
			Name:        "set_project",
			Description: "Switch project folder (requires folder jail disabled).",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"path": map[string]any{"type": "string"},
				},
				"required": []string{"path"},
			},
			Write:       false,
			Destructive: true,
			NoWorkspace: true,
			Run: func(ctx context.Context, raw json.RawMessage) (string, error) {
				a, err := decodeArgs[struct {
					Path string `json:"path"`
				}](raw)
				if err != nil {
					return "", err
				}
				p, err := r.cfg.SetProject(a.Path)
				if err != nil {
					return "", err
				}
				return "Project folder: " + p, nil
			},
		},
	}
}
