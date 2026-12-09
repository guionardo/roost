# ADR-0007: Browser terminal via PTY relay, live-only

- Status: Accepted
- Date: 2026-12-09

## Context

A core v1 feature is an integrated remote terminal. The agent runs on Linux,
Windows and macOS; the browser needs an interactive shell over the existing WSS
channel.

## Decision

- The dashboard opens a dedicated WS to the server for a terminal session.
- The server forwards `term_open` to the agent; the agent spawns a shell on a
  PTY (`creack/pty` on Linux and macOS). **Windows ConPTY is deferred to v1.1** —
  Windows agents still report metrics/processes, but terminal is unsupported in v1.
- I/O is relayed as base64 `term_data` frames both ways; resizes are forwarded.
- **Live only**: no recording, no reconnect/resume. Closing either side tears
  the session down.
- **One session per machine** in v1; a second open is rejected.
- **Any authenticated dashboard user** may open a shell on any machine. A
  per-machine allowlist is deferred; this is a documented risk (ADR-0005).

## Consequences

- No audit trail or session recording (explicitly out of scope).
- Base64 overhead on interactive traffic is acceptable on LAN.
- Linux and macOS terminal in v1; Windows waits on ConPTY work.
- Direct SSH remains available alongside — this does not replace it.

## Alternatives considered

- **Terminal recording on server** — rejected for v1 (storage/CPU/wear).
- **Session resume across reconnects** — extra state; deferred.
- **SSH-only** — does not satisfy the integrated-dashboard requirement.
