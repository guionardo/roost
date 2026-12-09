# ADR-0001: Single Go module, two binaries

- Status: Accepted
- Date: 2026-12-09

## Context

The system ships two programs: a central `roost` server and a lightweight
`roost-agent` for Linux, Windows and macOS. They share the wire protocol and some
data types, but only the agent needs OS collectors (CPU/mem/disk/process, PTY)
that the server must never link — the server targets a 512 MB ARMv7 board.

## Decision

One Go module (`github.com/guionardo/roost`) with two entrypoints:

- `cmd/server` — control plane, WSS hub, dashboard, terminal relay.
- `cmd/agent` — collectors, heartbeat, PTY, outbound WSS client.
- `internal/` — shared code (`protocol`); server-only and agent-only packages are
  kept separate so importing the server never pulls collector/PTY deps.

## Consequences

- `go build ./cmd/server` produces a binary free of gopsutil and pty code.
- One `go test ./...` covers both.
- Package boundaries must be respected manually; a stray import in server code
  that reaches `internal/agent/*` would bloat the server binary.

## Alternatives considered

- **`go.work` multi-module** — cleaner isolation, but versioning and build
  overhead not justified for two binaries in one repo.
- **Separate repositories** — unnecessary coordination cost.
