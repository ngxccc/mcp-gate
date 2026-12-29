# Security

## Non-Negotiable Invariants

1. **Path Jail (`internal/security/jail.go`)**: Resolve symlinks (`filepath.EvalSymlinks`) before containment checks in `ResolveInProject`. Remote HTTP/SSE sessions MUST stay jailed to registered workspaces; `--allow-any-cwd` is strictly opt-in for trusted local `stdio` plugins.
2. **Shell Policy (`internal/security/shell.go`)**:
   - Default to **Allowlist Shell** (bare executable name, direct `exec.CommandContext`, no `/bin/sh -c`).
   - Block `.git` internal writes unless Raw Shell is explicitly enabled (`AssertNotGitInternal`).
   - Scrub sensitive environment variables (`scrubbedEnv`) before spawning child processes.
3. **Flag Injection Prevention**: Validate user-supplied git/gh refs (`branch`, `base`, `head`, `pathspec`) so values starting with `-` are rejected before `exec.CommandContext`.
4. **Constant-Time Auth (`internal/security/auth.go`)**: Compare bearer tokens and OAuth secrets using `crypto/subtle.ConstantTimeCompare` (`SafeEqual`). Generate tokens with `crypto/rand`.
5. **SSRF Defense (`internal/security/fetch.go`)**: `fetch_url` enforces `https://` only, fail-closed DNS resolution, private/loopback IP blocking, IP pinning, redirect validation, and a 300 KB body cap.
6. **Admin Surface Isolation**: `/dashboard` and `/api/*` reject non-loopback / tunneled traffic with `404` by default. When opt-in `--remote-dashboard` (`remoteDashboard: true`) is enabled, remote `/dashboard` accepts Passkey (`internal/server/passkey.go`, WebAuthn), Dashboard Password (`internal/security/password.go`, `scrypt` hashed), or MCP token fallback (constant-time comparison, per-IP brute-force rate limiting, 7-day `HttpOnly; Secure; SameSite=Strict` session cookie), while `/api/*` still requires `X-MCP-Gate-Admin` for CSRF defense.
