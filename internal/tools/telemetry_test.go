package tools

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRegistryTelemetryPayloadTruncationAndAggregates(t *testing.T) {
	reg, cfg, dir := newTestRegistry(t)
	ctx := context.Background()

	// 1. Small file literally containing "[truncated]" must NOT trigger false-positive truncation.
	smallPath := filepath.Join(dir, "literal.txt")
	smallContent := "line 1\n... [truncated]\nline 3\n"
	if err := os.WriteFile(smallPath, []byte(smallContent), 0o644); err != nil {
		t.Fatal(err)
	}
	smallArgs := json.RawMessage(`{"path":"literal.txt"}`)
	smallRes, err := reg.Call(ctx, "read_file", smallArgs)
	if err != nil {
		t.Fatalf("read_file literal.txt failed: %v", err)
	}

	// 2. Oversized file (> MaxSliceBytes) must record Truncated=true and exact byte counts.
	bigPath := filepath.Join(dir, "big.txt")
	bigContent := strings.Repeat("abcdefghij0123456789\n", 3000) // ~63 KB > 46080
	if err := os.WriteFile(bigPath, []byte(bigContent), 0o644); err != nil {
		t.Fatal(err)
	}
	bigArgs := json.RawMessage(`{"path":"big.txt"}`)
	bigRes, err := reg.Call(ctx, "read_file", bigArgs)
	if err != nil {
		t.Fatalf("read_file big.txt failed: %v", err)
	}

	// 3. read_slices with tight maxChars must record Truncated=true.
	sliceArgs := json.RawMessage(`{"lineRanges":["big.txt:1-500"],"maxChars":200}`)
	sliceRes, err := reg.Call(ctx, "read_slices", sliceArgs)
	if err != nil {
		t.Fatalf("read_slices failed: %v", err)
	}

	// 4. Early rejections must be recorded in Stats (unknown tool, read-only write, shell disabled).
	if _, err := reg.Call(ctx, "no_such_tool", json.RawMessage(`{}`)); err == nil {
		t.Fatal("expected error for unknown tool")
	}
	ro, sh := true, false
	cfg.UpdateSettings(&ro, &sh, nil, nil, nil)
	if _, err := reg.Call(ctx, "apply_edits", json.RawMessage(`{"edits":[{"path":"x.txt","create":"hi"}]}`)); err == nil {
		t.Fatal("expected error for apply_edits in read-only mode")
	}
	if _, err := reg.Call(ctx, "execute_command", json.RawMessage(`{"command":"echo hi"}`)); err == nil {
		t.Fatal("expected error for execute_command with shell disabled")
	}

	stats := reg.Stats()
	if stats.TotalCalls != 6 {
		t.Fatalf("TotalCalls = %d, want 6", stats.TotalCalls)
	}
	if stats.TotalErrors != 3 {
		t.Fatalf("TotalErrors = %d, want 3", stats.TotalErrors)
	}
	wantTotalResp := int64(len(smallRes) + len(bigRes) + len(sliceRes))
	if stats.TotalResponseBytes != wantTotalResp {
		t.Fatalf("TotalResponseBytes = %d, want %d", stats.TotalResponseBytes, wantTotalResp)
	}
	if stats.TotalTruncated != 2 {
		t.Fatalf("TotalTruncated = %d, want 2", stats.TotalTruncated)
	}

	// Check per-tool aggregates.
	rfStats, ok := stats.ByTool["read_file"]
	if !ok {
		t.Fatalf("missing ByTool[read_file]: %+v", stats.ByTool)
	}
	if rfStats.Calls != 2 || rfStats.Errors != 0 || rfStats.Truncated != 1 {
		t.Fatalf("ByTool[read_file] = %+v, want Calls=2 Errors=0 Truncated=1", rfStats)
	}
	if rfStats.TotalResponseBytes != int64(len(smallRes)+len(bigRes)) || rfStats.MaxResponseBytes != len(bigRes) {
		t.Fatalf("ByTool[read_file] bytes = total:%d max:%d, want total:%d max:%d",
			rfStats.TotalResponseBytes, rfStats.MaxResponseBytes, len(smallRes)+len(bigRes), len(bigRes))
	}

	// RecentCalls is newest-first: [execute_command, write_file, no_such_tool, read_slices, read_file(big), read_file(small)]
	if len(stats.RecentCalls) != 6 {
		t.Fatalf("len(RecentCalls) = %d, want 6", len(stats.RecentCalls))
	}
	recSmall := stats.RecentCalls[5]
	if recSmall.Tool != "read_file" || recSmall.RequestBytes != len(smallArgs) || recSmall.ResponseBytes != len(smallRes) || recSmall.Truncated {
		t.Fatalf("unexpected literal.txt record: %+v", recSmall)
	}
	recBig := stats.RecentCalls[4]
	if recBig.Tool != "read_file" || recBig.RequestBytes != len(bigArgs) || recBig.ResponseBytes != len(bigRes) || !recBig.Truncated {
		t.Fatalf("unexpected big.txt record: %+v", recBig)
	}
	recSlice := stats.RecentCalls[3]
	if recSlice.Tool != "read_slices" || !recSlice.Truncated || recSlice.ResponseBytes != len(sliceRes) {
		t.Fatalf("unexpected read_slices record: %+v", recSlice)
	}
	if stats.RecentCalls[2].Tool != "no_such_tool" || stats.RecentCalls[2].OK {
		t.Fatalf("expected failed unknown-tool record, got %+v", stats.RecentCalls[2])
	}
	if stats.RecentCalls[1].Tool != "apply_edits" || stats.RecentCalls[1].OK {
		t.Fatalf("expected failed read-only record, got %+v", stats.RecentCalls[1])
	}
	if stats.RecentCalls[0].Tool != "execute_command" || stats.RecentCalls[0].OK {
		t.Fatalf("expected failed shell-disabled record, got %+v", stats.RecentCalls[0])
	}
}
