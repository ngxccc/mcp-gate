# Testing and Fixtures

## 3-Tier Test Hierarchy

| Tier | Scope | Command |
| :--- | :--- | :--- |
| 1. Unit | Pure logic, security guards, edit engine tiers, schema budgets, mocked external CLIs (`ghExecFunc`) | `go test -race -short -count=1 ./...` |
| 2. Binary E2E | Compiled `mcp-gate` binary over `cli`, `stdio` JSON-RPC, and `snapshot` (`cmd/mcp-gate/e2e_test.go`) | `go test -race -count=1 ./cmd/mcp-gate` |
| 3. Stress and Bench | 2,500-file + 500-noise monorepo stress tests and deterministic baseline benchmarks | `make bench` / `make bench-baseline` |

## Rules

- **Isolation**: Use `t.TempDir()`, `config.NewEphemeralState`, and `newTestRegistry(t)`. Never read or mutate `~/.config/mcp-gate` or real git repos in tests.
- **Determinism**: Inject command runners (e.g., `ghExecFunc`) instead of calling live external APIs. Skip gracefully when optional binaries (`rg`, `ast-grep`, `git`) are absent.
- **Regression rule**: Every bug fix MUST include a targeted test that fails before the fix and passes after.
- **Schema gate**: Any tool addition or schema edit MUST pass both `TestSchemaSizeBudget` and `TestBaselineScenariosDeterministic`.
