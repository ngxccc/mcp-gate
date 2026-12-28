package tools

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
)

const (
	DefaultTelemetryMaxBytes   int64 = 5 * 1024 * 1024 // 5 MiB per file
	DefaultTelemetryMaxBackups int   = 3               // keep .1 .. .3
	DefaultTelemetryQueueSize  int   = 1024
)

// TelemetryLogConfig configures the async append-only JSONL telemetry writer.
type TelemetryLogConfig struct {
	Path       string
	MaxBytes   int64
	MaxBackups int
	QueueSize  int
}

// DefaultTelemetryPath returns the Linux XDG default telemetry log path:
// $XDG_CONFIG_HOME/mcp-gate/telemetry.jsonl or ~/.config/mcp-gate/telemetry.jsonl.
func DefaultTelemetryPath() (string, error) {
	return DefaultTelemetryPathWithEnv(os.Getenv)
}

// DefaultTelemetryPathWithEnv resolves the default telemetry path using getenv.
func DefaultTelemetryPathWithEnv(getenv func(string) string) (string, error) {
	if getenv != nil {
		if xdg := strings.TrimSpace(getenv("XDG_CONFIG_HOME")); xdg != "" {
			return filepath.Join(xdg, "mcp-gate", "telemetry.jsonl"), nil
		}
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("resolve home dir for telemetry path: %w", err)
	}
	return filepath.Join(home, ".config", "mcp-gate", "telemetry.jsonl"), nil
}

// TelemetryLogger writes CallRecord events asynchronously to a size-rotated JSONL file.
// Enqueue is strictly non-blocking so Registry.Call never stalls on disk I/O.
type TelemetryLogger struct {
	path       string
	maxBytes   int64
	maxBackups int

	mu        sync.RWMutex
	closed    bool
	ch        chan CallRecord
	done      chan struct{}
	closeOnce sync.Once

	written     atomic.Int64
	dropped     atomic.Int64
	writeErrors atomic.Int64
}

// NewTelemetryLogger opens (or creates) the JSONL file and starts the background writer goroutine.
func NewTelemetryLogger(cfg TelemetryLogConfig) (*TelemetryLogger, error) {
	path := strings.TrimSpace(cfg.Path)
	if path == "" {
		var err error
		path, err = DefaultTelemetryPath()
		if err != nil {
			return nil, err
		}
	}
	maxBytes := cfg.MaxBytes
	if maxBytes <= 0 {
		maxBytes = DefaultTelemetryMaxBytes
	}
	maxBackups := cfg.MaxBackups
	if maxBackups == 0 {
		maxBackups = DefaultTelemetryMaxBackups
	} else if maxBackups < 0 {
		maxBackups = 0
	}
	queueSize := cfg.QueueSize
	if queueSize <= 0 {
		queueSize = DefaultTelemetryQueueSize
	}

	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, fmt.Errorf("create telemetry directory: %w", err)
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return nil, fmt.Errorf("open telemetry log %s: %w", path, err)
	}
	var initialSize int64
	if info, err := f.Stat(); err == nil {
		initialSize = info.Size()
	}

	l := &TelemetryLogger{
		path:       path,
		maxBytes:   maxBytes,
		maxBackups: maxBackups,
		ch:         make(chan CallRecord, queueSize),
		done:       make(chan struct{}),
	}
	go l.run(f, initialSize)
	return l, nil
}

// Path returns the active JSONL file path.
func (l *TelemetryLogger) Path() string {
	if l == nil {
		return ""
	}
	return l.path
}

// Enqueue attempts to buffer a CallRecord for async disk persistence.
// If the queue is full or the logger is closed, it drops the event and increments Dropped().
func (l *TelemetryLogger) Enqueue(rec CallRecord) bool {
	if l == nil {
		return false
	}
	l.mu.RLock()
	if l.closed {
		l.mu.RUnlock()
		l.dropped.Add(1)
		return false
	}
	select {
	case l.ch <- rec:
		l.mu.RUnlock()
		return true
	default:
		l.mu.RUnlock()
		l.dropped.Add(1)
		return false
	}
}

// Written returns the number of records flushed to the writer.
func (l *TelemetryLogger) Written() int64 {
	if l == nil {
		return 0
	}
	return l.written.Load()
}

// Dropped returns the number of records dropped because the queue was full or closed.
func (l *TelemetryLogger) Dropped() int64 {
	if l == nil {
		return 0
	}
	return l.dropped.Load()
}

// WriteErrors returns the number of disk write/rotation errors encountered by the writer goroutine.
func (l *TelemetryLogger) WriteErrors() int64 {
	if l == nil {
		return 0
	}
	return l.writeErrors.Load()
}

// Close stops accepting new records and waits for all buffered records to flush to disk,
// bounded by ctx. Safe to call multiple times.
func (l *TelemetryLogger) Close(ctx context.Context) error {
	if l == nil {
		return nil
	}
	l.closeOnce.Do(func() {
		l.mu.Lock()
		l.closed = true
		close(l.ch)
		l.mu.Unlock()
	})
	if ctx == nil {
		<-l.done
		return nil
	}
	select {
	case <-l.done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (l *TelemetryLogger) run(f *os.File, curSize int64) {
	defer close(l.done)
	bw := bufio.NewWriterSize(f, 32*1024)

	writeOne := func(rec CallRecord) {
		rec.Detail = SanitizeTelemetryDetail(rec.Detail)
		line, err := json.Marshal(rec)
		if err != nil {
			l.writeErrors.Add(1)
			return
		}
		lineLen := int64(len(line) + 1) // include '\n'
		if l.maxBytes > 0 && curSize > 0 && curSize+lineLen > l.maxBytes {
			if err := bw.Flush(); err != nil {
				l.writeErrors.Add(1)
			}
			_ = f.Close()
			newFile, err := l.rotateLocked()
			if err != nil {
				l.writeErrors.Add(1)
				// Best-effort reopen so subsequent records still have a handle.
				reopen, rerr := os.OpenFile(l.path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
				if rerr != nil {
					f = nil
					return
				}
				f = reopen
				bw.Reset(f)
				if info, serr := f.Stat(); serr == nil {
					curSize = info.Size()
				}
			} else {
				f = newFile
				bw.Reset(f)
				curSize = 0
			}
		}
		if f == nil {
			reopen, err := os.OpenFile(l.path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
			if err != nil {
				l.writeErrors.Add(1)
				return
			}
			f = reopen
			bw.Reset(f)
			curSize = 0
		}
		if _, err := bw.Write(line); err != nil {
			l.writeErrors.Add(1)
			return
		}
		if err := bw.WriteByte('\n'); err != nil {
			l.writeErrors.Add(1)
			return
		}
		curSize += lineLen
		l.written.Add(1)
	}

	for rec := range l.ch {
		writeOne(rec)
		// Drain any immediately queued records before flushing to batch syscalls under burst load.
	drain:
		for {
			select {
			case next, ok := <-l.ch:
				if !ok {
					break drain
				}
				writeOne(next)
			default:
				break drain
			}
		}
		if f != nil {
			if err := bw.Flush(); err != nil {
				l.writeErrors.Add(1)
			}
		}
	}

	if f != nil {
		if err := bw.Flush(); err != nil {
			l.writeErrors.Add(1)
		}
		_ = f.Close()
	}
}

func (l *TelemetryLogger) rotateLocked() (*os.File, error) {
	if l.maxBackups > 0 {
		oldest := fmt.Sprintf("%s.%d", l.path, l.maxBackups)
		_ = os.Remove(oldest)
		for i := l.maxBackups - 1; i >= 1; i-- {
			src := fmt.Sprintf("%s.%d", l.path, i)
			dst := fmt.Sprintf("%s.%d", l.path, i+1)
			_ = os.Rename(src, dst)
		}
		if err := os.Rename(l.path, l.path+".1"); err != nil && !errors.Is(err, os.ErrNotExist) {
			return nil, err
		}
	} else {
		_ = os.Remove(l.path)
	}
	return os.OpenFile(l.path, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
}

var (
	reURLCreds   = regexp.MustCompile(`(https?://)[^/\s:@]+:[^/\s@]+@`)
	reAuthScheme = regexp.MustCompile(`(?i)\b(Bearer|Basic)\s+[A-Za-z0-9._~+/=-]{6,}`)
	reKVSecret   = regexp.MustCompile(`(?i)\b(token|api[_-]?key|secret|password|passwd|auth|authorization|cookie|private[_-]?key)(\s*[=:]\s*)("[^"]*"|'[^']*'|[^\s&;,\)]+)`)
	reKnownToken = regexp.MustCompile(`\b(?:ghp_[A-Za-z0-9]{16,}|gho_[A-Za-z0-9]{16,}|github_pat_[A-Za-z0-9_]{20,}|sk-[A-Za-z0-9_-]{16,}|xox[bpas]-[A-Za-z0-9-]{12,}|AIza[0-9A-Za-z_-]{20,})\b`)
)

// SanitizeTelemetryDetail redacts common secret patterns (URL credentials, Bearer/Basic tokens,
// key=value secrets, and known provider token prefixes) from CallRecord.Detail before logging.
func SanitizeTelemetryDetail(s string) string {
	if s == "" {
		return ""
	}
	out := reURLCreds.ReplaceAllString(s, "${1}[REDACTED]@")
	out = reAuthScheme.ReplaceAllString(out, "${1} [REDACTED]")
	out = reKVSecret.ReplaceAllString(out, "${1}${2}[REDACTED]")
	out = reKnownToken.ReplaceAllString(out, "[REDACTED]")
	return out
}

// ToolTelemetrySummary holds aggregated per-tool stats parsed from JSONL telemetry logs.
type ToolTelemetrySummary struct {
	Tool           string  `json:"tool"`
	Calls          int64   `json:"calls"`
	Errors         int64   `json:"errors"`
	TotalReqBytes  int64   `json:"totalReqBytes"`
	TotalRespBytes int64   `json:"totalRespBytes"`
	AvgRespBytes   int64   `json:"avgRespBytes"`
	Truncated      int64   `json:"truncated"`
	TruncRate      float64 `json:"truncRatePct"`
	P50US          int64   `json:"p50Us"`
	P95US          int64   `json:"p95Us"`
}

// TelemetryAntiPatterns surfaces high-signal efficiency ratios from logged calls.
type TelemetryAntiPatterns struct {
	TruncationRatioPct float64 `json:"truncationRatioPct"`
	SingleReadRatioPct float64 `json:"singleReadRatioPct"`
	ErrorRatioPct      float64 `json:"errorRatioPct"`
}

// TelemetrySummary is the parsed aggregate view over one or more JSONL telemetry files.
type TelemetrySummary struct {
	Files              []string               `json:"files,omitempty"`
	TotalCalls         int64                  `json:"totalCalls"`
	TotalErrors        int64                  `json:"totalErrors"`
	MalformedLines     int64                  `json:"malformedLines,omitempty"`
	TotalRequestBytes  int64                  `json:"totalReqBytes"`
	TotalResponseBytes int64                  `json:"totalRespBytes"`
	TotalTruncated     int64                  `json:"totalTruncated"`
	LatencyP50US       int64                  `json:"latencyP50Us"`
	LatencyP95US       int64                  `json:"latencyP95Us"`
	LatencyMaxUS       int64                  `json:"latencyMaxUs"`
	FirstTS            string                 `json:"firstTs,omitempty"`
	LastTS             string                 `json:"lastTs,omitempty"`
	ByTool             []ToolTelemetrySummary `json:"byTool,omitempty"`
	AntiPatterns       TelemetryAntiPatterns  `json:"antiPatterns"`
}

// DiscoverTelemetryFiles returns existing telemetry log files in chronological order
// (oldest rotated backup first, active basePath last).
func DiscoverTelemetryFiles(basePath string, includeBackups bool) []string {
	var backups []int
	if includeBackups {
		dir := filepath.Dir(basePath)
		prefix := filepath.Base(basePath) + "."
		if entries, err := os.ReadDir(dir); err == nil {
			for _, e := range entries {
				if e.IsDir() {
					continue
				}
				name := e.Name()
				if !strings.HasPrefix(name, prefix) {
					continue
				}
				if idx, err := strconv.Atoi(strings.TrimPrefix(name, prefix)); err == nil && idx > 0 {
					backups = append(backups, idx)
				}
			}
		}
		// Highest index is oldest backup -> sort descending so chronological order is oldest..newest.
		slices.SortFunc(backups, func(a, b int) int { return b - a })
	}

	var files []string
	for _, idx := range backups {
		files = append(files, fmt.Sprintf("%s.%d", basePath, idx))
	}
	if _, err := os.Stat(basePath); err == nil {
		files = append(files, basePath)
	}
	return files
}

type toolAccum struct {
	calls     int64
	errors    int64
	reqBytes  int64
	respBytes int64
	truncated int64
	latencies []int64
}

// SummarizeTelemetryFiles parses and aggregates one or more JSONL telemetry files.
func SummarizeTelemetryFiles(paths []string) (TelemetrySummary, error) {
	agg := newTelemetryAggregator()
	agg.files = append(agg.files, paths...)
	for _, p := range paths {
		f, err := os.Open(p)
		if err != nil {
			return TelemetrySummary{}, err
		}
		err = agg.consume(f)
		_ = f.Close()
		if err != nil {
			return TelemetrySummary{}, fmt.Errorf("read %s: %w", p, err)
		}
	}
	return agg.finalize(), nil
}

// SummarizeTelemetryReader parses and aggregates JSONL telemetry records from r.
func SummarizeTelemetryReader(r io.Reader) (TelemetrySummary, error) {
	agg := newTelemetryAggregator()
	if err := agg.consume(r); err != nil {
		return TelemetrySummary{}, err
	}
	return agg.finalize(), nil
}

type telemetryAggregator struct {
	files          []string
	totalCalls     int64
	totalErrors    int64
	malformedLines int64
	totalReqBytes  int64
	totalRespBytes int64
	totalTruncated int64
	firstTS        string
	lastTS         string
	allLatencies   []int64
	byTool         map[string]*toolAccum
}

func newTelemetryAggregator() *telemetryAggregator {
	return &telemetryAggregator{
		byTool: make(map[string]*toolAccum),
	}
}

func (a *telemetryAggregator) consume(r io.Reader) error {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 64*1024), 1024*1024)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		var rec CallRecord
		if err := json.Unmarshal([]byte(line), &rec); err != nil || rec.Tool == "" {
			a.malformedLines++
			continue
		}
		a.totalCalls++
		if !rec.OK {
			a.totalErrors++
		}
		a.totalReqBytes += int64(rec.RequestBytes)
		a.totalRespBytes += int64(rec.ResponseBytes)
		if rec.Truncated {
			a.totalTruncated++
		}
		if rec.TS != "" {
			if a.firstTS == "" || rec.TS < a.firstTS {
				a.firstTS = rec.TS
			}
			if a.lastTS == "" || rec.TS > a.lastTS {
				a.lastTS = rec.TS
			}
		}
		latUS := rec.US
		if latUS == 0 && rec.MS > 0 {
			latUS = rec.MS * 1000
		}
		a.allLatencies = append(a.allLatencies, latUS)

		ta, ok := a.byTool[rec.Tool]
		if !ok {
			ta = &toolAccum{}
			a.byTool[rec.Tool] = ta
		}
		ta.calls++
		if !rec.OK {
			ta.errors++
		}
		ta.reqBytes += int64(rec.RequestBytes)
		ta.respBytes += int64(rec.ResponseBytes)
		if rec.Truncated {
			ta.truncated++
		}
		ta.latencies = append(ta.latencies, latUS)
	}
	return sc.Err()
}

func (a *telemetryAggregator) finalize() TelemetrySummary {
	slices.Sort(a.allLatencies)
	summary := TelemetrySummary{
		Files:              a.files,
		TotalCalls:         a.totalCalls,
		TotalErrors:        a.totalErrors,
		MalformedLines:     a.malformedLines,
		TotalRequestBytes:  a.totalReqBytes,
		TotalResponseBytes: a.totalRespBytes,
		TotalTruncated:     a.totalTruncated,
		LatencyP50US:       percentileInt64(a.allLatencies, 50),
		LatencyP95US:       percentileInt64(a.allLatencies, 95),
		FirstTS:            a.firstTS,
		LastTS:             a.lastTS,
	}
	if len(a.allLatencies) > 0 {
		summary.LatencyMaxUS = a.allLatencies[len(a.allLatencies)-1]
	}

	byTool := make([]ToolTelemetrySummary, 0, len(a.byTool))
	for name, ta := range a.byTool {
		slices.Sort(ta.latencies)
		avgResp := int64(0)
		truncRate := 0.0
		if ta.calls > 0 {
			avgResp = ta.respBytes / ta.calls
			truncRate = roundPct(ta.truncated, ta.calls)
		}
		byTool = append(byTool, ToolTelemetrySummary{
			Tool:           name,
			Calls:          ta.calls,
			Errors:         ta.errors,
			TotalReqBytes:  ta.reqBytes,
			TotalRespBytes: ta.respBytes,
			AvgRespBytes:   avgResp,
			Truncated:      ta.truncated,
			TruncRate:      truncRate,
			P50US:          percentileInt64(ta.latencies, 50),
			P95US:          percentileInt64(ta.latencies, 95),
		})
	}
	slices.SortFunc(byTool, func(x, y ToolTelemetrySummary) int {
		if x.Calls != y.Calls {
			if x.Calls > y.Calls {
				return -1
			}
			return 1
		}
		return strings.Compare(x.Tool, y.Tool)
	})
	summary.ByTool = byTool

	var singleReads, batchedReads int64
	if ta := a.byTool["read_file"]; ta != nil {
		singleReads = ta.calls
	}
	if ta := a.byTool["read_slices"]; ta != nil {
		batchedReads = ta.calls
	}
	summary.AntiPatterns = TelemetryAntiPatterns{
		TruncationRatioPct: roundPct(a.totalTruncated, a.totalCalls),
		SingleReadRatioPct: roundPct(singleReads, singleReads+batchedReads),
		ErrorRatioPct:      roundPct(a.totalErrors, a.totalCalls),
	}
	return summary
}

func percentileInt64(sorted []int64, p int) int64 {
	n := len(sorted)
	if n == 0 {
		return 0
	}
	if p <= 0 {
		return sorted[0]
	}
	if p >= 100 {
		return sorted[n-1]
	}
	// Nearest-rank percentile: ceil(p/100 * n) - 1
	idx := (p*n+99)/100 - 1
	if idx < 0 {
		idx = 0
	}
	if idx >= n {
		idx = n - 1
	}
	return sorted[idx]
}

func roundPct(num, den int64) float64 {
	if den <= 0 {
		return 0
	}
	return float64(int64(float64(num)*1000.0/float64(den)+0.5)) / 10.0
}

// FormatTelemetrySummary renders a compact human-readable report for CLI output.
func FormatTelemetrySummary(s TelemetrySummary) string {
	var b strings.Builder
	if len(s.Files) == 1 {
		fmt.Fprintf(&b, "Telemetry: %s\n", s.Files[0])
	} else if len(s.Files) > 1 {
		fmt.Fprintf(&b, "Telemetry: %d files (latest: %s)\n", len(s.Files), s.Files[len(s.Files)-1])
	}
	if s.FirstTS != "" {
		fmt.Fprintf(&b, "Window:    %s -> %s\n", s.FirstTS, s.LastTS)
	}
	fmt.Fprintf(&b, "Calls:     %d (errors: %d / %.1f%%, truncated: %d / %.1f%%)\n",
		s.TotalCalls, s.TotalErrors, s.AntiPatterns.ErrorRatioPct,
		s.TotalTruncated, s.AntiPatterns.TruncationRatioPct)
	fmt.Fprintf(&b, "Bytes:     req %s | resp %s\n", formatBytesHuman(s.TotalRequestBytes), formatBytesHuman(s.TotalResponseBytes))
	fmt.Fprintf(&b, "Latency:   p50 %s | p95 %s | max %s\n",
		formatDurationUS(s.LatencyP50US), formatDurationUS(s.LatencyP95US), formatDurationUS(s.LatencyMaxUS))
	if s.AntiPatterns.SingleReadRatioPct > 0 {
		fmt.Fprintf(&b, "Reads:     single-file ratio %.1f%% (read_file vs read_slices)\n", s.AntiPatterns.SingleReadRatioPct)
	}
	if s.MalformedLines > 0 {
		fmt.Fprintf(&b, "Skipped:   %d malformed line(s)\n", s.MalformedLines)
	}
	if len(s.ByTool) > 0 {
		b.WriteString("\nTool                  Calls   Err   Trunc    RespBytes      p50      p95\n")
		for _, t := range s.ByTool {
			fmt.Fprintf(&b, "%-20s %6d %5d %6d %12s %8s %8s\n",
				truncateRunes(t.Tool, 20), t.Calls, t.Errors, t.Truncated,
				formatBytesHuman(t.TotalRespBytes),
				formatDurationUS(t.P50US), formatDurationUS(t.P95US))
		}
	}
	return b.String()
}

func formatBytesHuman(n int64) string {
	switch {
	case n >= 1024*1024:
		return fmt.Sprintf("%.2f MiB", float64(n)/(1024*1024))
	case n >= 1024:
		return fmt.Sprintf("%.1f KiB", float64(n)/1024)
	default:
		return fmt.Sprintf("%d B", n)
	}
}

func formatDurationUS(us int64) string {
	switch {
	case us >= 1_000_000:
		return fmt.Sprintf("%.2fs", float64(us)/1_000_000)
	case us >= 1_000:
		return fmt.Sprintf("%.1fms", float64(us)/1_000)
	default:
		return fmt.Sprintf("%dus", us)
	}
}
