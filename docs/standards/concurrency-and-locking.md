# Concurrency and Locking

## Core Rules

- **Release locks before I/O**: Never hold `sync.Mutex` or `sync.RWMutex` across subprocess execution (`exec.CommandContext`), filesystem I/O, network calls, or channel waits. Snapshot state under lock (`cfg.Snapshot()`), release, then perform I/O.
- **Race-free by default**: Every PR MUST pass `go test -race -count=1 ./...`.
- **Context propagation**: Honor `ctx.Done()` and `notifications/cancelled` in all tool handlers, subprocesses (`exec.CommandContext`), and HTTP requests (`http.NewRequestWithContext`).
- **Bounded async telemetry**: `TelemetryLogger` uses a non-blocking bounded channel (drop on overflow, never block tool calls) and flushes cleanly via `CloseTelemetry(ctx)`.
- **Atomic file writes**: Persist `config.json` and `oauth-store.json` via temp-file + `os.Rename` to prevent partial/corrupted state on crash.
- **No goroutine leaks**: Every spawned goroutine (`stdio` request worker, `manage_job`, LSP client, telemetry writer) must have an explicit shutdown path tied to `context.Context` or `Close()`.
