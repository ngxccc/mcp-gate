# Glossary

Shared domain vocabulary for `mcp-gate` (`github.com/ngxccc/mcp-gate`). Use these exact terms in code, issues, ADRs, and tests.

| Term | Definition | Avoid |
| :--- | :--- | :--- |
| **Workspace** | A named project root directory registered in `config.json` (or bound dynamically via `--allow-any-cwd` in local `stdio` mode). | repo root, project slot |
| **Path Jail** | Symlink-resolving containment check (`security.ResolveInProject`) preventing file reads/writes outside the active workspace. | sandbox, chroot |
| **Allowlist Shell** | Default shell execution mode (`security.ValidateAllowlistCommand`) running bare allowlisted executables directly without `/bin/sh -c`. | safe shell |
| **Raw Shell** | Opt-in shell mode (`--raw-shell` / dashboard toggle) allowing shell operators (`&&`, `|`, env vars) in trusted local contexts. | unsafe shell |
| **Full Profile** | Complete MCP toolset (`--profile full`) exposed to remote HTTP/SSE clients (Gemini Web); subject to a 12,000 B wire schema budget. | default mode |
| **Fast Profile** | Compact 8-tool set (`--profile fast`) for local coding agents (`agy`, `omp`) that already have built-in single-file tools; 6 KB schema budget. | lite mode |
| **Inline Budget** | Per-tool inline response byte cap (`DefaultInlineBytes`, ~8.8 KB) with optional `spill` to a temp file and recovery hints. | output limit |
| **Adapter** | Generated host integration package (`mcp-gate init <agy\|omp>`) containing plugin manifest, `mcp_config.json`, hooks, and routing rules. | extension, wrapper |
| **Snapshot** | Compact project context block emitted by `mcp-gate snapshot` (`--format text\|agy-hook`, 250 ms fail-open `{}`) on `SessionStart`. | repo summary |
| **State Dir** | XDG configuration/runtime directory (`$XDG_CONFIG_HOME/mcp-gate` or `~/.config/mcp-gate`) holding `config.json`, `token`, PID/log, OAuth store, and `telemetry.jsonl`. | home dir, dotdir |
