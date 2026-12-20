# ADR-0007: Browser terminal via PTY relay

- Status: Accepted
- Date: 2026-12-09
- Updated: 2026-12-20; bounded graceful reconnect/resume; roles, maintenance/session-expiry closure; per-machine allowlist; Windows ConPTY implemented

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
- **Bounded graceful resume**: the server keeps the session alive for a
  2-minute grace window after the browser WS drops, buffering up to 128 KiB of
  output in memory with byte offsets. On attach the server sends
  `term_ready` with the session ID, a 32-byte random resume token and the grace
  seconds; live `term_data` frames carry their start `offset`. A reconnect or
  page refresh resumes with `?token=...&offset=...` (replay from the offset, or
  the oldest buffered byte after trimming, before live frames; no second
  `term_open`). The dashboard stores the token/session ID in tab-scoped
  `sessionStorage`; same-tab WS drops auto-reconnect with backoff, and after a
  refresh the detail page offers **Resume terminal** only when the stored
  session ID matches the non-secret `terminal_session_id` in the machine view.
- Resume handoff keeps one attachment per session: a new attach closes the old
  attachment without killing the PTY. Explicit Close sends `term_close` when
  the WS is open, otherwise best-effort `POST /api/machines/{id}/terminal/close`
  with the token (idempotent 204); if unreachable, the grace timer ends it.
- Sessions store the owner role/JWT expiry. Maintenance terminates non-admin
  detached and attached terminal sessions (`TerminateNonAdminTerminals`), and a
  detach timer is capped by the owner JWT expiry, so maintenance/expiry cannot
  be bypassed by reconnecting. Agent disconnect, PTY exit, server restart, or
  grace expiry still ends the session. There is no recording and no durable
  resume across restarts.
- **One session per machine**; a second open without the resume token is
  rejected. The machine view exposes `terminal_busy` (and `terminal_session_id`);
  the dashboard disables the action or shows **Resume terminal** / **Terminal
  busy** while a session exists. Starting and ending a session notifies live
  dashboard subscribers.
- **Per-machine terminal allowlist.** Each machine has `terminal_allowed`,
  **false by default** for new machines and for machines loaded from an older
  store. An operator or admin can toggle it from the dashboard
  (`PATCH /api/machines/{id}`), and the terminal endpoint rejects disabled
  machines with 403 before upgrading the WebSocket.
- An `operator` or `admin` may open a shell on an **allowed** machine; `viewer`
  is read-only and receives 403 (ADR-0005). Enabling maintenance mode or session
  expiry closes open terminal WebSockets and sends `term_close` to the agent,
  including detached sessions for non-admin owners.

## Consequences

- No audit trail or session recording (explicitly out of scope).
- Base64 overhead on interactive traffic is acceptable on LAN.
- Memory is bounded: at most 128 KiB replay per active terminal session in
  server memory; no disk writes. A 2-minute grace keeps the machine slot busy
  after an abrupt browser drop until resume, explicit close, or expiry.
- Linux, macOS, and Windows terminal support; Windows requires ConPTY (Windows
  10 1809+) and the agent binary must satisfy Device Guard/signing policy.
- Existing machines become terminal-disabled after the upgrade until an operator
  enables them. This is intentional; the live NanoPi machine is enabled.
- Disabling stops new sessions; an already-open session is not force-closed by
  the server. The dashboard closes its own terminal when the toggle is turned off.
- A race between two clients without a resume token can still reach the server;
  the second WebSocket fails and the terminal pane reports that it may already
  be open. The same token takes over the attachment (old browser WS closes).
- Direct SSH remains available alongside — this does not replace it.

## Alternatives considered

- **Terminal recording on server** — rejected for v1 (storage/CPU/wear).
- **Persistent/durable session resume (server restart or agent reconnect)** —
  requires durable state/PTY reattachment beyond the low-spec in-memory hub;
  rejected in favor of bounded in-memory grace.
- **Live-only disconnect (original v1 behavior)** — rejected after the bounded
  resume slice; a brief network drop or refresh no longer loses the shell.
- **SSH-only** — does not satisfy the integrated-dashboard requirement.
