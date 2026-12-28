# Git Flow and PR Matrix

## Branch and Commit Conventions

- **Branch prefixes**: `feat/<slug>`, `fix/<slug>`, `refactor/<slug>`, `perf/<slug>`, `test/<slug>`, `chore/<slug>`, `docs/<slug>`.
- **Conventional Commits**: `<type>(<scope>): <summary>` (`<= 72` chars, lowercase single-word scope, no trailing period).
- **Linear history (enforced)**: Always merge via `gh pr merge <N> --rebase --delete-branch` (merge commits disabled).
- **Human Audit Protocol**: Present diff summary and verification output before committing/pushing/merging unless the user explicitly approves.

## PR Size Tiers

| Tier | Size | Expectations |
| :--- | :--- | :--- |
| Small | `<= 250` lines | Single focused change, unit test, `make fmt-check && make lint && make test`. |
| Medium | `250–600` lines | Split into atomic logical commits (`feat(tools)` separate from `fix(adapters)`). |
| Large | `> 600` lines | Split into vertical PRs unless introducing a standalone self-contained subsystem. |

## Local Release Hygiene

- Do not edit `README.md` during active feature/fix iterations unless explicitly requested.
- After merging CLI/adapter changes, run `make build` (updates `~/.local/bin/mcp-gate` symlink) and `mcp-gate init agy --force` when templates change.
