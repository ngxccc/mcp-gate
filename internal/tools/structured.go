package tools

import (
	"encoding/json"
	"strings"
)

// DualChannelResult builds an MCP tools/call result payload that ALWAYS populates
// text `content` (preventing Cursor's silent-drop bug when content is empty) and
// mirrors parsed JSON into `structuredContent` when text is valid JSON.
func DualChannelResult(text string, isError bool) map[string]any {
	res := map[string]any{
		"content": []map[string]any{{"type": "text", "text": text}},
		"isError": isError,
	}
	if isError {
		return res
	}
	trimmed := strings.TrimSpace(text)
	if len(trimmed) > 0 && (trimmed[0] == '{' || trimmed[0] == '[') {
		var parsed any
		if err := json.Unmarshal([]byte(trimmed), &parsed); err == nil && parsed != nil {
			res["structuredContent"] = parsed
		}
	}
	return res
}

// CoreOutputSchemas returns concise JSON Schema 2020-12 outputSchema definitions
// for core state-handle tools while keeping total byte overhead minimal for the
// 13 KB tools/list schema budget.
func CoreOutputSchemas() map[string]map[string]any {
	return map[string]map[string]any{
		"gb_task": {
			"type": "object",
			"properties": map[string]any{
				"task_id":     map[string]any{"type": "string"},
				"id":          map[string]any{"type": "string"},
				"state":       map[string]any{"type": "string"},
				"lease_token": map[string]any{"type": "string"},
			},
		},
		"manage_job": {
			"type": "object",
			"properties": map[string]any{
				"id":     map[string]any{"type": "string"},
				"status": map[string]any{"type": "string"},
			},
		},
		"git_commit": {
			"type": "object",
			"properties": map[string]any{
				"commitHash": map[string]any{"type": "string"},
				"committed":  map[string]any{"type": "boolean"},
			},
		},
	}
}
