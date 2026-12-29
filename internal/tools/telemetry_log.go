package tools

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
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

// TelemetryFilter bounds telemetry aggregation by record timestamp.
type TelemetryFilter struct {
	Since time.Time // inclusive: rec.ts >= Since (ignored when zero)
	Until time.Time // exclusive: rec.ts < Until (ignored when zero)
}

// ParseTelemetryTime parses either a relative duration (e.g. "24h", "30m", "7d"),
// an RFC3339 / RFC3339Nano timestamp, or a UTC date ("YYYY-MM-DD") relative to now.
func ParseTelemetryTime(raw string, now time.Time) (time.Time, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return time.Time{}, fmt.Errorf("empty time specification")
	}
	if strings.HasSuffix(s, "d") && len(s) > 1 {
		if days, err := strconv.ParseFloat(strings.TrimSuffix(s, "d"), 64); err == nil && days > 0 && !math.IsInf(days, 0) && !math.IsNaN(days) {
			return now.UTC().Add(-time.Duration(days * float64(24*time.Hour))), nil
		}
	}
	if d, err := time.ParseDuration(s); err == nil {
		if d <= 0 {
			return time.Time{}, fmt.Errorf("duration %q must be positive", raw)
		}
		return now.UTC().Add(-d), nil
	}
	if ts, err := time.Parse(time.RFC3339Nano, s); err == nil {
		return ts.UTC(), nil
	}
	if ts, err := time.Parse("2006-01-02", s); err == nil {
		return ts.UTC(), nil
	}
	return time.Time{}, fmt.Errorf("invalid time/duration %q (expected duration like 24h/7d, RFC3339, or YYYY-MM-DD)", raw)
}

// ToolTelemetryDelta captures before-vs-after rate changes for a single tool.
type ToolTelemetryDelta struct {
	Tool           string  `json:"tool"`
	BeforeCalls    int64   `json:"beforeCalls"`
	AfterCalls     int64   `json:"afterCalls"`
	BeforeErrPct   float64 `json:"beforeErrPct"`
	AfterErrPct    float64 `json:"afterErrPct"`
	ErrPctDelta    float64 `json:"errPctDelta"`
	BeforeTruncPct float64 `json:"beforeTruncPct"`
	AfterTruncPct  float64 `json:"afterTruncPct"`
	TruncPctDelta  float64 `json:"truncPctDelta"`
}

// TelemetryComparison holds side-by-side before/after summaries split at Cutoff.
type TelemetryComparison struct {
	Cutoff     string               `json:"cutoff"`
	Since      string               `json:"since,omitempty"`
	Before     TelemetrySummary     `json:"before"`
	After      TelemetrySummary     `json:"after"`
	ByToolDiff []ToolTelemetryDelta `json:"byToolDiff,omitempty"`
}

// SummarizeTelemetryFiles parses and aggregates one or more JSONL telemetry files.
func SummarizeTelemetryFiles(paths []string) (TelemetrySummary, error) {
	return SummarizeTelemetryFilesFiltered(paths, TelemetryFilter{})
}

// SummarizeTelemetryFilesFiltered parses and aggregates JSONL telemetry files matching filter.
func SummarizeTelemetryFilesFiltered(paths []string, filter TelemetryFilter) (TelemetrySummary, error) {
	agg := newTelemetryAggregator()
	agg.files = append(agg.files, paths...)
	agg.filter = filter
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

// CompareTelemetryFiles splits JSONL telemetry files at cutoff (Before: ts < cutoff, After: ts >= cutoff)
// in a single pass, optionally ignoring records older than since when since is non-zero.
func CompareTelemetryFiles(paths []string, cutoff, since time.Time) (TelemetryComparison, error) {
	beforeAgg := newTelemetryAggregator()
	beforeAgg.files = append(beforeAgg.files, paths...)
	afterAgg := newTelemetryAggregator()
	afterAgg.files = append(afterAgg.files, paths...)

	for _, p := range paths {
		f, err := os.Open(p)
		if err != nil {
			return TelemetryComparison{}, err
		}
		sc := bufio.NewScanner(f)
		sc.Buffer(make([]byte, 64*1024), 1024*1024)
		for sc.Scan() {
			line := strings.TrimSpace(sc.Text())
			if line == "" {
				continue
			}
			var rec CallRecord
			if err := json.Unmarshal([]byte(line), &rec); err != nil || rec.Tool == "" {
				beforeAgg.malformedLines++
				continue
			}
			recTime, err := time.Parse(time.RFC3339Nano, rec.TS)
			if err != nil {
				continue
			}
			if !since.IsZero() && recTime.Before(since) {
				continue
			}
			if recTime.Before(cutoff) {
				beforeAgg.addRecord(rec)
			} else {
				afterAgg.addRecord(rec)
			}
		}
		scanErr := sc.Err()
		_ = f.Close()
		if scanErr != nil {
			return TelemetryComparison{}, fmt.Errorf("read %s: %w", p, scanErr)
		}
	}

	before := beforeAgg.finalize()
	after := afterAgg.finalize()

	comp := TelemetryComparison{
		Cutoff:     cutoff.UTC().Format(time.RFC3339),
		Before:     before,
		After:      after,
		ByToolDiff: buildToolTelemetryDeltas(before.ByTool, after.ByTool),
	}
	if !since.IsZero() {
		comp.Since = since.UTC().Format(time.RFC3339)
	}
	return comp, nil
}

func buildToolTelemetryDeltas(before, after []ToolTelemetrySummary) []ToolTelemetryDelta {
	bMap := make(map[string]ToolTelemetrySummary, len(before))
	for _, t := range before {
		bMap[t.Tool] = t
	}
	aMap := make(map[string]ToolTelemetrySummary, len(after))
	for _, t := range after {
		aMap[t.Tool] = t
	}
	seen := make(map[string]struct{}, len(before)+len(after))
	for k := range bMap {
		seen[k] = struct{}{}
	}
	for k := range aMap {
		seen[k] = struct{}{}
	}
	deltas := make([]ToolTelemetryDelta, 0, len(seen))
	for name := range seen {
		b := bMap[name]
		a := aMap[name]
		bErr := roundPct(b.Errors, b.Calls)
		aErr := roundPct(a.Errors, a.Calls)
		bTrunc := roundPct(b.Truncated, b.Calls)
		aTrunc := roundPct(a.Truncated, a.Calls)
		deltas = append(deltas, ToolTelemetryDelta{
			Tool:           name,
			BeforeCalls:    b.Calls,
			AfterCalls:     a.Calls,
			BeforeErrPct:   bErr,
			AfterErrPct:    aErr,
			ErrPctDelta:    round1(aErr - bErr),
			BeforeTruncPct: bTrunc,
			AfterTruncPct:  aTrunc,
			TruncPctDelta:  round1(aTrunc - bTrunc),
		})
	}
	slices.SortFunc(deltas, func(x, y ToolTelemetryDelta) int {
		mx := max(x.BeforeCalls, x.AfterCalls)
		my := max(y.BeforeCalls, y.AfterCalls)
		if mx != my {
			if mx > my {
				return -1
			}
			return 1
		}
		return strings.Compare(x.Tool, y.Tool)
	})
	return deltas
}

func round1(v float64) float64 {
	return math.Round(v*10) / 10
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
	filter         TelemetryFilter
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
	hasFilter := !a.filter.Since.IsZero() || !a.filter.Until.IsZero()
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
		if hasFilter {
			recTime, err := time.Parse(time.RFC3339Nano, rec.TS)
			if err != nil {
				continue
			}
			if !a.filter.Since.IsZero() && recTime.Before(a.filter.Since) {
				continue
			}
			if !a.filter.Until.IsZero() && !recTime.Before(a.filter.Until) {
				continue
			}
		}
		a.addRecord(rec)
	}
	return sc.Err()
}

func (a *telemetryAggregator) addRecord(rec CallRecord) {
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

// FormatTelemetryComparison renders a compact before-vs-after diff report for CLI output.
func FormatTelemetryComparison(c TelemetryComparison) string {
	var b strings.Builder
	if c.Since != "" {
		fmt.Fprintf(&b, "Telemetry Compare (cutoff: %s, since: %s)\n", c.Cutoff, c.Since)
	} else {
		fmt.Fprintf(&b, "Telemetry Compare (cutoff: %s)\n", c.Cutoff)
	}
	fmt.Fprintf(&b, "Before:  %d calls | err %.1f%% | trunc %.1f%% | p50 %s | single-read %.1f%%\n",
		c.Before.TotalCalls, c.Before.AntiPatterns.ErrorRatioPct, c.Before.AntiPatterns.TruncationRatioPct,
		formatDurationUS(c.Before.LatencyP50US), c.Before.AntiPatterns.SingleReadRatioPct)
	errDelta := round1(c.After.AntiPatterns.ErrorRatioPct - c.Before.AntiPatterns.ErrorRatioPct)
	truncDelta := round1(c.After.AntiPatterns.TruncationRatioPct - c.Before.AntiPatterns.TruncationRatioPct)
	singleDelta := round1(c.After.AntiPatterns.SingleReadRatioPct - c.Before.AntiPatterns.SingleReadRatioPct)
	fmt.Fprintf(&b, "After:   %d calls | err %.1f%% (%+.1fpp) | trunc %.1f%% (%+.1fpp) | p50 %s | single-read %.1f%% (%+.1fpp)\n",
		c.After.TotalCalls, c.After.AntiPatterns.ErrorRatioPct, errDelta,
		c.After.AntiPatterns.TruncationRatioPct, truncDelta,
		formatDurationUS(c.After.LatencyP50US), c.After.AntiPatterns.SingleReadRatioPct, singleDelta)

	if len(c.ByToolDiff) > 0 {
		b.WriteString("\nTool                 Before ->  After   Err% (Before -> After)          Trunc% (Before -> After)\n")
		for _, d := range c.ByToolDiff {
			fmt.Fprintf(&b, "%-20s %6d -> %6d  %5.1f%% -> %5.1f%% (%+5.1fpp)   %5.1f%% -> %5.1f%% (%+5.1fpp)\n",
				truncateRunes(d.Tool, 20), d.BeforeCalls, d.AfterCalls,
				d.BeforeErrPct, d.AfterErrPct, d.ErrPctDelta,
				d.BeforeTruncPct, d.AfterTruncPct, d.TruncPctDelta)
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
