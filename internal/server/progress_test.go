package server

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestProgressTokenAndEmitter(t *testing.T) {
	tok := ProgressTokenFromParams(json.RawMessage(`{"name":"run_checks","_meta":{"progressToken":"tok-42"}}`))
	if tok != "tok-42" {
		t.Fatalf("expected tok-42, got %v", tok)
	}
	if nilTok := ProgressTokenFromParams(json.RawMessage(`{"name":"run_checks"}`)); nilTok != nil {
		t.Fatalf("expected nil token, got %v", nilTok)
	}

	var buf bytes.Buffer
	flushed := 0
	em := NewProgressEmitter(&buf, func() { flushed++ }, tok)
	em.minInterval = 0

	if !em.Emit(1, 4, "running lint") {
		t.Fatal("expected first Emit to succeed")
	}
	if flushed != 1 {
		t.Fatalf("expected 1 flush, got %d", flushed)
	}
	if !strings.Contains(buf.String(), `"method":"notifications/progress"`) || !strings.Contains(buf.String(), `"progressToken":"tok-42"`) {
		t.Fatalf("unexpected SSE frame: %s", buf.String())
	}
	if em.ShouldHandoffToJob(100 * time.Second) {
		t.Fatal("should not hand off at 100s")
	}
	if !em.ShouldHandoffToJob(225 * time.Second) {
		t.Fatal("expected handoff at 225s (<240s hard limit)")
	}
}
