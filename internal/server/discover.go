package server

import (
	"encoding/json"
	"mcp-gate/internal/config"
	"strings"
)

const (
	MCPStatelessProtocolVersion = "2026-07-28"
	DefaultDiscoverTTLMS        = 300_000
)

// extractMetaClientName reads `_meta["io.modelcontextprotocol/clientInfo"].name`
// from stateless 2026-07-28 JSON-RPC request params.
func extractMetaClientName(params json.RawMessage) string {
	if len(params) == 0 {
		return ""
	}
	var env struct {
		Meta map[string]json.RawMessage `json:"_meta"`
	}
	if err := json.Unmarshal(params, &env); err != nil || len(env.Meta) == 0 {
		return ""
	}
	rawCI, ok := env.Meta["io.modelcontextprotocol/clientInfo"]
	if !ok || len(rawCI) == 0 {
		return ""
	}
	var ci struct {
		Name string `json:"name"`
	}
	if err := json.Unmarshal(rawCI, &ci); err != nil {
		return ""
	}
	return strings.TrimSpace(ci.Name)
}

func (s *Server) buildServerDiscoverResult(clientName string) map[string]any {
	if clientName != "" {
		s.recordMCPClient(clientName, "", MCPStatelessProtocolVersion, "server/discover")
	}
	return map[string]any{
		"protocolVersion": MCPStatelessProtocolVersion,
		"resultType":      "complete",
		"ttlMs":           DefaultDiscoverTTLMS,
		"cacheScope":      "private",
		"capabilities": map[string]any{
			"tools":     map[string]any{"listChanged": true},
			"resources": map[string]any{"listChanged": true},
			"prompts":   map[string]any{"listChanged": true},
		},
		"serverInfo": map[string]any{
			"name":    "mcp-gate",
			"title":   "MCP Gate",
			"version": config.BuildVersion(),
		},
	}
}
