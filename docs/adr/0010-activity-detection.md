# ADR-0010: Best-effort user activity detection

- Status: Deferred — implementation postponed pending a dedicated analysis
- Date: 2026-12-09

## Context

The spec distinguishes "machine online" from "user active" (idle time and
foreground process). These are inherently OS/desktop-specific and unavailable on
headless servers, under Wayland (partly), or over RDP.

## Decision

**Deferred in v1.** No activity data is implemented yet; the dashboard and
metrics treat idle/foreground as `unknown`. The approach below is kept for the
future analysis.

Collect best-effort, behind build-tagged collectors, and **never block metrics**:

- **Windows**: `GetLastInputInfo` for idle time; `GetForegroundWindow` +
  `GetWindowThreadProcessId` for the foreground process.
- **Linux**: X11 idle via `xprintidle` / XScreenSaver and `_NET_ACTIVE_WINDOW`
  (or `xdotool` when present); DBus `logind` idle hint as a fallback.
- When unavailable, report `unknown` explicitly (a capability flag + zero
  values) rather than guessing "in use".

## Consequences

- Values are unreliable on Wayland, headless, and remote sessions; the dashboard
  must render `unknown` clearly.
- Separate code per OS; guard with build tags so unsupported platforms compile.
- `unknown` is better than a false "active/inactive".

## Alternatives considered

- **Skip activity detection** — loses a spec feature.
- **`/dev/input` polling** — needs privileges and is fragile; rejected.
- **Assume "active" when unknown** — misleading; rejected.
