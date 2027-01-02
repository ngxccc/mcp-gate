package tools

import (
	"encoding/json"
	"testing"
)

func TestDualChannelResultAndOutputSchemas(t *testing.T) {
	// Valid JSON object -> populates BOTH content and structuredContent
	res := DualChannelResult(`{"task_id":"T-1","state":"claimed"}`, false)
	if _, ok := res["content"]; !ok {
		t.Fatal("content must always be present")
	}
	sc, ok := res["structuredContent"].(map[string]any)
	if !ok || sc["task_id"] != "T-1" {
		t.Fatalf("expected structuredContent map with task_id=T-1, got %#v", res["structuredContent"])
	}

	// Plain text -> populates content only, omits structuredContent
	plain := DualChannelResult("PASS fmt-check", false)
	if _, exists := plain["structuredContent"]; exists {
		t.Fatalf("plain text should not set structuredContent: %+v", plain)
	}

	// Error -> never sets structuredContent
	errRes := DualChannelResult(`{"error":"boom"}`, true)
	if _, exists := errRes["structuredContent"]; exists {
		t.Fatalf("error result should not set structuredContent: %+v", errRes)
	}

	// Output schemas stay well under budget (<600 bytes)
	raw, err := json.Marshal(CoreOutputSchemas())
	if err != nil {
		t.Fatal(err)
	}
	if len(raw) > 600 {
		t.Fatalf("CoreOutputSchemas too large (%d bytes > 600)", len(raw))
	}
}
