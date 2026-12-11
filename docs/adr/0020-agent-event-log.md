# ADR-0020: Agent event log with size rotation and on-demand retrieval

- Status: Accepted
- Date: 2026-12-10
- Implemented: 2026-12-10 in `v0.0.20-test`

## Context

Agents currently log to stderr, which the service manager may capture but the
dashboard cannot read. Operators need local evidence for lifecycle and update
events — start/stop, reconnects, update checks/transitions, commands received
from the server, and errors — without storing terminal contents or file data.
Logs must survive agent updates and be retrievable on demand without opening a
terminal or exposing arbitrary files.

The agent runs as an existing non-root user (fallback `roost-agent`), so it
cannot rely on writing to a system log directory. The server remains unable to
dial agents (ADR-0002), so retrieval must use the existing authenticated agent
WebSocket.

## Decision

### Content and format

- Write **structured JSONL** with `ts`, `level`, `event`, `msg`, and small
  metadata fields. Use `log/slog` with a JSON handler and a rotating writer.
- Log:
  - agent start/stop, version, OS/arch, and server URL (never the token);
  - connect, disconnect, and reconnect backoff;
  - update check source (startup/timer/server), manifest version/sequence,
    up-to-date/updating/failed transitions, download/verify/replace errors;
  - server command type and request ID — not terminal bytes, file contents, or
    command payloads that may contain sensitive data;
  - terminal session open/close, not terminal I/O;
  - errors from dialing, collectors, and update operations.
- Do **not** log heartbeats or every metrics sample. Never log tokens,
  passwords, authorization headers, terminal contents, or file contents.
- Keep messages short and fields bounded; do not dump raw command payloads.

### Storage and rotation

- Store logs in the service user's state directory, outside the binary directory
  so self-update does not erase them:
  - Linux: `$XDG_STATE_HOME/roost-agent/agent.log` (default
    `~/.local/state/roost-agent/agent.log`); the fallback system account resolves
    under its home (`/var/lib/roost-agent/.local/state/roost-agent/agent.log`);
  - macOS: `~/Library/Logs/Roost/agent.log`;
  - Windows: `C:\ProgramData\Roost\logs\agent.log`.
- The installer writes an explicit `-log-file`/`ROOST_LOG_FILE` path; the agent
  never accepts a path from the server. Directory mode `0700`, file `0600`,
  owned by the service user.
- Rotate by size with defaults **2 MiB per file and 3 backups** (8 MiB total).
  `-log-max-size` and `-log-backups` override them. Rotation renames the current
  file to `.1`, shifts `.1`→`.2`→`.3`, deletes the oldest, and opens a fresh
  file. Rotate on startup if the current file is oversized.
- One writer mutex; write complete lines. Size is the only rotation trigger;
  there is no time-based retention in this version.

### Retrieval

- Add a `get_logs` server command carrying `{max_bytes}` and an envelope ID. The
  agent reads only its configured log files, returns at most the requested tail
  from the oldest available rotated file through the current file, and replies
  with `{content, truncated, size}`.
- Hard-cap the response (target 64 KiB tail, maximum 256 KiB) and report
  truncation. Do not allow arbitrary paths, directory listing, or file writes.
- Add authenticated `GET /api/machines/{id}/logs?max_bytes=...` on the server.
  Offline agents return 409; a missing reply returns 504.
- The machine detail page gets a **Logs** card/modal with a monospace scroll
  area and Refresh. This version uses snapshots, not live follow.
- Older agents that do not implement `get_logs` are reported as unsupported
  until updated; the server times out or returns 501 rather than reading local
  server files.

## Consequences

- Each agent has a bounded 8 MiB log budget. Event-only logging avoids
  heartbeat/metrics noise and eMMC wear on the NanoPi.
- Rotation can discard the oldest events; retrieval may report truncation.
- JSONL is machine-readable but less pleasant raw; the viewer displays it as
  text and may parse fields later.
- The feature is intentionally not a full audit trail: terminal/file contents
  and secrets are excluded, and logs are unavailable while the agent is offline.
- No server-side log storage or indexing; the log remains on the host.
- A per-machine log allowlist can be added later if logs are considered too
  sensitive for every authenticated dashboard user; this ADR keeps them
  authenticated-only.

## Alternatives considered

- **systemd journal / Windows Event Log / macOS unified log** — platform-specific
  and the server cannot query them uniformly; rotation and retention differ.
- **A third-party rotating-log library** — no new dependency for a small writer.
- **Plain text** — easier to read raw, but harder to filter and render safely.
- **Continuous log streaming** — more protocol, bandwidth, and lifecycle state;
  tail snapshots cover the requested workflow.
- **Server-side log storage** — duplicates host logs, adds disk use, and loses
  data when the agent is offline anyway.
