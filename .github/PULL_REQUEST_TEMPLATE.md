## Summary

<!-- Concise explanation of what this PR changes and why -->

## Context

- Resolves: # <!-- or None -->

## Changes

- <!-- Key code, config, or contract changes -->

## Verification

- `make fmt-check`
- `make lint`
- `go vet ./...`
- `go test -race -count=1 ./...`
- `make build`

## Risk

- **Door:** two-way | one-way
- **Blast Radius:** <!-- Affected packages, transports, or adapters -->
- **Rollback:** <!-- Revert commit -->

## Checklist

- [ ] `make fmt-check`, `make lint`, and `make test` pass locally.
- [ ] Full/fast wire schema budgets pass (`TestSchemaSizeBudget`, `TestBaselineScenariosDeterministic`).
- [ ] No secrets, tokens, or generated binaries are committed.
- [ ] New behavior has unit/E2E tests; bug fixes include a regression test.
- [ ] `GLOSSARY.md` or `docs/adr/` updated if introducing new domain terms or architecture decisions.
