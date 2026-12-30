---
trigger: always_on
---
# mcp-gate Tool Routing & Latency Rules (Antigravity)

Batch multi-file reads, searches, edits, and checks into ONE `mcp-gate_gate` call to cut turns, context tokens, and tool-review latency to `1/N`.

| Task | Required Tool |
| :--- | :--- |
| `1` single small file (`<=200` lines) | Built-in `read_file` |
| `>=2` files (docs/configs/code/tests), symbols (`path::Sym`), line ranges, OR any file `>200` lines | `mcp_mcp-gate_gate_read_slices` (pack ALL files/outlines/ranges into 1 call; bare `"path"` reads L1–200) |
| Structure overview of large/unfamiliar files | `mcp_mcp-gate_gate_quick_outline` (`mode: "skeleton"` for compact signatures) |
| `>=2` searches (or `symbol`, `related`, read-only `git`) | `mcp_mcp-gate_gate_batch_search` (pack ALL same-turn queries into 1 call) |
| `>=2` hunks in one file, `>=2` files, OR any edit + `verify` | `mcp_mcp-gate_gate_apply_edits` (never split into serial `edit_file` calls) |
| `>=2` independent non-interactive checks (`cargo`, `go`, `bun`, `tsc`, `pytest`, `gh`) OR noisy logs | `mcp_mcp-gate_gate_run_checks` (`outputMode: "compact"`, parallel) |
| Inspecting diff/status before commit OR creating Conventional Commits (single or multi-commit split) | `mcp_mcp-gate_gate_git_commit_context` -> `mcp_mcp-gate_gate_git_commit` (`git push` / `gh pr` stay in shell) |
| Any repo with `.gate-board/board.db` (task dispatch, scope locking, coverage, findings, blind audit) | `mcp_mcp-gate_gate_board` (never run bare `gate-board` via `run_command`/`execute_command`) |

## Rules
1. **Direct eager calls, `cwd` & `toolSummary`**: Call `mcp_mcp-gate_gate_*` directly when eager (or `call_mcp_tool` with `ServerName: "mcp-gate_gate"` when lazy). **Always pass explicit `"cwd": "<project-root>"`** so tools target the active project (not the plugin directory), and pass a concise plain `toolSummary` under eager loading. Never fire parallel calls to the same `mcp-gate_gate` tool in one turn—pack them into one batched call.
2. **Batch reads instead of parallel `read_file`**: Whenever reading `>=2` files (even short docs or tests), pack them into ONE `mcp_mcp-gate_gate_read_slices` call (`lineRanges: ["a.ts", "b.ts:10-80", "c.ts::MyFn"]`, optional `outlines: [...]`, raise `maxChars` up to `24000` when reading multiple docs). Bare `"path"` reads L1–200 safely and prints total line count.
3. **Search smart**: Use `type: "symbol"` for definition-first lookup and `type: "related"` for tests + imports + importers. Lockfiles (`package-lock.json`, `Cargo.lock`, `go.sum`, `bun.lock*`) and `*.min.*`/`*.map` are auto-skipped.
4. **Safe batched edits**: Use `apply_edits` for all multi-hunk / multi-file edits (`bestEffort: true` for `>=3` files; `diff: true` when helpful; `verify: "..."` for fast targeted checks). Never fall back to serial `edit_file` unless `apply_edits` rejects malformed args.
5. **Parallel checks**: Prefer `run_checks` over chaining `cmd1 && cmd2 && cmd3` in `run_command` whenever commands are independent (`--raw-shell` is enabled in plugin mode, so shell chains, pipes, and env vars work).
6. **gate-board coordination**: Whenever `.gate-board/board.db` exists (or the user mentions tasks, coverage, or audits), use `mcp_mcp-gate_gate_board` instead of `execute_command`/`run_command`. Batch mutations: use `task split --file plan.json` (1 call), `task finish <id> -- <cmd...>`, and `cov done --lease tok1,tok2,...` (avoid serial per-token calls). When fixing findings, create/claim a `code` task, run `task link-finding`, finish with proof, and run `sync`—never just edit files and stop.
7. **Swarm & shell workers**: Antigravity does not mount MCP/rules/`SessionStart` into `/swarm` workers. Brief workers to call the Go binary directly (~12 ms cold start, zero MCP handshake or cloud review):
   - `{{BINARY}} cli batch_search '{"queries":[{"type":"symbol","pattern":"MySym"}]}'`
   - `{{BINARY}} cli read_slices '{"lineRanges":["src/a.rs","src/b.rs::MySym"]}'`
   - `{{BINARY}} cli quick_outline '{"paths":["src/a.rs"]}'`
   - `{{BINARY}} cli --raw-shell run_checks '{"commands":[{"name":"test","command":"cargo test"}]}'`
   - `{{BINARY}} cli gate_board '{"args":["status"]}'`

## Quick Schemas (`ServerName: "mcp-gate_gate"`)
- `batch_search`: `{"cwd":"/abs/project","queries":[{"type":"text|regex|glob|fuzzy|symbol|related|git","pattern":"...","path?":"","glob?":"","fileType?":"","outputMode?":"content|files_with_matches|count","sortBy?":"path|mtime","contextLines?":0,"maxResults?":40}],"maxChars?":8800}`
- `read_slices`: `{"cwd":"/abs/project","outlines?":["a.go"],"lineRanges?":["a.go","b.go:10-40","c.go::Sym1,Sym2"],"maxChars?":8800}`
- `quick_outline`: `{"cwd":"/abs/project","paths":["a.go"],"mode?":"full|skeleton","maxChars?":8800}`
- `apply_edits`: `{"cwd":"/abs/project","edits":[{"path":"a.go","hunks":[{"target":"...","replacement":"...","startLine?":1,"endLine?":20}],"create?":"...","overwrite?":false}],"dryRun?":false,"bestEffort?":false,"diff?":true,"verify?":"..."}`
- `run_checks`: `{"cwd":"/abs/project","commands":[{"name":"test","command":"go test ./...","timeoutSec?":45}],"concurrency?":4,"outputMode?":"compact|full","maxChars?":8800}`
- `git_commit_context`: `{"cwd":"/abs/project","includeHunks?":true,"recentCount?":10}`
- `git_commit`: `{"cwd":"/abs/project","type":"feat|fix|...","scope?":"...","summary":"...","files?":["a.go"],"hunks?":[{"path":"a.go","indices":[1,2]}],"commits?":[...],"dryRun?":false}`
- `gate_board`: `{"cwd":"/abs/project","args":["status"],"agent?":"coder-1","raw?":false}`
