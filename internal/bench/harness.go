package bench

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strings"

	"mcp-gate/internal/config"
	"mcp-gate/internal/security"
	"mcp-gate/internal/server"
	"mcp-gate/internal/tools"
	"mcp-gate/internal/tunnel"
)

type ToolSchemaSize struct {
	Name  string `json:"name"`
	Bytes int    `json:"bytes"`
}

type ProtocolMetrics struct {
	ToolsCount          int              `json:"toolsCount"`
	ToolsListBytes      int              `json:"toolsListBytes"`
	SampleCallWireBytes int              `json:"sampleCallWireBytes"`
	SampleCallBodyBytes int              `json:"sampleCallBodyBytes"`
	PerToolSchemaBytes  []ToolSchemaSize `json:"perToolSchemaBytes"`
}

type ScenarioResult struct {
	ID             string  `json:"id"`
	Description    string  `json:"description"`
	ToolCalls      int     `json:"toolCalls"`
	LogicalOps     int     `json:"logicalOps"`
	CallsPer10Ops  float64 `json:"callsPer10Ops"`
	TotalReqBytes  int64   `json:"totalReqBytes"`
	TotalRespBytes int64   `json:"totalRespBytes"`
	TruncationRate float64 `json:"truncationRate"`
	ErrorRate      float64 `json:"errorRate"`
	P50US          int64   `json:"p50Us"`
	P95US          int64   `json:"p95Us"`
}

type BaselineReport struct {
	SchemaVersion int              `json:"schemaVersion"`
	GoVersion     string           `json:"goVersion"`
	GOOS          string           `json:"goos"`
	GOARCH        string           `json:"goarch"`
	Iterations    int              `json:"iterations"`
	Scenarios     []ScenarioResult `json:"scenarios"`
	Protocol      ProtocolMetrics  `json:"protocol"`
}

type toolStep struct {
	name string
	args string
}

func buildFixture(dir string) error {
	pkgDir := filepath.Join(dir, "pkg")
	dataDir := filepath.Join(dir, "data")
	if err := os.MkdirAll(pkgDir, 0o755); err != nil {
		return err
	}
	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module benchfixture\n\ngo 1.24\n"), 0o644); err != nil {
		return err
	}

	files := []struct {
		name  string
		token string
	}{
		{"alpha.go", "AlphaHandler"},
		{"beta.go", "BetaHandler"},
		{"gamma.go", "GammaHandler"},
		{"delta.go", "DeltaHandler"},
	}
	for _, f := range files {
		var b strings.Builder
		fmt.Fprintf(&b, "package pkg\n\n// %s processes benchmark requests.\n", f.token)
		fmt.Fprintf(&b, "const %sVersion = \"v1\"\n\n", f.token)
		fmt.Fprintf(&b, "func %s(input string) string {\n\treturn %sVersion + \":\" + input\n}\n\n", f.token, f.token)
		for i := 1; i <= 18; i++ {
			fmt.Fprintf(&b, "func %sHelper%02d(x int) int {\n\t// padding line for realistic file size\n\treturn x + %d\n}\n\n", f.token, i, i)
		}
		if err := os.WriteFile(filepath.Join(pkgDir, f.name), []byte(b.String()), 0o644); err != nil {
			return err
		}
	}

	testSrc := "package pkg\n\nimport \"testing\"\n\nfunc TestAlpha(t *testing.T) {\n\tif got := AlphaHandler(\"ok\"); got != \"v1:ok\" {\n\t\tt.Fatalf(\"got %q\", got)\n\t}\n}\n"
	if err := os.WriteFile(filepath.Join(pkgDir, "alpha_test.go"), []byte(testSrc), 0o644); err != nil {
		return err
	}

	var large strings.Builder
	for i := 1; i <= 1200; i++ {
		fmt.Fprintf(&large, "2026-12-28T00:00:00Z INFO event=%04d AlphaHandler BetaHandler payload=0123456789abcdef0123456789abcdef\n", i)
	}
	if err := os.WriteFile(filepath.Join(dataDir, "large.log"), []byte(large.String()), 0o644); err != nil {
		return err
	}
	return nil
}

func newBenchEnv(dir string, shellEnabled bool) (*config.State, *tools.Registry, error) {
	cfg, err := config.NewState(filepath.Join(dir, ".mcp-gate-cfg"))
	if err != nil {
		return nil, nil, err
	}
	cfg.Port = 9494
	if _, err := cfg.SetProject(dir); err != nil {
		return nil, nil, err
	}
	if _, err := cfg.LoadOrCreateToken("0123456789abcdef0123456789abcdef", false); err != nil {
		return nil, nil, err
	}
	ro := false
	sh := shellEnabled
	cfg.UpdateSettings(&ro, &sh, nil, nil, []string{"go"})
	return cfg, tools.NewRegistry(cfg), nil
}

func runScenario(baseDir, id, desc string, logicalOps, iterations int, shellEnabled bool, steps []toolStep) (ScenarioResult, error) {
	ctx := context.Background()
	var durations []int64
	var totalCalls, totalErrors, totalTrunc int
	var totalReq, totalResp int64

	for iter := 0; iter < iterations; iter++ {
		iterDir := filepath.Join(baseDir, fmt.Sprintf("%s_iter_%d", id, iter))
		if err := buildFixture(iterDir); err != nil {
			return ScenarioResult{}, err
		}
		_, reg, err := newBenchEnv(iterDir, shellEnabled)
		if err != nil {
			return ScenarioResult{}, err
		}
		for _, st := range steps {
			_, _ = reg.Call(ctx, st.name, json.RawMessage(st.args))
		}
		snap := reg.Stats()
		totalCalls += int(snap.TotalCalls)
		totalErrors += int(snap.TotalErrors)
		totalTrunc += int(snap.TotalTruncated)
		totalResp += snap.TotalResponseBytes
		for _, rec := range snap.RecentCalls {
			durations = append(durations, rec.US)
			totalReq += int64(rec.RequestBytes)
		}
	}

	avgCalls := totalCalls / iterations
	callsPer10 := 0.0
	if logicalOps > 0 {
		callsPer10 = round2(float64(avgCalls) * 10.0 / float64(logicalOps))
	}
	truncRate := 0.0
	errRate := 0.0
	if totalCalls > 0 {
		truncRate = round4(float64(totalTrunc) / float64(totalCalls))
		errRate = round4(float64(totalErrors) / float64(totalCalls))
	}

	return ScenarioResult{
		ID:             id,
		Description:    desc,
		ToolCalls:      avgCalls,
		LogicalOps:     logicalOps,
		CallsPer10Ops:  callsPer10,
		TotalReqBytes:  totalReq / int64(iterations),
		TotalRespBytes: totalResp / int64(iterations),
		TruncationRate: truncRate,
		ErrorRate:      errRate,
		P50US:          percentile(durations, 50),
		P95US:          percentile(durations, 95),
	}, nil
}

func measureProtocol(baseDir string) (ProtocolMetrics, error) {
	dir := filepath.Join(baseDir, "S5_protocol")
	if err := buildFixture(dir); err != nil {
		return ProtocolMetrics{}, err
	}
	cfg, reg, err := newBenchEnv(dir, true)
	if err != nil {
		return ProtocolMetrics{}, err
	}
	srv := server.New(cfg, reg, security.NewOAuthStore(""), tunnel.NewManager(cfg))
	h := srv.Handler()

	// Measure tools/list JSON-RPC wire payload.
	listReq := httptest.NewRequest(http.MethodPost, "/mcp/"+cfg.GetToken(), strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`))
	listReq.Host = "127.0.0.1:9494"
	listRec := httptest.NewRecorder()
	h.ServeHTTP(listRec, listReq)
	if listRec.Code != http.StatusOK {
		return ProtocolMetrics{}, fmt.Errorf("tools/list returned %d", listRec.Code)
	}
	listWire := listRec.Body.Bytes()

	var listResp struct {
		Result struct {
			Tools []json.RawMessage `json:"tools"`
		} `json:"result"`
	}
	if err := json.Unmarshal(listWire, &listResp); err != nil {
		return ProtocolMetrics{}, err
	}
	perTool := make([]ToolSchemaSize, 0, len(listResp.Result.Tools))
	for _, raw := range listResp.Result.Tools {
		var meta struct {
			Name string `json:"name"`
		}
		_ = json.Unmarshal(raw, &meta)
		perTool = append(perTool, ToolSchemaSize{Name: meta.Name, Bytes: len(raw)})
	}
	sort.Slice(perTool, func(i, j int) bool {
		if perTool[i].Bytes != perTool[j].Bytes {
			return perTool[i].Bytes > perTool[j].Bytes
		}
		return perTool[i].Name < perTool[j].Name
	})

	// Measure tools/call JSON-RPC wire payload vs raw body bytes.
	callReq := httptest.NewRequest(http.MethodPost, "/mcp/"+cfg.GetToken(), strings.NewReader(`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"read_file","arguments":{"path":"pkg/alpha.go","startLine":1,"endLine":20}}}`))
	callReq.Host = "127.0.0.1:9494"
	callRec := httptest.NewRecorder()
	h.ServeHTTP(callRec, callReq)
	if callRec.Code != http.StatusOK {
		return ProtocolMetrics{}, fmt.Errorf("tools/call returned %d", callRec.Code)
	}
	stats := reg.Stats()
	bodyBytes := 0
	if len(stats.RecentCalls) > 0 {
		bodyBytes = stats.RecentCalls[0].ResponseBytes
	}

	return ProtocolMetrics{
		ToolsCount:          len(perTool),
		ToolsListBytes:      len(listWire),
		SampleCallWireBytes: callRec.Body.Len(),
		SampleCallBodyBytes: bodyBytes,
		PerToolSchemaBytes:  perTool,
	}, nil
}

// RunBaseline executes all deterministic MCP Gate benchmark scenarios and returns a structured report.
func RunBaseline(baseDir string, iterations int) (BaselineReport, error) {
	if iterations <= 0 {
		iterations = 3
	}

	defs := []struct {
		id         string
		desc       string
		logicalOps int
		shell      bool
		steps      []toolStep
	}{
		{
			id:         "S1_explore_naive",
			desc:       "Multi-file exploration via list_directory + 4x serial batch_search + 4x read_file",
			logicalOps: 9,
			steps: []toolStep{
				{"list_directory", `{"path":"pkg"}`},
				{"batch_search", `{"queries":[{"type":"text","pattern":"AlphaHandler","path":"pkg"}]}`},
				{"batch_search", `{"queries":[{"type":"text","pattern":"BetaHandler","path":"pkg"}]}`},
				{"batch_search", `{"queries":[{"type":"text","pattern":"GammaHandler","path":"pkg"}]}`},
				{"batch_search", `{"queries":[{"type":"text","pattern":"DeltaHandler","path":"pkg"}]}`},
				{"read_file", `{"path":"pkg/alpha.go"}`},
				{"read_file", `{"path":"pkg/beta.go"}`},
				{"read_file", `{"path":"pkg/gamma.go"}`},
				{"read_file", `{"path":"pkg/delta.go"}`},
			},
		},
		{
			id:         "S1_explore_batched",
			desc:       "Multi-file exploration via batch_search + quick_outline + read_slices",
			logicalOps: 9,
			steps: []toolStep{
				{"batch_search", `{"queries":[{"type":"text","pattern":"AlphaHandler","path":"pkg"},{"type":"text","pattern":"BetaHandler","path":"pkg"},{"type":"text","pattern":"GammaHandler","path":"pkg"},{"type":"text","pattern":"DeltaHandler","path":"pkg"}]}`},
				{"quick_outline", `{"paths":["pkg/alpha.go","pkg/beta.go","pkg/gamma.go","pkg/delta.go"]}`},
				{"read_slices", `{"lineRanges":["pkg/alpha.go:1-12","pkg/beta.go:1-12","pkg/gamma.go:1-12","pkg/delta.go:1-12"]}`},
			},
		},
		{
			id:         "S1_explore_symbol",
			desc:       "Multi-file exploration via quick_outline (skeleton) + read_slices (path::Symbol)",
			logicalOps: 9,
			steps: []toolStep{
				{"quick_outline", `{"paths":["pkg/alpha.go","pkg/beta.go","pkg/gamma.go","pkg/delta.go"],"mode":"skeleton"}`},
				{"read_slices", `{"lineRanges":["pkg/alpha.go::AlphaHandler","pkg/beta.go::BetaHandler","pkg/gamma.go::GammaHandler","pkg/delta.go::DeltaHandler"]}`},
			},
		},
		{
			id:         "S2_refactor_naive",
			desc:       "Cross-file 6-hunk refactor via 6x serial single-hunk apply_edits",
			logicalOps: 6,
			steps: []toolStep{
				{"apply_edits", `{"edits":[{"path":"pkg/alpha.go","hunks":[{"target":"AlphaHandlerVersion = \"v1\"","replacement":"AlphaHandlerVersion = \"v2\""}]}]}`},
				{"apply_edits", `{"edits":[{"path":"pkg/alpha.go","hunks":[{"target":"return x + 1\n","replacement":"return x + 100\n"}]}]}`},
				{"apply_edits", `{"edits":[{"path":"pkg/beta.go","hunks":[{"target":"BetaHandlerVersion = \"v1\"","replacement":"BetaHandlerVersion = \"v2\""}]}]}`},
				{"apply_edits", `{"edits":[{"path":"pkg/beta.go","hunks":[{"target":"return x + 1\n","replacement":"return x + 100\n"}]}]}`},
				{"apply_edits", `{"edits":[{"path":"pkg/gamma.go","hunks":[{"target":"GammaHandlerVersion = \"v1\"","replacement":"GammaHandlerVersion = \"v2\""}]}]}`},
				{"apply_edits", `{"edits":[{"path":"pkg/gamma.go","hunks":[{"target":"return x + 1\n","replacement":"return x + 100\n"}]}]}`},
			},
		},
		{
			id:         "S2_refactor_batched",
			desc:       "Cross-file 6-hunk refactor via 1x apply_edits with diff",
			logicalOps: 6,
			steps: []toolStep{
				{"apply_edits", `{"diff":true,"edits":[` +
					`{"path":"pkg/alpha.go","hunks":[{"target":"AlphaHandlerVersion = \"v1\"","replacement":"AlphaHandlerVersion = \"v2\""},{"target":"return x + 1\n","replacement":"return x + 100\n"}]},` +
					`{"path":"pkg/beta.go","hunks":[{"target":"BetaHandlerVersion = \"v1\"","replacement":"BetaHandlerVersion = \"v2\""},{"target":"return x + 1\n","replacement":"return x + 100\n"}]},` +
					`{"path":"pkg/gamma.go","hunks":[{"target":"GammaHandlerVersion = \"v1\"","replacement":"GammaHandlerVersion = \"v2\""},{"target":"return x + 1\n","replacement":"return x + 100\n"}]}` +
					`]}`},
			},
		},
		{
			id:         "S2_edit_mismatch",
			desc:       "Edit failure and retry baseline (1 failed apply_edits + 1 successful retry)",
			logicalOps: 1,
			steps: []toolStep{
				{"apply_edits", `{"edits":[{"path":"pkg/alpha.go","hunks":[{"target":"NON_EXISTENT_TARGET","replacement":"x"}]}]}`},
				{"apply_edits", `{"edits":[{"path":"pkg/alpha.go","hunks":[{"target":"AlphaHandlerVersion = \"v1\"","replacement":"AlphaHandlerVersion = \"v2\""}]}]}`},
			},
		},
		{
			id:         "S3_large_payload",
			desc:       "Large-file truncation stress across read_file, read_slices, batch_search",
			logicalOps: 3,
			steps: []toolStep{
				{"read_file", `{"path":"data/large.log"}`},
				{"read_slices", `{"lineRanges":["data/large.log:1-400"]}`},
				{"batch_search", `{"queries":[{"type":"text","pattern":"AlphaHandler","path":"data/large.log"}]}`},
			},
		},
		{
			id:         "S4_checks_compact",
			desc:       "Parallel run_checks in compact mode (2 portable Go commands)",
			logicalOps: 2,
			shell:      true,
			steps: []toolStep{
				{"run_checks", `{"outputMode":"compact","commands":[{"name":"go-version","command":"go version"},{"name":"go-test","command":"go test -v ./pkg/..."}]}`},
			},
		},
		{
			id:         "S4_checks_full",
			desc:       "Parallel run_checks in full mode (2 portable Go commands)",
			logicalOps: 2,
			shell:      true,
			steps: []toolStep{
				{"run_checks", `{"outputMode":"full","commands":[{"name":"go-version","command":"go version"},{"name":"go-test","command":"go test -v ./pkg/..."}]}`},
			},
		},
	}

	results := make([]ScenarioResult, 0, len(defs))
	for _, d := range defs {
		res, err := runScenario(baseDir, d.id, d.desc, d.logicalOps, iterations, d.shell, d.steps)
		if err != nil {
			return BaselineReport{}, err
		}
		results = append(results, res)
	}

	proto, err := measureProtocol(baseDir)
	if err != nil {
		return BaselineReport{}, err
	}

	return BaselineReport{
		SchemaVersion: 1,
		GoVersion:     runtime.Version(),
		GOOS:          runtime.GOOS,
		GOARCH:        runtime.GOARCH,
		Iterations:    iterations,
		Scenarios:     results,
		Protocol:      proto,
	}, nil
}

// FormatMarkdown renders a BaselineReport as a human-readable Markdown summary.
func FormatMarkdown(r BaselineReport) string {
	var b strings.Builder
	b.WriteString("# MCP Gate Benchmark Baseline\n\n")
	fmt.Fprintf(&b, "- **Go**: `%s` (`%s/%s`)\n", r.GoVersion, r.GOOS, r.GOARCH)
	fmt.Fprintf(&b, "- **Iterations per scenario**: `%d`\n\n", r.Iterations)

	b.WriteString("## Scenario Results\n\n")
	b.WriteString("| Scenario | Calls | Logical Ops | Calls / 10 Ops | Req Bytes | Resp Bytes | Trunc Rate | Err Rate | P50 (µs) | P95 (µs) |\n")
	b.WriteString("| :--- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |\n")
	for _, s := range r.Scenarios {
		fmt.Fprintf(&b, "| `%s` | %d | %d | %.2f | %d | %d | %.1f%% | %.1f%% | %d | %d |\n",
			s.ID, s.ToolCalls, s.LogicalOps, s.CallsPer10Ops,
			s.TotalReqBytes, s.TotalRespBytes,
			s.TruncationRate*100, s.ErrorRate*100,
			s.P50US, s.P95US)
	}

	b.WriteString("\n## S5 Protocol & Schema Overhead\n\n")
	fmt.Fprintf(&b, "- **Tools exposed in `tools/list`**: `%d`\n", r.Protocol.ToolsCount)
	fmt.Fprintf(&b, "- **Total `tools/list` wire bytes**: `%d B` (`%.2f KB`)\n", r.Protocol.ToolsListBytes, float64(r.Protocol.ToolsListBytes)/1024.0)
	fmt.Fprintf(&b, "- **Sample `tools/call` framing**: `%d B` wire vs `%d B` raw body (`+%d B` envelope)\n\n",
		r.Protocol.SampleCallWireBytes, r.Protocol.SampleCallBodyBytes, r.Protocol.SampleCallWireBytes-r.Protocol.SampleCallBodyBytes)

	b.WriteString("### Top 10 Largest Tool Schemas\n\n")
	b.WriteString("| Tool | Schema Bytes |\n")
	b.WriteString("| :--- | ---: |\n")
	limit := min(10, len(r.Protocol.PerToolSchemaBytes))
	for _, ts := range r.Protocol.PerToolSchemaBytes[:limit] {
		fmt.Fprintf(&b, "| `%s` | %d |\n", ts.Name, ts.Bytes)
	}
	return b.String()
}

func percentile(vals []int64, p int) int64 {
	if len(vals) == 0 {
		return 0
	}
	cp := slices.Clone(vals)
	slices.Sort(cp)
	idx := int(math.Ceil(float64(p)/100.0*float64(len(cp)))) - 1
	if idx < 0 {
		idx = 0
	}
	if idx >= len(cp) {
		idx = len(cp) - 1
	}
	return cp[idx]
}

func round2(v float64) float64 {
	return math.Round(v*100) / 100
}

func round4(v float64) float64 {
	return math.Round(v*10000) / 10000
}
