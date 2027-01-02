package server

import (
	"encoding/json"
	"fmt"
	"io"
	"sync"
	"time"
)

// DefaultProgressHandoffLimit is safely below Claude web/desktop's 240s hard total timeout.
const DefaultProgressHandoffLimit = 220 * time.Second

// ProgressTokenFromParams extracts `_meta.progressToken` (string or numeric) from JSON-RPC params.
func ProgressTokenFromParams(params json.RawMessage) any {
	if len(params) == 0 {
		return nil
	}
	var env struct {
		Meta struct {
			ProgressToken any `json:"progressToken"`
		} `json:"_meta"`
	}
	if err := json.Unmarshal(params, &env); err != nil {
		return nil
	}
	switch v := env.Meta.ProgressToken.(type) {
	case string:
		if v == "" {
			return nil
		}
		return v
	case float64:
		return v
	default:
		return nil
	}
}

// FormatProgressNotification builds a JSON-RPC 2.0 `notifications/progress` payload.
func FormatProgressNotification(token any, progress, total float64, message string) map[string]any {
	params := map[string]any{
		"progressToken": token,
		"progress":      progress,
	}
	if total > 0 {
		params["total"] = total
	}
	if message != "" {
		params["message"] = message
	}
	return map[string]any{
		"jsonrpc": "2.0",
		"method":  "notifications/progress",
		"params":  params,
	}
}

// ProgressEmitter writes rate-limited SSE progress frames to an HTTP response stream.
type ProgressEmitter struct {
	mu          sync.Mutex
	w           io.Writer
	flush       func()
	token       any
	startedAt   time.Time
	minInterval time.Duration
	lastSent    time.Time
	maxTotal    time.Duration
}

// NewProgressEmitter creates an emitter for token; if token is nil, Emit is a no-op.
func NewProgressEmitter(w io.Writer, flush func(), token any) *ProgressEmitter {
	return &ProgressEmitter{
		w:           w,
		flush:       flush,
		token:       token,
		startedAt:   time.Now(),
		minInterval: 2 * time.Second,
		maxTotal:    DefaultProgressHandoffLimit,
	}
}

// Emit sends a `notifications/progress` SSE frame if token is set and rate-limit allows.
func (e *ProgressEmitter) Emit(progress, total float64, message string) bool {
	if e == nil || e.token == nil || e.w == nil {
		return false
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	now := time.Now()
	if !e.lastSent.IsZero() && now.Sub(e.lastSent) < e.minInterval {
		return false
	}
	payload, err := json.Marshal(FormatProgressNotification(e.token, progress, total, message))
	if err != nil {
		return false
	}
	if _, err := fmt.Fprintf(e.w, "event: message\ndata: %s\n\n", payload); err != nil {
		return false
	}
	if e.flush != nil {
		e.flush()
	}
	e.lastSent = now
	return true
}

// ShouldHandoffToJob reports whether elapsed time is approaching the hard connector timeout
// and the tool should return a background manage_job handle instead of blocking.
func (e *ProgressEmitter) ShouldHandoffToJob(elapsed time.Duration) bool {
	if e == nil {
		return elapsed >= DefaultProgressHandoffLimit
	}
	return elapsed >= e.maxTotal
}
