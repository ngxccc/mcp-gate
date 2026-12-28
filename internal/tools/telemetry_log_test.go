package tools

import (
	"context"
	"encoding/json"
	"mcp-gate/internal/config"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestDefaultTelemetryPathXDG(t *testing.T) {
	p, err := DefaultTelemetryPathWithEnv(func(k string) string {
		if k == "XDG_CONFIG_HOME" {
			return "/tmp/xdg-custom"
		}
		return ""
	})
	if err != nil {
		t.Fatalf("DefaultTelemetryPathWithEnv failed: %v", err)
	}
	want := filepath.Join("/tmp/xdg-custom", "mcp-gate", "telemetry.jsonl")
	if p != want {
		t.Fatalf("got %q, want %q", p, want)
	}

	pDefault, err := DefaultTelemetryPathWithEnv(func(string) string { return "" })
	if err != nil {
		t.Fatalf("DefaultTelemetryPathWithEnv default failed: %v", err)
	}
	suffix := filepath.Join(".config", "mcp-gate", "telemetry.jsonl")
	if !strings.HasSuffix(pDefault, suffix) {
		t.Fatalf("default path %q does not end with %q", pDefault, suffix)
	}
}

func TestTelemetryLoggerAsyncFlushAndRegistryIntegration(t *testing.T) {
	reg, _, dir := newTestRegistry(t)
	if err := os.WriteFile(filepath.Join(dir, "hello.txt"), []byte("hello world\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	logPath := filepath.Join(t.TempDir(), "nested", "telemetry.jsonl")
	tl, err := NewTelemetryLogger(TelemetryLogConfig{Path: logPath})
	if err != nil {
		t.Fatalf("NewTelemetryLogger failed: %v", err)
	}
	reg.SetTelemetryLogger(tl)

	const workers = 4
	const perWorker = 10
	var wg sync.WaitGroup
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < perWorker; i++ {
				if _, err := reg.Call(context.Background(), "read_file", json.RawMessage(`{"path":"hello.txt"}`)); err != nil {
					t.Errorf("read_file failed: %v", err)
				}
			}
		}()
	}
	// Also trigger an error call to verify ok=false logging.
	_, _ = reg.Call(context.Background(), "read_file", json.RawMessage(`{"path":"missing.txt"}`))
	wg.Wait()

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := reg.CloseTelemetry(ctx); err != nil {
		t.Fatalf("CloseTelemetry failed: %v", err)
	}
	// Closing twice must be a safe no-op.
	if err := tl.Close(ctx); err != nil {
		t.Fatalf("second Close failed: %v", err)
	}

	const wantCalls = workers*perWorker + 1
	if tl.Written() != wantCalls {
		t.Fatalf("Written() = %d, want %d (dropped=%d, errs=%d)", tl.Written(), wantCalls, tl.Dropped(), tl.WriteErrors())
	}
	if tl.Dropped() != 0 || tl.WriteErrors() != 0 {
		t.Fatalf("unexpected drops=%d or writeErrors=%d", tl.Dropped(), tl.WriteErrors())
	}

	if runtime.GOOS != "windows" {
		info, err := os.Stat(logPath)
		if err != nil {
			t.Fatalf("stat telemetry log: %v", err)
		}
		if mode := info.Mode().Perm(); mode != 0o600 {
			t.Fatalf("file mode = %04o, want 0600", mode)
		}
	}

	summary, err := SummarizeTelemetryFiles([]string{logPath})
	if err != nil {
		t.Fatalf("SummarizeTelemetryFiles failed: %v", err)
	}
	if summary.TotalCalls != wantCalls {
		t.Fatalf("summary.TotalCalls = %d, want %d", summary.TotalCalls, wantCalls)
	}
	if summary.TotalErrors != 1 {
		t.Fatalf("summary.TotalErrors = %d, want 1", summary.TotalErrors)
	}
	if summary.TotalRequestBytes == 0 || summary.TotalResponseBytes == 0 {
		t.Fatalf("expected non-zero req/resp bytes, got req=%d resp=%d", summary.TotalRequestBytes, summary.TotalResponseBytes)
	}
}

func TestTelemetryLoggerSizeRotation(t *testing.T) {
	logPath := filepath.Join(t.TempDir(), "telemetry.jsonl")
	tl, err := NewTelemetryLogger(TelemetryLogConfig{
		Path:       logPath,
		MaxBytes:   450,
		MaxBackups: 2,
		QueueSize:  256,
	})
	if err != nil {
		t.Fatalf("NewTelemetryLogger failed: %v", err)
	}

	for i := 0; i < 30; i++ {
		ok := tl.Enqueue(CallRecord{
			TS:            "2026-12-28T05:00:00Z",
			Tool:          "read_slices",
			Workspace:     "easy-mcp",
			OK:            true,
			MS:            2,
			US:            2100,
			RequestBytes:  120,
			ResponseBytes: 1800,
			Detail:        "internal/tools/telemetry_log.go",
		})
		if !ok {
			t.Fatalf("enqueue %d unexpectedly dropped", i)
		}
	}

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := tl.Close(ctx); err != nil {
		t.Fatalf("Close failed: %v", err)
	}

	// Active file plus backups .1 and .2 must exist; .3 must NOT exist (MaxBackups=2).
	for _, p := range []string{logPath, logPath + ".1", logPath + ".2"} {
		info, err := os.Stat(p)
		if err != nil {
			t.Fatalf("expected rotated file %s to exist: %v", p, err)
		}
		if info.Size() == 0 {
			t.Fatalf("expected rotated file %s to be non-empty", p)
		}
	}
	if _, err := os.Stat(logPath + ".3"); !os.IsNotExist(err) {
		t.Fatalf("expected %s.3 not to exist with MaxBackups=2", logPath)
	}

	files := DiscoverTelemetryFiles(logPath, true)
	wantOrder := []string{logPath + ".2", logPath + ".1", logPath}
	if len(files) != len(wantOrder) {
		t.Fatalf("DiscoverTelemetryFiles = %v, want %v", files, wantOrder)
	}
	for i := range wantOrder {
		if files[i] != wantOrder[i] {
			t.Fatalf("DiscoverTelemetryFiles[%d] = %q, want %q", i, files[i], wantOrder[i])
		}
	}

	summary, err := SummarizeTelemetryFiles(files)
	if err != nil {
		t.Fatalf("SummarizeTelemetryFiles failed: %v", err)
	}
	if summary.TotalCalls == 0 || summary.TotalCalls > 30 {
		t.Fatalf("unexpected rotated TotalCalls=%d", summary.TotalCalls)
	}
	if summary.MalformedLines != 0 {
		t.Fatalf("unexpected malformed lines=%d", summary.MalformedLines)
	}
}

func TestTelemetryLoggerOverflowAndClosedDrops(t *testing.T) {
	// Construct a logger with an unstarted consumer channel of size 2 to test deterministic overflow.
	l := &TelemetryLogger{
		ch:   make(chan CallRecord, 2),
		done: make(chan struct{}),
	}
	rec := CallRecord{TS: "2026-12-28T05:00:00Z", Tool: "git_status", OK: true}
	if !l.Enqueue(rec) {
		t.Fatalf("first enqueue should succeed")
	}
	if !l.Enqueue(rec) {
		t.Fatalf("second enqueue should succeed")
	}
	if l.Enqueue(rec) {
		t.Fatalf("third enqueue into full queue should drop")
	}
	if l.Dropped() != 1 {
		t.Fatalf("Dropped() = %d, want 1", l.Dropped())
	}

	// Simulate closed logger: Enqueue must never panic and must increment Dropped().
	l.mu.Lock()
	l.closed = true
	close(l.ch)
	l.mu.Unlock()
	close(l.done)

	if l.Enqueue(rec) {
		t.Fatalf("enqueue after close should return false")
	}
	if l.Dropped() != 2 {
		t.Fatalf("Dropped() after close = %d, want 2", l.Dropped())
	}
}

func TestSanitizeTelemetryDetail(t *testing.T) {
	cases := []struct {
		in      string
		mustNot []string
		mustHas []string
	}{
		{
			in:      "https://alice:supersecret@example.com/api?token=abc123456789&ok=1",
			mustNot: []string{"supersecret", "abc123456789"},
			mustHas: []string{"https://[REDACTED]@example.com/api", "token=[REDACTED]", "ok=1"},
		},
		{
			in:      "Authorization: Bearer eyJhbGciOiJIUzI1NiJ9.payload.sig",
			mustNot: []string{"eyJhbGciOiJIUzI1NiJ9"},
			mustHas: []string{"[REDACTED]"},
		},
		{
			in:      "curl -H api_key=my_secret_key_999 ghp_1234567890abcdef1234567890 sk-proj-abcdefghijklmnop",
			mustNot: []string{"my_secret_key_999", "ghp_1234567890abcdef1234567890", "sk-proj-abcdefghijklmnop"},
			mustHas: []string{"api_key=[REDACTED]", "[REDACTED]"},
		},
		{
			in:      "internal/tools/edit_engine.go",
			mustNot: []string{"[REDACTED]"},
			mustHas: []string{"internal/tools/edit_engine.go"},
		},
	}

	for _, tc := range cases {
		got := SanitizeTelemetryDetail(tc.in)
		for _, bad := range tc.mustNot {
			if strings.Contains(got, bad) {
				t.Errorf("SanitizeTelemetryDetail(%q) = %q still contains %q", tc.in, got, bad)
			}
		}
		for _, want := range tc.mustHas {
			if !strings.Contains(got, want) {
				t.Errorf("SanitizeTelemetryDetail(%q) = %q missing %q", tc.in, got, want)
			}
		}
	}
}

func TestSummarizeTelemetryAndFormat(t *testing.T) {
	input := strings.Join([]string{
		`{"ts":"2026-12-28T05:00:00Z","tool":"read_file","ok":true,"ms":1,"us":1000,"reqBytes":30,"respBytes":2000}`,
		`{"ts":"2026-12-28T05:00:01Z","tool":"read_file","ok":true,"ms":2,"us":2000,"reqBytes":30,"respBytes":9000,"truncated":true}`,
		`{"ts":"2026-12-28T05:00:02Z","tool":"read_slices","ok":true,"ms":3,"us":3000,"reqBytes":80,"respBytes":4000}`,
		`{"ts":"2026-12-28T05:00:03Z","tool":"apply_edits","ok":false,"ms":10,"us":10000,"reqBytes":200,"respBytes":0,"detail":"mismatch"}`,
		`{not valid json`,
	}, "\n")

	sum, err := SummarizeTelemetryReader(strings.NewReader(input))
	if err != nil {
		t.Fatalf("SummarizeTelemetryReader failed: %v", err)
	}
	if sum.TotalCalls != 4 || sum.TotalErrors != 1 || sum.TotalTruncated != 1 || sum.MalformedLines != 1 {
		t.Fatalf("unexpected totals: %+v", sum)
	}
	if sum.LatencyP50US != 2000 || sum.LatencyP95US != 10000 || sum.LatencyMaxUS != 10000 {
		t.Fatalf("unexpected latency percentiles: p50=%d p95=%d max=%d", sum.LatencyP50US, sum.LatencyP95US, sum.LatencyMaxUS)
	}
	// 2 read_file out of (2 read_file + 1 read_slices) = 66.7%
	if sum.AntiPatterns.SingleReadRatioPct != 66.7 {
		t.Fatalf("SingleReadRatioPct = %.1f, want 66.7", sum.AntiPatterns.SingleReadRatioPct)
	}
	if len(sum.ByTool) != 3 || sum.ByTool[0].Tool != "read_file" {
		t.Fatalf("unexpected ByTool order: %+v", sum.ByTool)
	}

	formatted := FormatTelemetrySummary(sum)
	for _, needle := range []string{"Calls:", "Bytes:", "Latency:", "read_file", "read_slices", "apply_edits", "Skipped:"} {
		if !strings.Contains(formatted, needle) {
			t.Errorf("formatted summary missing %q:\n%s", needle, formatted)
		}
	}
}

func BenchmarkRegistryCallWithoutTelemetryLog(b *testing.B) {
	benchmarkRegistryCall(b, false)
}

func BenchmarkRegistryCallWithTelemetryLog(b *testing.B) {
	benchmarkRegistryCall(b, true)
}

func benchmarkRegistryCall(b *testing.B, withLog bool) {
	dir := b.TempDir()
	cfg, err := config.NewState(dir)
	if err != nil {
		b.Fatal(err)
	}
	if _, err := cfg.AddWorkspace("bench", dir, false); err != nil {
		b.Fatal(err)
	}
	reg := NewRegistry(cfg)
	if err := os.WriteFile(filepath.Join(dir, "bench.txt"), []byte("line 1\nline 2\n"), 0o644); err != nil {
		b.Fatal(err)
	}
	if withLog {
		tl, err := NewTelemetryLogger(TelemetryLogConfig{
			Path:      filepath.Join(b.TempDir(), "telemetry.jsonl"),
			QueueSize: 4096,
		})
		if err != nil {
			b.Fatal(err)
		}
		reg.SetTelemetryLogger(tl)
		b.Cleanup(func() {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			_ = reg.CloseTelemetry(ctx)
		})
	}

	args := json.RawMessage(`{"path":"bench.txt"}`)
	ctx := context.Background()
	b.ResetTimer()
	b.RunParallel(func(pb *testing.PB) {
		for pb.Next() {
			if _, err := reg.Call(ctx, "read_file", args); err != nil {
				b.Fatal(err)
			}
		}
	})
}
