# ADR-0010: Best-effort user activity detection

- Status: Accepted — idle-time detection implemented; foreground process deferred
- Date: 2026-12-09
- Updated: 2026-12-16

## Context

The spec distinguishes "machine online" from "user active" (idle time and
foreground process). These are inherently OS/desktop-specific and unavailable on
headless servers, under Wayland (partly), or over RDP.

## Decision

Implement **idle-time detection only** for now; foreground process detection stays
deferred. Collect best-effort, behind build-tagged collectors, and **never block
metrics** (2 s timeout per sample):

- **Linux and macOS**: `github.com/lextoumbourou/idle` (`GetContext`) as the
  cross-platform idle source (X11/GNOME idle on Linux, CGEventSource/`ioreg` on
  macOS).
- **Windows**: the main agent task runs at startup with `LogonType S4U` in
  session 0, where `GetLastInputInfo` always reads no input and
  `WTSQuerySessionInformation(WTSSessionInfoEx).LastInputTime` is not valid for
  the local console session (it is zero). The installer therefore registers a
  second at-logon interactive task, `RoostAgentIdle`, running the
  GUI-subsystem helper `roost-agent-idle.exe` (built with `-H=windowsgui` so no
  console window is created). That helper calls `GetLastInputInfo` inside the
  logged-in user's session and writes a small per-session state file under the
  agent log directory (`idle/session-<id>.json`) every 5 s. The main agent reads
  the active console session's state file and returns unknown if it is missing
  or older than 20 s. Existing Windows agents need `install-agent.ps1` re-run
  once to install this helper task. The helper is also a signed manifest asset
  (`windows/idle`), so subsequent agent self-updates refresh
  `roost-agent-idle.exe` automatically without another installer run; the
  running helper picks up the replacement at the next logon/restart.
- **Unknown**: any error, unsupported backend, timeout, missing session, or
  negative value leaves `IdleSeconds = -1` and the agent keeps reporting metrics.
- **Threshold and display**: dashboard derives `active` (idle < 300 s),
  `inactive` (idle >= 300 s), or `unknown` (offline/missing/`-1`). The server
  exposes `roost_idle_seconds` only when known; Grafana owns durable 1–7 day
  history (gaps mean unknown).
- macOS reports local HID idle time via `ioreg` even when the agent was launched
  over SSH or by launchd; Linux without a desktop session reports unknown.

## Consequences

- Values are unreliable on Wayland (outside GNOME), headless/SSH-only Linux
  sessions, and remote sessions; the dashboard renders `unknown` clearly.
- Separate code per OS; unsupported platforms compile to a stub returning
  unknown.
- Adds `github.com/lextoumbourou/idle` (with `purego`, `godbus/dbus/v5`,
  `jezek/xgb`) to the agent dependency budget; the server imports none of it and
  the build stays cgo-free.
- No server-side activity history; after a server restart activity is unknown
  until the next agent sample.
- Foreground process (`Metrics.Foreground`) remains empty until a later decision.

## Alternatives considered

- **Skip activity detection** — loses a spec feature.
- **`/dev/input` polling** — needs privileges and is fragile; rejected.
- **Assume "active" when unknown** — misleading; rejected.
- **Use the module's Windows `GetLastInputInfo` backend in the main agent** —
  wrong in session 0; replaced by the interactive-session idle helper. WTS
  `WTSSessionInfoEx.LastInputTime` was also rejected because it returns zero for
  local console sessions.
- **Store history in the Roost server** — violates ADR-0004's ephemeral-metrics
  decision; Grafana/Prometheus owns history.
