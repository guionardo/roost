# ADR-0007: Browser terminal via PTY relay, live-only

- Status: Accepted
- Date: 2026-12-09
- Updated: 2026-12-15; roles, maintenance/session-expiry closure; per-machine allowlist; Windows ConPTY implemented

## Context

A core v1 feature is an integrated remote terminal. The agent runs on Linux,
Windows and macOS; the browser needs an interactive shell over the existing WSS
channel.

## Decision

- The dashboard opens a dedicated WS to the server for a terminal session.
- The server forwards `term_open` to the agent; the agent spawns a shell on a
  PTY (`creack/pty` on Linux and macOS). Windows uses **ConPTY** through
  `golang.org/x/sys/windows` (`CreatePseudoConsole`, `ResizePseudoConsole`,
  `ClosePseudoConsole`) and runs `%COMSPEC%` (Windows 10 1809+).
- I/O is relayed as base64 `term_data` frames both ways; resizes are forwarded.
- **Live only**: no recording, no reconnect/resume. Closing either side tears
  the session down.
- **One session per machine** in v1; a second open is rejected. The machine view
  exposes `terminal_busy`; the dashboard disables the action and shows
  **Terminal busy** while a session exists. Starting and ending a session
  notifies live dashboard subscribers.
- **Per-machine terminal allowlist.** Each machine has `terminal_allowed`,
  **false by default** for new machines and for machines loaded from an older
  store. An operator or admin can toggle it from the dashboard
  (`PATCH /api/machines/{id}`), and the terminal endpoint rejects disabled
  machines with 403 before upgrading the WebSocket.
- An `operator` or `admin` may open a shell on an **allowed** machine; `viewer`
  is read-only and receives 403 (ADR-0005). Enabling maintenance mode or session
  expiry closes open terminal WebSockets and sends `term_close` to the agent.

## Consequences

- No audit trail or session recording (explicitly out of scope).
- Base64 overhead on interactive traffic is acceptable on LAN.
- Linux, macOS, and Windows terminal support; Windows requires ConPTY (Windows
  10 1809+) and the agent binary must satisfy Device Guard/signing policy.
- Existing machines become terminal-disabled after the upgrade until an operator
  enables them. This is intentional; the live NanoPi machine is enabled.
- Disabling stops new sessions; an already-open session is not force-closed by
  the server. The dashboard closes its own terminal when the toggle is turned off.
- A race between two clients can still reach the server; the second WebSocket
  fails and the terminal pane reports that it may already be open.
- Direct SSH remains available alongside — this does not replace it.

## Alternatives considered

- **Terminal recording on server** — rejected for v1 (storage/CPU/wear).
- **Session resume across reconnects** — extra state; deferred.
- **SSH-only** — does not satisfy the integrated-dashboard requirement.
