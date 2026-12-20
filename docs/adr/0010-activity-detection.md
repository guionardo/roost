# ADR-0010: Best-effort user activity detection

- Status: Accepted — idle-time and foreground-process detection implemented
- Date: 2026-12-09
- Updated: 2026-12-20; foreground application name added

## Context

The spec distinguishes "machine online" from "user active" (idle time and
foreground process). These are inherently OS/desktop-specific and unavailable on
headless servers, under Wayland (partly), or over RDP.

## Decision

Implement **best-effort idle-time and foreground-application detection** behind
build-tagged collectors, with a 2-second timeout per sample and in-flight guards,
and **never block metrics**:

- **Linux and macOS idle**: `github.com/lextoumbourou/idle` (`GetContext`) as the
  cross-platform idle source (X11/GNOME idle on Linux, CGEventSource/`ioreg` on
  macOS).
- **Windows idle**: the main agent task runs at startup with `LogonType S4U` in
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
- **Foreground application name** (process/application name only, never window
  titles, documents, or command arguments):
  - **Linux:** X11 EWMH `_NET_ACTIVE_WINDOW` → `_NET_WM_PID` using the existing
    pure-Go `github.com/jezek/xgb`, then `/proc/<pid>/comm` (falling back to the
    `/proc/<pid>/exe` basename). Requires `DISPLAY`; Wayland-native and headless
    sessions yield empty.
  - **macOS:** `lsappinfo front` followed by `lsappinfo info -only name <ASN>`
    returns the frontmost application's display name (no Accessibility
    permission needed).
  - **Windows:** the interactive `RoostAgentIdle` helper calls
    `GetForegroundWindow` → `GetWindowThreadProcessId` → `OpenProcess` →
    `QueryFullProcessImageName` and stores the executable basename in an optional
    `foreground` field of the same session state file (file format version stays
    1, so old/new helper and agent binaries remain compatible). The session-0
    main agent reads the active console session's state file. The helper update
    takes effect at the next logon or self-update restart.
  - Names are trimmed, whitespace-collapsed, stripped of control characters, and
    capped at 80 runes. Missing data, errors, or unsupported sessions produce an
    empty `Metrics.Foreground`.
- **Unknown idle:** any error, unsupported backend, timeout, missing session, or
  negative value leaves `IdleSeconds = -1` and the agent keeps reporting metrics.
- **Threshold and display:** dashboard activity state still derives from idle
  time: `active` (idle < 300 s), `inactive` (idle >= 300 s), or `unknown`
  (offline/missing/`-1`). When available, the Activity card/row shows the
  foreground application name as supplementary detail; `roost-agent -status`
  prints `foreground: <name>` when present. The server exposes
  `roost_idle_seconds` only when known and `roost_foreground_info{...,process=...} 1`
  only when online and non-empty; Grafana owns durable 1–7 day history.
- macOS reports local HID idle time via `ioreg` even when the agent was launched
  over SSH or by launchd; Linux without a desktop session reports unknown.

## Consequences

- Values are unreliable on Wayland (outside GNOME), headless/SSH-only Linux
  sessions, locked sessions, and remote sessions; the dashboard renders
  `unknown` and omits foreground clearly.
- Foreground reporting exposes the name of the frontmost application (not window
  titles or arguments) to dashboard viewers and Prometheus scrapers; sensitive
  application choices are visible to anyone with dashboard access.
- Separate code per OS; unsupported platforms compile to a stub returning
  unknown/empty.
- Adds `github.com/lextoumbourou/idle` (with `purego`, `godbus/dbus/v5`, and
  `jezek/xgb`) to the agent dependency budget; `jezek/xgb` is now imported
  directly for Linux foreground lookup at the same module version. No new module
  or cgo is added, and the server imports none of it.
- No server-side activity history; after a server restart activity is unknown
  until the next agent sample.

## Alternatives considered

- **Skip activity detection** — loses a spec feature.
- **`/dev/input` polling** — needs privileges and is fragile; rejected.
- **Assume "active" when unknown** — misleading; rejected.
- **Use the module's Windows `GetLastInputInfo` backend in the main agent** —
  wrong in session 0; replaced by the interactive-session idle helper. WTS
  `WTSSessionInfoEx.LastInputTime` was also rejected because it returns zero for
  local console sessions.
- **Capture window titles** — useful for app context but reveals documents and
  private tabs; rejected in favor of process/application names only.
- **Wayland-native foreground tracking** — compositor-specific protocols and
  permissions; rejected for best-effort detection (revisit if needed).
- **Store history in the Roost server** — violates ADR-0004's ephemeral-metrics
  decision; Grafana/Prometheus owns history.
