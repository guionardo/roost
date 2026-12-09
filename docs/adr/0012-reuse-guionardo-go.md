# ADR-0012: Reuse `guionardo/go` — `mid` only

- Status: Accepted
- Date: 2026-12-09

## Context

`github.com/guionardo/go` is a collection of reusable Go libraries. We measured
what each candidate costs when imported into a separate module (dependency count,
build, and armv7 cross-compile):

| Package | Cost | Builds as dep | Verdict |
|---------|------|---------------|---------|
| `mid` | 1 require, 10 go.sum lines, 66 packages, no cgo, armv7 OK | yes | adopt (agent only) |
| `config` | 30 go.sum lines, 233 packages (validator + yaml) | yes | reject for v1 |
| `release` | embeds generated swapper binaries | **no** — `go:embed` pattern missing | reject |
| `flow`, `set`, `path_tools`, `shell_tools`, `time_tools`, `reflect_tools`, `fraction` | — | yes | not needed |

## Decision

Adopt **only `mid`**, and only in the agent. It provides a stable, cross-platform
hardware identifier so a reinstalled or renamed agent can be recognized.

- Server code must not import `guionardo/go`; the server stays dependency-free of
  it (ADR-0001).
- The hardware id is treated as sensitive: hash it (SHA-256) before storing or
  transmitting, since `mid` can expose serial numbers.
- `mid` is best-effort and may return empty (containers, locked-down hosts); the
  agent must tolerate a missing fingerprint.

## Consequences

- Adds one dependency to the module, compiled only into the agent.
- `mid` shells out (`hostnamectl`, `reg`, `system_profiler`); call it once at
  startup and cache the result.
- `config`'s YAML/validator stack is rejected: flags + environment are enough.
- `release` (agent self-update) stays deferred until the swapper embed problem is
  solved by vendoring the generated binaries.

## Alternatives considered

- **Implement machine-id reading inline (~15 lines)** — viable, but `mid` is
  maintained and covers Linux/Windows/macOS consistently.
- **Use `config`** — overkill for a handful of flags; pulls 233 packages.
- **Use `release`** — currently unbuildable as a dependency.
