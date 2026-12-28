package tools

import (
	"context"
	"encoding/json"

	"mcp-gate/internal/security"
)

func (r *Registry) networkTools() []ToolDef {
	return []ToolDef{
		{
			Name:        "fetch_url",
			Description: "Fetch a public https:// URL (SSRF-safe, max 300 KB).",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"url": map[string]any{"type": "string"},
				},
				"required": []string{"url"},
			},
			ReadOnly:    true,
			OpenWorld:   true,
			NoWorkspace: true,
			Run: func(ctx context.Context, raw json.RawMessage) (string, error) {
				a, err := decodeArgs[struct {
					URL string `json:"url"`
				}](raw)
				if err != nil {
					return "", err
				}
				return security.FetchHTTPS(ctx, a.URL)
			},
		},
	}
}
