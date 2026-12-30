# mcp-gate Routing Rules (OMP)

Prefer `mcp-gate` batched tools to minimize round-trips and keep context tight:

- **Search**: batch into ONE `batch_search` call (`text`, `regex`, `glob`, `fuzzy`, `symbol`, `related`, `git`). Lockfiles and minified/sourcemap files are auto-skipped.
- **Inspect**: use `quick_outline` for structure and `read_slices` (`path:start-end` or `path::Sym1,Sym2`) to pull exact ranges across multiple files in one call.
- **Edit**: batch multi-file hunks into ONE `apply_edits` call (supports `diff: true`, `dryRun: true`, `verify`).
- **Verify**: run parallel test/lint commands in ONE `run_checks` call (`outputMode: "compact"`).
- **Board / Audit**: when `.gate-board/board.db` exists, use `gate_board` (`{"args":["status"]}`, optional `agent`) instead of shell `gate-board`. Batch `cov done --lease tok1,tok2,...`.
- **Direct CLI / Session Snapshot**:
  - `{{BINARY}} snapshot --format text` for a compact project overview.
  - `{{BINARY}} cli <tool> '<json>'` for zero-handshake direct execution in shell sub-tasks.
