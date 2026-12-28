---
trigger: always_on
---
# mcp-gate Tool Routing & Latency Rules (Antigravity)

Built-in `read_file` runs locally with **0** cloud review (~7 ms, up to 800 lines), while MCP tools, `edit_file`, `write_file`, and shell commands go through serial cloud `sir_flash_lite` review (~1.1–1.5 s each). Batching N ops into ONE `mcp-gate_gate` call cuts review latency and tool calls to `1/N`.

| Task | Required Tool |
| :--- | :--- |
| `1–2` small files `<=800` lines or already-known narrow ranges | Built-in `read_file` (parallel) |
| Single unknown file `>800` lines OR `>=3` unknown files | `mcp_mcp-gate_gate_quick_outline` (or `read_slices` with `path::Sym1,Sym2`) |
| `>=2` searches (`text`, `regex`, `glob`, `fuzzy`, `symbol`, `related`, read-only `git`) | `mcp_mcp-gate_gate_batch_search` (pack ALL same-turn queries into 1 call) |
| `>=2` hunks in one file, `>=2` files, OR any edit + `verify` | `mcp_mcp-gate_gate_apply_edits` (never split into serial `edit_file` calls) |
| `>=2` independent non-interactive checks (`cargo`, `go`, `bun`, `tsc`, `pytest`, `gh`) OR noisy logs | `mcp_mcp-gate_gate_run_checks` (`outputMode: "compact"`, parallel) |

## Rules
1. **Direct eager calls, `cwd` & `toolSummary`**: Call `mcp_mcp-gate_gate_*` directly when eager (or `call_mcp_tool` with `ServerName: "mcp-gate_gate"` when lazy). **Always pass explicit `"cwd": "<project-root>"`** so tools target the active project (not the plugin directory), and pass a concise plain `toolSummary` under eager loading. Avoid firing 2 parallel calls to the same `mcp-gate_gate` tool in one turn—pack them into one batched call instead.
2. **Search smart**: Use `type: "symbol"` for definition-first lookup and `type: "related"` for tests + imports + importers. Lockfiles (`package-lock.json`, `Cargo.lock`, `go.sum`, `bun.lock*`) and `*.min.*`/`*.map` are auto-skipped.
3. **Safe batched edits**: Use `apply_edits` for all multi-hunk / multi-file edits (`bestEffort: true` for `>=3` files; `diff: true` when helpful; `verify: "..."` for fast targeted checks). Never fall back to serial `edit_file` unless `apply_edits` rejects malformed args.
4. **Parallel checks**: Prefer `run_checks` over chaining `cmd1 && cmd2 && cmd3` in `run_command` whenever commands are independent (`--raw-shell` is enabled in plugin mode, so shell chains, pipes, and env vars work).
5. **Swarm & shell workers**: Antigravity does not mount MCP/rules/`SessionStart` into `/swarm` workers. Brief workers to call the Go binary directly (~12 ms cold start, zero MCP handshake or cloud review):
   - `{{BINARY}} cli batch_search '{"queries":[{"type":"symbol","pattern":"MySym"}]}'`
   - `{{BINARY}} cli read_slices '{"lineRanges":["src/a.rs::MySym"]}'`
   - `{{BINARY}} cli quick_outline '{"paths":["src/a.rs"]}'`
   - `{{BINARY}} cli --raw-shell run_checks '{"commands":[{"name":"test","command":"cargo test"}]}'`

## Quick Schemas (`ServerName: "mcp-gate_gate"`)
- `batch_search`: `{"cwd":"/abs/project","queries":[{"type":"text|regex|glob|fuzzy|symbol|related|git","pattern":"...","path?":"","glob?":"","fileType?":"","outputMode?":"content|files_with_matches|count","sortBy?":"path|mtime","contextLines?":0,"maxResults?":40}],"maxChars?":8800}`
- `read_slices`: `{"cwd":"/abs/project","outlines?":["a.go"],"lineRanges?":["a.go:10-40","b.go::Sym1,Sym2"],"maxChars?":8800}`
- `quick_outline`: `{"cwd":"/abs/project","paths":["a.go"],"mode?":"full|skeleton","maxChars?":8800}`
- `apply_edits`: `{"cwd":"/abs/project","edits":[{"path":"a.go","hunks":[{"target":"...","replacement":"...","startLine?":1,"endLine?":20}],"create?":"...","overwrite?":false}],"dryRun?":false,"bestEffort?":false,"diff?":true,"verify?":"..."}`
- `run_checks`: `{"cwd":"/abs/project","commands":[{"name":"test","command":"go test ./...","timeoutSec?":45}],"concurrency?":4,"outputMode?":"compact|full","maxChars?":8800}`
