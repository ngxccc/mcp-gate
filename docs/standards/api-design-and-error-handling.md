# API Design and Error Handling

`mcp-gate` exposes three interfaces: **MCP JSON-RPC 2.0** (HTTP/SSE and `stdio`), **Local Dashboard REST API** (`/api/*`, localhost-only), and **CLI** (`mcp-gate cli|snapshot|init|telemetry`).

## Wire and Schema Contracts

- **Schema budgets (CI-enforced)**:
  - `full` profile: `<= 12,000 B` (`TestBaselineScenariosDeterministic`) / `<= 12 KB` (`TestSchemaSizeBudget`).
  - `fast` profile: `<= 6 KB` (`TestSchemaSizeBudget`).
- **Inline response budget**: All large tool outputs pass through `applyInlineBudget` (`DefaultInlineBytes`, ~8.8 KB) with actionable `recoveryHint` and optional `spill: true`.
- **Fail-open hooks**: `mcp-gate snapshot --format agy-hook` MUST return valid `{}` within 250 ms on any error/timeout so host startup never stalls.

## Error Handling Rules

- Always wrap underlying errors with `%w` (`errorlint` enforced) and inspect with `errors.Is` / `errors.As`.
- Return actionable, non-leaking error messages (e.g., closest-line snippet on `apply_edits` mismatch, exact flag/method hint on `gh_pr` / `git_worktree`).
- Never expose secret env vars, OAuth tokens, or stack traces in HTTP/MCP error responses.
- Tunneled external requests MUST receive `404` on `/dashboard` and `/api/*`; only `/` (favicon HTML) and authenticated MCP/OAuth endpoints are reachable externally.
