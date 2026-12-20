# ADR-0021: External smartctl for storage health

- Status: Accepted
- Date: 2026-12-20

## Context

Operators want per-drive SMART health and attributes (overall health,
temperature, wear, reallocated sectors) on the machine detail page and in
Prometheus/Grafana history. Roost agents run as non-root users on Linux,
limited-token tasks on Windows, and the installing user on macOS. Reading
SMART data requires privileged/device access and low-level ATA/NVMe queries
that differ per OS and controller; some drives sit behind USB bridges that
need specific device types.

Bundling or auto-installing drive tooling would expand the agent's footprint
and cross the non-root service boundary. Native OS SMART APIs are inconsistent
across platforms and controllers, and a synchronous on-demand poll would block
metrics or require a new request path.

## Decision

- **Use an existing `smartctl`** (smartmontools **7.0+** for JSON support) as
  the sole source. Roost never bundles or auto-installs smartmontools. The
  binary is resolved from `-smartctl` / `ROOST_SMARTCTL` or `PATH` as
  `smartctl`.
- **Background, read-only polling**: the agent polls every 30 min by default
  (`-smart-interval` / `ROOST_SMART_INTERVAL`, `0` disables), with a 5 s timeout
  per command and 1 MiB caps on stdout/stderr. Commands are `smartctl --scan -j`
  and `smartctl -j -a [-d <type>] <device>` (retrying once without `-d` if the
  scan type fails to produce usable JSON); no shell and no write/self-test
  operations.
- **In-memory cached report attached to metrics**: `protocol.Metrics.Smart`
  carries a normalized `SmartReport` (`ok`, `missing_tool`, `permission_denied`,
  `error`; message/remedy/checked_at/drives) with per-drive device, model,
  health (`passed`/`failed`/`unknown`), optional temperature, wear %, and
  reallocated sectors. No serial numbers or other identifiers are collected.
  The report is cached in agent memory and included in every metrics sample.
- **Actionable remediation where users look**: OS-specific install and
  privilege guidance appears on the machine detail page (SMART card/callout),
  in the agent JSONL event log (`smart status` on state transitions and
  `smart drive` on newly failed/errored drives only), and in
  `roost-agent -status`/`status.json` (`smart: disabled` when polling is off).
  Per-drive errors are kept as rows with error/remedy.
- **Prometheus gauges, Grafana history**: the server emits
  `roost_smart_available`, `roost_smart_health`,
  `roost_smart_temperature_celsius`, `roost_smart_wear_percent`, and
  `roost_smart_reallocated_sectors` from the cached report. History remains
  Grafana's job (ADR-0004); no server-side storage or new endpoint is added.
- **No new Go dependencies or cgo**: the collector uses `os/exec` only.

## Consequences

- Hosts without smartmontools 7.0+ or without read-only device access show an
  explicit missing-tool/permission state with install/privilege steps instead
  of silent gaps; they keep reporting other metrics. Administrators may grant
  access through device permissions or a privileged `-smartctl` wrapper.
- Drives behind unsupported USB bridges or older `smartctl` binaries surface as
  drive error rows; per-drive remediation tells the operator what to check.
- The agent spawns short-lived `smartctl` subprocesses at the poll interval;
  the collector is sequential (no overlapping polls), bounded in time/output,
  and optional (`-smart-interval 0`).
- No machine-list badge and no native SMART fallback; smartctl is the single
  code path across operating systems.
- Status/log surfaces include only state/count/message/remedy and drive
  health/device/model; no serial numbers.

## Alternatives considered

- **Native OS SMART APIs** — inconsistent across Linux/macOS/Windows and drive
  controllers, would add platform code and dependencies; rejected.
- **Bundle or auto-install smartmontools** — expands footprint and crosses the
  non-root privilege boundary; rejected.
- **On-demand collection when opening the detail page** — no long-term
  Prometheus/Grafana history and adds a request path; rejected; background poll
  chosen.
- **Store SMART history in the server** — violates ADR-0004 ephemeral metrics;
  rejected.
