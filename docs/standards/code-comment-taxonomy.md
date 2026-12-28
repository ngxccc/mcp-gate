# Code Comment Taxonomy

English-only, 4-tier comment policy:

| Tier | Format | Purpose |
| :--- | :--- | :--- |
| 1. Exported API | `// FuncName ...` (`godoc`) | Contract, invariants, and side effects of exported types/functions. |
| 2. Rationale | `// WHY: <reason>` | Non-obvious invariants, security constraints, CSP/protocol quirks, or ordering rules. |
| 3. Actionable TODO | `// TODO(#<issue>): <action>` | Deferred work tied to a tracked GitHub issue or explicit context. Bare `TODO` banned. |
| 4. Linter Directive | `//nolint:<linter> // <reason>` | Must specify exact linter name and justification (`nolintlint` enforced). |

## Bans

- Never echo obvious code mechanics (`// increment counter`, `// return error`).
- Never leave commented-out dead code or debug `fmt.Println` calls.
- Never paste secrets, tokens, or real local credentials in comments or test fixtures.
