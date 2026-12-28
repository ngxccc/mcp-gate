---
trigger: always_on
---
# mcp-gate Routing Rules (Antigravity)

Use `mcp-gate` proactively to cut tool calls, context bloat, and latency.

## Tool Routing
- **Single small file read**: prefer built-in `read_file` (~7 ms, 0 cloud review).
- **Multi-file reads, symbol lookups, or slices**: batch into ONE `mcp-gate` `read_slices` call (`lineRanges: ["a.go:1-60", "b.go::Foo,Bar"]`, `outlines: ["c.go"]`).
- **Search**: batch multiple queries into ONE `batch_search` call. Use `type: "symbol"` (definitions first), `type: "related"` (tests + imports + importers), or `text`/`regex`/`glob`/`fuzzy`/`git`. Lockfiles and `*.min.*`/`*.map` are auto-skipped.
- **Structure**: use `quick_outline` (`mode: "full"` or `"skeleton"`) before reading large files.
- **Edits**: batch all hunks across files into ONE `apply_edits` call (`dryRun: true` or `verify: "go test ./..."` when helpful).
- **Checks**: run independent lint/vet/test commands in parallel via ONE `run_checks` call (`outputMode: "compact"`).
- **Git commits**: inspect with `git_commit_context`, commit atomically with `git_commit`.

## `/swarm` & Shell Workers
When running inside `/swarm` or shell-only sub-tasks without MCP attached, invoke tools directly (~12 ms cold start, zero MCP handshake or cloud review):
```bash
{{BINARY}} cli batch_search '{"queries":[{"type":"symbol","pattern":"MySymbol"}]}'
{{BINARY}} cli read_slices '{"lineRanges":["pkg/a.go::MySymbol"]}'
{{BINARY}} cli quick_outline '{"paths":["pkg/a.go"]}'
{{BINARY}} cli --shell run_checks '{"commands":[{"name":"test","command":"go test ./..."}]}'
```

## Quick Schemas
- `batch_search`: `{"queries":[{"type":"text|regex|glob|fuzzy|symbol|related|git","pattern":"...","path?":"","fileType?":"","outputMode?":"content|files_with_matches|count"}]}`
- `read_slices`: `{"outlines?":["a.go"],"lineRanges?":["a.go:10-40","b.go::Sym1,Sym2"]}`
- `quick_outline`: `{"paths":["a.go"],"mode?":"full|skeleton"}`
- `apply_edits`: `{"edits":[{"path":"a.go","hunks":[{"target":"...","replacement":"...","startLine?":1}]}],"diff?":true,"verify?":"..."}`
- `run_checks`: `{"commands":[{"name":"test","command":"go test ./..."}],"outputMode?":"compact|full"}`
