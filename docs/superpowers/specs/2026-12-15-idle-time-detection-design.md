# Idle time / user activity detection — design

- Date: 2026-12-15
- Status: Proposed (awaiting approval)
- Related: [ADR-0010](../../adr/0010-activity-detection.md) (amended by this work), ADR-0004 (ephemeral metrics), ADR-0012 (dependency budget)

## Intent

Show, at a glance in the Roost dashboard, whether a person is using a host right now. Long-lived history (1–7 days) is not stored by Roost: Prometheus/Grafana already owns durable metrics history.

## Goals

- The agent reports best-effort keyboard/mouse idle time in `Metrics.IdleSeconds` (seconds; `-1` = unknown).
- The dashboard shows the current activity state: **active** (idle < 5 minutes), **inactive** (idle ≥ 5 minutes), or **unknown** (no reliable data).
- Grafana can show activity state and active-time percentage over a selectable 1–7 day range using `roost_idle_seconds`.
- Collection never blocks metrics and never guesses "active" when the OS cannot tell.

## Non-goals

- Foreground process tracking (`Metrics.Foreground` stays empty).
- Server-side activity history, new storage, or new API endpoints; after a server restart, activity state is unknown until the next agent sample (ADR-0004).
- Alerts or notifications on activity.
- Multi-user / per-session breakdown; only the active console/desktop session is considered.
- Changing the agent metrics interval (default 30 s).

## Decisions made by the user

- Dashboard shows only the current `active` / `inactive` / `unknown` state.
- Durable 1–7 day history lives in Grafana/Prometheus, not in Roost.
- Threshold: idle `< 300 s` = active; idle `>= 300 s` = inactive; unavailable = unknown.
- Use the `github.com/lextoumbourou/idle` module as the cheap cross-platform idle source.

## Design calls (made by the assistant; override if wrong)

1. **Where it appears:** an Activity card on the machine detail page (badge + idle duration) and an Activity column in the machine list. Offline machines, or machines with no metrics, show `unknown`.
2. **Platform split:** use `github.com/lextoumbourou/idle` on Linux and macOS; implement a small in-repo Windows collector using the WTS API instead of the module's `GetLastInputInfo` backend. Reason: Roost's Windows scheduled task runs at boot with `LogonType S4U` (session 0), where `GetLastInputInfo` reads the wrong session; `WTSInfoEx` can query the active console session's `LastInputTime` from session 0.
3. **Timeout/failure:** give each idle collection a short context timeout (2 s). On error, timeout, or `idle.ErrUnsupported`, leave `IdleSeconds = -1` and do not spam logs.
   **macOS over SSH/launchd:** accept the module's local HID idle value from `ioreg` even when the agent was launched over SSH or by launchd. It measures physical keyboard/mouse input on the host, so an unattended Mac is `inactive`, not `unknown`. No macOS console-session guard is added.
4. **Grafana:** add activity panels to the existing `roost-grafana-dashboard` ConfigMap. `roost_idle_seconds` is omitted when unknown, so unknown periods are gaps, not zeros.
5. **Threshold in two places:** the 300 s threshold is a documented constant in dashboard JavaScript and in the Grafana PromQL (no new server field or metric). Document it in ADR-0010 and panel descriptions.

## Constraints

- No cgo; Linux ARMv7 server build must stay clean (agent cross-builds: linux amd64/armv7, darwin amd64/arm64, windows amd64).
- Server RSS budget < 50 MB; this feature adds no server-side state.
- Agent dependency budget is explicit: adopting the `idle` module requires updating ADR-0010/0012 and the AGENTS dependency allow-list.
- Collection is best-effort (ADR-0010): headless Linux hosts, Linux SSH-only sessions, non-GNOME Wayland, fallback system users without a desktop bus, or a failed Windows WTS query report `unknown`. macOS reports local HID idle from `ioreg` even when the agent was launched over SSH/launchd.
- The agent must never capture keystrokes/window contents; only aggregate idle seconds leave the host.

## Behaviour

### Wire/protocol

No protocol change: `protocol.Metrics.IdleSeconds` already exists (`float64` seconds, `-1` means unknown; `Foreground` stays empty). The server already exposes `roost_idle_seconds` only when `IdleSeconds >= 0`, so unknown stays absent from Prometheus.

### Agent collection

- Add an activity helper under `internal/agent` (for example `activity.go`, `activity_unix.go`, `activity_windows.go`, `activity_other.go`) and call it while building metrics. Pass the session `context.Context` into `collectMetrics` / `collectMetricsBlocking` so the call can be timed out.
- `activity_unix.go` (`linux || darwin`): call `idle.GetContext(ctx)` from `github.com/lextoumbourou/idle` (pin `v1.0.1`). On success set `IdleSeconds = duration.Seconds()`. On any error leave `IdleSeconds = -1`.
- `activity_windows.go`:
  - Use `windows.WTSGetActiveConsoleSessionId()` from `golang.org/x/sys/windows`. `0xFFFFFFFF` means no active console session → unknown.
  - Call `WTSQuerySessionInformationW(WTS_CURRENT_SERVER_HANDLE, sessionID, WTSSessionInfoEx, ...)` via `windows.NewLazySystemDLL("wtsapi32.dll")` and free the returned buffer with `WTSFreeMemory`.
  - Decode `WTSINFOEXW`: require `Level == 1`; read `WTSINFOEX_LEVEL1_W.LastInputTime` and `CurrentTime` (100 ns intervals since 1601-01-01 UTC; signed 64-bit). Idle = `(CurrentTime - LastInputTime) * 100ns`; clamp negative/zero-last-input to unknown. Verify struct size/offsets against the Windows headers and add a pure decoding unit test using a synthetic buffer.
  - If the API fails (permissions, no session), return unknown (`-1`), not an error that aborts metrics.
- `activity_other.go`: compile stub returning unknown for any other OS.
- Wrap every provider with the 2 s context timeout. Do not log every poll; at most log once on state transition (optional).
- `IdleSeconds` defaults to `-1` as it does today.

### Server

No behaviour change expected. Add/adjust a server test ensuring `roost_idle_seconds` is emitted for a known sample and omitted for `-1` if coverage is missing.

### Dashboard (`web/static`)

- Add a small helper in `app.js` that maps a machine to `{state, idleSeconds}`:
  - `unknown` when `!m.online`, no `metrics`, `idle_seconds == null`, or `idle_seconds < 0`;
  - `active` when `idle_seconds < 300`;
  - `inactive` otherwise.
- Detail page: add an **Activity** card in the grid (near Status) showing a badge (`active` / `inactive` / `unknown`) and muted subtext such as `idle 2m`, `idle 12m`, or `no activity data`. Use clear styling for unknown (muted/grey, never green).
- Machine list: add an **Activity** column with the same badge/text; update `styles.css` grid columns accordingly.
- No JavaScript build step; assets remain embedded.

### Grafana (`deploy/grafana/roost-dashboard-configmap.yaml`)

Add panels to the existing dashboard JSON:

1. **User active** time series/state timeline: query `roost_idle_seconds < bool 300` (1 = active, 0 = inactive, absent = unknown), legend `{{name}}`. This supports viewing 1–7 days using Grafana's time picker.
2. **Active time %** stat/bar gauge over the selected range: `100 * avg_over_time((roost_idle_seconds < bool 300)[$__range:1m])`. Document in the panel description that unknown periods are omitted, so this is the percentage of known samples.

Validate the JSON (e.g. `python -m json.tool` on the embedded JSON) and, when a live Prometheus/Grafana is available, verify both queries; otherwise document that as a manual verification step. Update `deploy/otel/README.md` only if wording about series semantics is needed.

## Documentation / ADR updates

- Amend `docs/adr/0010-activity-detection.md`: status Accepted; final approach (idle module + Windows WTS; 5 min threshold; unknown semantics; no foreground process yet; no server history).
- Update `AGENTS.md`: add `github.com/lextoumbourou/idle` (and its `purego`/`dbus`/`xgb` transitive dependencies) to the agent dependency note; mention activity state in the dashboard/architecture summary.
- Update `ROADMAP.md`: mark the deferred activity-detection backlog item done (or narrow it to foreground-process detection if that remains deferred), and `SPECS.md` wording that says activity is deferred.
- Delete/replace nothing in the user's research folder `tmp/` as part of this feature unless asked.

## Testing and verification

- Agent unit tests (with an injected fake idle provider): success sets seconds; error / `idle.ErrUnsupported` / timeout leaves `-1`; metrics collection stays bounded by timeout.
- Windows-only unit test for WTSINFOEXW decoding/size and unknown cases; cross-build `GOOS=windows go build ./...` and `GOOS=windows go test -c ./internal/agent`.
- Cross-build checks for all agent targets (linux amd64/armv7, darwin amd64/arm64, windows amd64) and `make check` (fmt, fix, vet, tests, golangci-lint with modernize, govulncheck).
- Dashboard visual check via `make visual` (Obscura is fine for this static UI; no terminal capture) showing the new Activity card/column; verify `unknown` and active/inactive rendering.
- Grafana JSON validity check; live query verification listed as manual.

## Out of scope / future

- Foreground process name (ADR-0010 still mentions it).
- Logind idle-hint fallback or broader Linux Wayland support beyond what the `idle` module provides.
- Activity history in the Roost server; use Grafana.
