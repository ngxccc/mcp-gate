package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"strings"
)

// TraceContext carries bare W3C Trace Context keys from MCP `_meta` per SEP-414.
type TraceContext struct {
	Traceparent string `json:"traceparent,omitempty"`
	Tracestate  string `json:"tracestate,omitempty"`
	Baggage     string `json:"baggage,omitempty"`
}

type traceCtxKey struct{}

// WithTraceContext attaches a TraceContext to ctx if any field is non-empty.
func WithTraceContext(ctx context.Context, tc TraceContext) context.Context {
	if tc.Traceparent == "" && tc.Tracestate == "" && tc.Baggage == "" {
		return ctx
	}
	return context.WithValue(ctx, traceCtxKey{}, tc)
}

// TraceContextFromCtx retrieves the propagated W3C TraceContext from ctx.
func TraceContextFromCtx(ctx context.Context) TraceContext {
	if tc, ok := ctx.Value(traceCtxKey{}).(TraceContext); ok {
		return tc
	}
	return TraceContext{}
}

// ExtractTraceContext extracts bare `traceparent`, `tracestate`, and `baggage` keys
// from `_meta` in JSON-RPC params (per SEP-414, never prefixed with io.modelcontextprotocol/).
func ExtractTraceContext(params json.RawMessage) TraceContext {
	if len(params) == 0 {
		return TraceContext{}
	}
	var env struct {
		Meta map[string]any `json:"_meta"`
	}
	if err := json.Unmarshal(params, &env); err != nil || len(env.Meta) == 0 {
		return TraceContext{}
	}
	str := func(k string) string {
		if v, ok := env.Meta[k].(string); ok {
			return strings.TrimSpace(v)
		}
		return ""
	}
	return TraceContext{
		Traceparent: str("traceparent"),
		Tracestate:  str("tracestate"),
		Baggage:     str("baggage"),
	}
}

// CIMDMetadata represents an OAuth 2.0 Client ID Metadata Document (MCP 2026-07-28).
type CIMDMetadata struct {
	ClientID     string   `json:"client_id"`
	ClientName   string   `json:"client_name,omitempty"`
	RedirectURIs []string `json:"redirect_uris"`
}

// ValidateCIMDClientID validates that clientID is an HTTPS URL with a host and non-root path.
func ValidateCIMDClientID(clientID string) error {
	u, err := url.Parse(strings.TrimSpace(clientID))
	if err != nil {
		return fmt.Errorf("invalid CIMD client_id URL: %w", err)
	}
	if u.Scheme != "https" {
		return fmt.Errorf("CIMD client_id must use https scheme")
	}
	if u.Host == "" {
		return fmt.Errorf("CIMD client_id must include host")
	}
	if u.Path == "" || u.Path == "/" {
		return fmt.Errorf("CIMD client_id must include a metadata document path")
	}
	if u.Fragment != "" {
		return fmt.Errorf("CIMD client_id must not contain a fragment")
	}
	return nil
}

// ParseCIMDDocument parses and validates a fetched CIMD JSON document against expectedClientID.
func ParseCIMDDocument(raw []byte, expectedClientID string) (CIMDMetadata, error) {
	if err := ValidateCIMDClientID(expectedClientID); err != nil {
		return CIMDMetadata{}, err
	}
	var doc CIMDMetadata
	if err := json.Unmarshal(raw, &doc); err != nil {
		return CIMDMetadata{}, fmt.Errorf("invalid CIMD JSON: %w", err)
	}
	if strings.TrimSpace(doc.ClientID) != strings.TrimSpace(expectedClientID) {
		return CIMDMetadata{}, fmt.Errorf("CIMD client_id mismatch: doc=%q expected=%q", doc.ClientID, expectedClientID)
	}
	if len(doc.RedirectURIs) == 0 {
		return CIMDMetadata{}, fmt.Errorf("CIMD document must declare at least one redirect_uri")
	}
	return doc, nil
}
