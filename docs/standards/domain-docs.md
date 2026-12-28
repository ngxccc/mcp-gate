# Domain Docs

Single-context layout:

- **Glossary**: `GLOSSARY.md` at repo root.
- **ADRs**: `docs/adr/000X-<kebab-name>.md`.

## Consumer Rules

1. Read `GLOSSARY.md` and relevant files in `docs/adr/` before modifying domain code, schemas, or transport boundaries.
2. Reuse exact glossary terms (`Workspace`, `Path Jail`, `Allowlist Shell`, `Raw Shell`, `Full Profile`, `Fast Profile`, `Inline Budget`, `Adapter`, `Snapshot`, `State Dir`) in code, issues, PRs, and tests.
3. Never silently override an existing ADR; call out any conflict explicitly in the issue or PR description.
4. Keep `docs/benchmarks/` (`baseline.json`, `baseline.md`) as the performance SSOT; refresh via `make bench-baseline` when changing hot paths.
