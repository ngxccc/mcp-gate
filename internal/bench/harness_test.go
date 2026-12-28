package bench

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestBaselineScenariosDeterministic(t *testing.T) {
	report, err := RunBaseline(t.TempDir(), 3)
	if err != nil {
		t.Fatalf("RunBaseline failed: %v", err)
	}
	if report.SchemaVersion != 1 {
		t.Fatalf("SchemaVersion = %d, want 1", report.SchemaVersion)
	}
	if report.Iterations != 3 {
		t.Fatalf("Iterations = %d, want 3", report.Iterations)
	}
	if report.Protocol.ToolsCount < 18 || report.Protocol.ToolsListBytes <= 0 || len(report.Protocol.PerToolSchemaBytes) != report.Protocol.ToolsCount {
		t.Fatalf("unexpected protocol metrics: count=%d bytes=%d perTool=%d",
			report.Protocol.ToolsCount, report.Protocol.ToolsListBytes, len(report.Protocol.PerToolSchemaBytes))
	}
	if report.Protocol.ToolsListBytes > 12000 {
		t.Fatalf("expected compact tools/list <= 12000 B, got %d B", report.Protocol.ToolsListBytes)
	}

	byID := make(map[string]ScenarioResult, len(report.Scenarios))
	for _, s := range report.Scenarios {
		byID[s.ID] = s
	}

	required := []string{
		"S1_explore_naive",
		"S1_explore_batched",
		"S1_explore_symbol",
		"S2_refactor_naive",
		"S2_refactor_batched",
		"S2_edit_mismatch",
		"S3_large_payload",
		"S4_checks_compact",
		"S4_checks_full",
	}
	for _, id := range required {
		s, ok := byID[id]
		if !ok {
			t.Fatalf("missing scenario %q", id)
		}
		if s.ToolCalls <= 0 || s.LogicalOps <= 0 {
			t.Fatalf("scenario %s has invalid counts: calls=%d ops=%d", id, s.ToolCalls, s.LogicalOps)
		}
		if s.P95US < s.P50US {
			t.Fatalf("scenario %s has p95 (%d) < p50 (%d)", id, s.P95US, s.P50US)
		}
	}

	// Batched exploration must use fewer tool calls and fewer response bytes than naive.
	if byID["S1_explore_batched"].ToolCalls >= byID["S1_explore_naive"].ToolCalls {
		t.Fatalf("expected batched S1 calls (%d) < naive (%d)", byID["S1_explore_batched"].ToolCalls, byID["S1_explore_naive"].ToolCalls)
	}
	if byID["S1_explore_batched"].TotalRespBytes >= byID["S1_explore_naive"].TotalRespBytes {
		t.Fatalf("expected batched S1 bytes (%d) < naive (%d)", byID["S1_explore_batched"].TotalRespBytes, byID["S1_explore_naive"].TotalRespBytes)
	}
	// Symbol-first exploration (skeleton + path::Symbol) must beat batched exploration on both calls and bytes.
	if byID["S1_explore_symbol"].ToolCalls >= byID["S1_explore_batched"].ToolCalls {
		t.Fatalf("expected symbol S1 calls (%d) < batched (%d)", byID["S1_explore_symbol"].ToolCalls, byID["S1_explore_batched"].ToolCalls)
	}
	if byID["S1_explore_symbol"].TotalRespBytes >= byID["S1_explore_batched"].TotalRespBytes {
		t.Fatalf("expected symbol S1 bytes (%d) < batched (%d)", byID["S1_explore_symbol"].TotalRespBytes, byID["S1_explore_batched"].TotalRespBytes)
	}

	// Batched refactor must use fewer tool calls than naive serial edits and both must succeed cleanly.
	if byID["S2_refactor_naive"].ErrorRate != 0 || byID["S2_refactor_batched"].ErrorRate != 0 {
		t.Fatalf("expected 0%% error rate for S2 refactor scenarios, got naive=%v batched=%v",
			byID["S2_refactor_naive"].ErrorRate, byID["S2_refactor_batched"].ErrorRate)
	}
	if byID["S2_refactor_batched"].ToolCalls >= byID["S2_refactor_naive"].ToolCalls {
		t.Fatalf("expected batched S2 calls (%d) < naive (%d)", byID["S2_refactor_batched"].ToolCalls, byID["S2_refactor_naive"].ToolCalls)
	}

	// Deliberate edit mismatch must record non-zero error rate.
	if byID["S2_edit_mismatch"].ErrorRate <= 0 {
		t.Fatalf("expected S2_edit_mismatch error rate > 0, got %v", byID["S2_edit_mismatch"].ErrorRate)
	}

	// Large payload stress must trigger truncations and stay bounded under ~9 KB/call.
	if byID["S3_large_payload"].TruncationRate <= 0 {
		t.Fatalf("expected S3_large_payload truncation rate > 0, got %v", byID["S3_large_payload"].TruncationRate)
	}
	if byID["S3_large_payload"].TotalRespBytes > 27000 {
		t.Fatalf("expected S3_large_payload bytes <= 27000, got %d", byID["S3_large_payload"].TotalRespBytes)
	}

	// Compact checks must return fewer bytes than full checks.
	if byID["S4_checks_compact"].TotalRespBytes >= byID["S4_checks_full"].TotalRespBytes {
		t.Fatalf("expected compact S4 bytes (%d) < full (%d)", byID["S4_checks_compact"].TotalRespBytes, byID["S4_checks_full"].TotalRespBytes)
	}

	// Markdown & JSON output smoke check.
	md := FormatMarkdown(report)
	for _, want := range []string{"# MCP Gate Benchmark Baseline", "S1_explore_naive", "S5 Protocol", "tools/list"} {
		if !strings.Contains(md, want) {
			t.Fatalf("markdown report missing %q", want)
		}
	}
	rawJSON, err := json.MarshalIndent(report, "", "  ")
	if err != nil || len(rawJSON) == 0 {
		t.Fatalf("marshal report failed: %v", err)
	}
}

func TestGenerateBaselineReport(t *testing.T) {
	if os.Getenv("MCP_GATE_UPDATE_BASELINE") != "1" {
		t.Skip("set MCP_GATE_UPDATE_BASELINE=1 to regenerate docs/benchmarks/baseline.{json,md}")
	}
	report, err := RunBaseline(t.TempDir(), 5)
	if err != nil {
		t.Fatalf("RunBaseline failed: %v", err)
	}
	outDir := filepath.Join("..", "..", "docs", "benchmarks")
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", outDir, err)
	}
	rawJSON, err := json.MarshalIndent(report, "", "  ")
	if err != nil {
		t.Fatalf("marshal json: %v", err)
	}
	rawJSON = append(rawJSON, '\n')
	if err := os.WriteFile(filepath.Join(outDir, "baseline.json"), rawJSON, 0o644); err != nil {
		t.Fatalf("write baseline.json: %v", err)
	}
	if err := os.WriteFile(filepath.Join(outDir, "baseline.md"), []byte(FormatMarkdown(report)), 0o644); err != nil {
		t.Fatalf("write baseline.md: %v", err)
	}
}
