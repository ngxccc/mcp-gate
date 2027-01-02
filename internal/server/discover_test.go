package server

import (
	"encoding/json"
	"testing"
)

func TestExtractMetaClientName(t *testing.T) {
	raw := json.RawMessage(`{"name":"gb_task","_meta":{"io.modelcontextprotocol/clientInfo":{"name":"OpenCode","version":"1.2"}}}`)
	if got := extractMetaClientName(raw); got != "OpenCode" {
		t.Fatalf("extractMetaClientName = %q, want OpenCode", got)
	}
	if got := extractMetaClientName(json.RawMessage(`{"name":"gb_task"}`)); got != "" {
		t.Fatalf("expected empty client name when _meta absent, got %q", got)
	}
}

func TestBuildServerDiscoverResult(t *testing.T) {
	s := &Server{
		mcpClients:     make(map[string]mcpClientInfo),
		sessionClients: make(map[string]string),
	}
	res := s.buildServerDiscoverResult("claude-code")
	if res["protocolVersion"] != MCPStatelessProtocolVersion {
		t.Fatalf("unexpected protocolVersion: %v", res["protocolVersion"])
	}
	if res["resultType"] != "complete" || res["cacheScope"] != "private" {
		t.Fatalf("unexpected discover metadata: %+v", res)
	}
	if ttl, ok := res["ttlMs"].(int); !ok || ttl != DefaultDiscoverTTLMS {
		t.Fatalf("unexpected ttlMs: %v", res["ttlMs"])
	}
}
