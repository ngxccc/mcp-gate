# Issue Tracker (`ngxccc/mcp-gate`)

Issues and specifications are managed via **GitHub Issues** (`gh` CLI).

## CLI Conventions

| Operation | Command | Notes |
| :--- | :--- | :--- |
| Create | `gh issue create --title "..." --body-file -` | Pass Markdown via stdin to avoid `\n` escaping bugs. |
| View | `gh issue view <n> --json number,title,body,labels,comments` | Reads body, labels, and comments. |
| List | `gh issue list --state open --json number,title,labels` | Filter open tickets by label. |
| Label | `gh issue edit <n> --add-label "<name>"` | Apply triage or type labels. |
| Close | `gh issue comment <n> --body "..."` then `gh issue close <n>` | Post resolution before closing. |

**PRs as a request surface: no.** External PRs are reviewed directly against repo standards and schema budgets.

## Triage Label Vocabulary

| Label | Meaning |
| :--- | :--- |
| `needs-triage` | New issue or PR awaiting initial categorization. |
| `needs-info` | Blocked waiting on reproduction steps or clarification. |
| `ready-for-agent` | Spec and acceptance criteria are complete for agent execution. |
| `ready-for-human` | Requires human architectural decision, security review, or approval. |
| `wontfix` | Explicitly out of scope, superseded, or rejected. |

## Templates

- Issue forms: `.github/ISSUE_TEMPLATE/{task,bug_report,feature_request,sub_issue,config}.yml`
- PR template: `.github/PULL_REQUEST_TEMPLATE.md`
