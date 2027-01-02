package server

import (
	"context"
	"encoding/json"
	"testing"
)

func TestExtractTraceContextSEP414(t *testing.T) {
	raw := json.RawMessage(`{"name":"gb_task","_meta":{"traceparent":"00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01","tracestate":"vendor=1","baggage":"agent=coder:gemini"}}`)
	tc := ExtractTraceContext(raw)
	if tc.Traceparent == "" || tc.Tracestate != "vendor=1" || tc.Baggage != "agent=coder:gemini" {
		t.Fatalf("unexpected trace context: %+v", tc)
	}
	ctx := WithTraceContext(context.Background(), tc)
	if got := TraceContextFromCtx(ctx); got != tc {
		t.Fatalf("TraceContextFromCtx = %+v, want %+v", got, tc)
	}
}

func TestValidateAndParseCIMD(t *testing.T) {
	cid := "https://client.example.com/oauth/client.json"
	raw := []byte(`{"client_id":"https://client.example.com/oauth/client.json","client_name":"Antigravity","redirect_uris":["http://127.0.0.1:8765/cb"]}`)
	doc, err := ParseCIMDDocument(raw, cid)
	if err != nil {
		t.Fatalf("ParseCIMDDocument: %v", err)
	}
	if doc.ClientName != "Antigravity" || len(doc.RedirectURIs) != 1 {
		t.Fatalf("unexpected CIMD doc: %+v", doc)
	}

	if err := ValidateCIMDClientID("http://insecure.example.com/client.json"); err == nil {
		t.Fatal("expected error for non-https CIMD URL")
	}
	if _, err := ParseCIMDDocument(raw, "https://other.example.com/client.json"); err == nil {
		t.Fatal("expected error for mismatched client_id")
	}
}
