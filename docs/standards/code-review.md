# Code Review

## Rule → Enforcer Matrix

Reviewers MUST skip items already enforced by tooling and focus on architecture, invariants, security boundaries, and edge cases.

| Rule | Enforcer | Command / Trigger |
| :--- | :--- | :--- |
| Go formatting and import ordering (`gofmt -s`, `gofumpt`, `goimports`) | `golangci-lint fmt` | `make fmt-check` + CI |
| Static analysis, `%w` wrapping, `errors.As`, `bodyclose`, `gosec`, `ineffassign`, `revive`, `prealloc` | `golangci-lint run` (`.golangci.yml`) | `make lint` + CI |
| Go compiler vet checks | `go vet` | `make vet` + CI |
| Data races and unit/E2E correctness | `go test -race -count=1 ./...` | `make test` + CI |
| Wire schema size budgets (`full <= 12,000 B`, `fast <= 6 KB`) | `TestSchemaSizeBudget`, `TestBaselineScenariosDeterministic` | `make test` + CI |
| Antigravity plugin manifest/hooks strict schema | `agy plugin validate --strict` | Local after adapter changes |
| Single-concept labels/headings in templates and docs (no `and`/`&` joiners) | `ngxccc/engineered-skills/.github/actions/docs-lint@main` | `engineered-cli docs-lint` + CI |
| Cross-platform static binary builds (Linux/Windows amd64) | `make build-linux-amd64`, `make build-windows-amd64` | CI + PR artifact upload |

## Diff Noise Excludes

Skip mechanical review of:
- `docs/benchmarks/baseline.json` (verify via `docs/benchmarks/baseline.md` deltas)
- Generated icon binaries (`internal/dashboard/icon.png`, `favicon.ico` — verify via `gen_icons.go` and `icon.svg`)

## Layer Map

| Package | Responsibility | Allowed Dependencies |
| :--- | :--- | :--- |
| `cmd/mcp-gate` | CLI entrypoints, daemon, `stdio`, `snapshot`, `init`, `telemetry` | `internal/*` |
| `internal/server` | HTTP/SSE/stdio JSON-RPC transport, OAuth, dashboard routing | `config`, `dashboard`, `security`, `tools`, `tunnel` |
| `internal/tools` | MCP tool handlers, edit engine, search/outline, LSP, telemetry | `config`, `security` |
| `internal/security` | Path jail, allowlist shell, SSRF fetch, OAuth/token crypto | stdlib only |
| `internal/config` | XDG state dir, atomic `config.json` persistence, workspaces | stdlib only |
| `internal/adapters` | Embedded `agy`/`omp` templates and installer | stdlib only |
| `internal/snapshot` | Fast fail-open project snapshot generator | stdlib only |
