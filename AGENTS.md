# mcp-gate Agent Instructions

Go 1.24 pure-stdlib MCP server (`cmd/mcp-gate`, `internal/*`) serving Gemini Web (HTTP/SSE tunnel), Antigravity (`agy` stdio plugin + `/swarm` CLI), and `omp`.

## Key Commands

- `make fmt` / `make fmt-check` — Format / verify formatting (`gofmt -s`, `gofumpt`, `goimports`).
- `make lint` — Run strict `golangci-lint` v2 checks (`.golangci.yml`).
- `make vet` / `make test` — Run `go vet ./...` and `go test -race -count=1 ./...`.
- `make build` — Build `bin/mcp-gate` (`~/.local/bin/mcp-gate` symlink).
- `make bench` / `make bench-baseline` — Run or refresh `docs/benchmarks/baseline.{json,md}`.

## Engineering Standards

MUST read the corresponding standard file under `docs/standards/` before modifying related code or tests:

- **Issue tracking and tickets** → `docs/standards/issue-tracker.md`
- **Domain glossary and ADRs** → `docs/standards/domain-docs.md`
- **Comments and docstrings** → `docs/standards/code-comment-taxonomy.md`
- **MCP, HTTP, and CLI error contracts** → `docs/standards/api-design-and-error-handling.md`
- **Locks, race conditions, and concurrency** → `docs/standards/concurrency-and-locking.md`
- **Tests, benchmarks, and fixtures** → `docs/standards/testing-and-fixtures.md`
- **Auth, path jail, shell policy, and SSRF** → `docs/standards/security-and-cryptography.md`
- **Branches, commits, and PRs** → `docs/standards/git-flow-and-pr-matrix.md`
- **Reviewing a branch, diff, or PR** → `docs/standards/code-review.md`
