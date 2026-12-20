# SMART storage status — design

- Date: 2026-12-20
- Status: Proposed
- Related: ADR-0004 (ephemeral metrics/Grafana history), ADR-0010 (best-effort OS collectors), ADR-0012 (dependency budget)

## Intent

Show per-drive SMART health and attributes (overall health, temperature, wear, reallocated sectors) on the machine detail page and expose them as Prometheus gauges for Grafana history. Roost never installs `smartmontools`; when `smartctl` is missing or lacks permission, it reports an actionable remediation message on the detail page, in the agent event log, and in local `roost-agent -status` output.

## Decisions from discussion

- Do not bundle or auto-install `smartmontools`/`smartctl`. Require an existing `smartctl` on the host (`-smartctl` path or `PATH` lookup).
- Notify users on the **machine detail page**, the **agent event log**, and local **`roost-agent -status`** output. The machine list is unchanged.
- Collect by **background poll** so Prometheus/Grafana gets time-series history; metrics carry the latest cached SMART report.

## Goals

- Background SMART poll (default every 30 minutes, configurable/disable-able), with per-command timeout (5 s) so it never blocks metrics/heartbeats.
- Per-drive report: device, model, health (`passed`/`failed`/`unknown`), temperature °C, wear %, reallocated sectors, and per-drive error/remedy. No serial numbers or other identifiers beyond model/device path.
- Dashboard detail page SMART section: per-drive table plus clear remediation callout when `smartctl` is missing/denied/erroring.
- Prometheus gauges for availability, health, temperature, wear, reallocated sectors; history flows through normal scrapes (Grafana owns retention).
- Agent log event on state/health transitions only (no per-poll spam); `status.json`/`-status` include SMART state and remedy; `smartctl` errors include OS-specific install/access guidance.
- No new Go runtime dependencies; read-only `smartctl` invocations only (`--scan`, `-a`); no shell; bounded output.

## Non-goals

- Installing or bundling `smartmontools`; no native OS SMART APIs/fallback (smartctl is the sole source).
- Running SMART self-tests, changing drive settings, or any write operation.
- Matching SMART devices to mounted filesystems; drives are listed from `smartctl --scan` independently of mount points.
- Machine-list SMART badge, historical storage in Roost, or new Grafana panel layout in this slice (Prometheus series are available for panels/queries).
- Drive serial numbers; USB-bridge-specific `-d` tuning beyond what `smartctl --scan` reports (failed/unsupported drives show an error row).

## Design calls

### Wire/protocol (`internal/protocol`)

Add to `Metrics` as optional cached report (attached to every metrics sample):

```go
type SmartDrive struct {
    Device             string   `json:"device"`
    Model              string   `json:"model,omitempty"`
    Health             string   `json:"health"` // passed | failed | unknown
    TemperatureC       *float64 `json:"temperature_c,omitempty"`
    WearPercent        *float64 `json:"wear_percent,omitempty"`
    ReallocatedSectors *uint64  `json:"reallocated_sectors,omitempty"`
    Error              string   `json:"error,omitempty"`
    Remedy             string   `json:"remedy,omitempty"`
}

type SmartReport struct {
    State     string       `json:"state"` // ok | missing_tool | permission_denied | error
    Message   string       `json:"message,omitempty"`
    Remedy    string       `json:"remedy,omitempty"`
    CheckedAt int64        `json:"checked_at,omitempty"`
    Drives    []SmartDrive `json:"drives,omitempty"`
}
```

`Metrics.Smart *SmartReport json:"smart,omitempty"`.

### Agent SMART collector (`internal/agent/smart*.go`)

- Config: `SmartctlPath string` (`-smartctl`, env `ROOST_SMARTCTL`; empty means `smartctl` on `PATH`), `SmartInterval time.Duration` (`-smart-interval`, env `ROOST_SMART_INTERVAL`, default `30m`; `0` disables polling). Invalid interval values (flag parse or env) fail agent startup with exit 2, like an invalid server URL/channel; `-status` still runs without validating it. No `smartctl` lookup/exec at startup if interval is 0.
- On `Agent.Run`, if enabled, start one background goroutine: immediate initial poll (asynchronously; never blocks connect/metrics), then ticker at interval; polls are sequential, no overlap. `Agent` holds `smart *smartCollector`; metrics payload gets `payload.Smart = a.smart.Snapshot()` (nil-safe) before sending; updates are mutex-protected and copied.
- Tool discovery: `exec.LookPath(cfg.SmartctlPath)` (if explicit path contains separator, verify it exists/executable). Missing → `State: "missing_tool"` with OS-specific `Message` + `Remedy`; log once on transition; status update.
- Invocation (no shell): each command via `exec.CommandContext(ctx, smartctl, args...)` with 5 s timeout, `LC_ALL=C`, stdout/stderr capped (1 MiB each). Discovery: `smartctl --scan -j`; parse JSON `devices[]` (`name`, optional `type`). Query each unique device: `smartctl -j -a [-d <type>] <name>` (if `-d` from scan; if that fails, retry `smartctl -j -a <name>` once). Parse JSON from stdout even when exit status is non-zero (smartctl uses exit bitmask for health/warnings); treat exit bits 1/2 with no usable JSON as open/command errors. Classify permission failures by stderr/JSON/exit bit (`permission denied`, `operation not permitted`, `must be root`, `administrator`, `access is denied`) → `permission_denied` with OS remedy; otherwise `error` with message.
- JSON extraction:
  - `Device` from scan; `Model` from `model_name` (fallback `device.model_name`/`scsi_model_name`/`nvme_model_number` if present).
  - `Health` from `smart_status.passed` (`passed`/`failed`); if absent `unknown`; exit bit 3 also marks `failed`.
  - `TemperatureC` from `temperature.current` (fallback `nvme_smart_health_information_log.temperature`).
  - `WearPercent`: NVMe `nvme_smart_health_information_log.percentage_used` (0–100); ATA attributes 177 (`Wear_Leveling_Count`) or 233 (`Media_Wearout_Indicator`) normalized value `100 - value` when value is 0–100; omit if not present/ambiguous.
  - `ReallocatedSectors`: ATA smart attribute id 5 (`Reallocated_Sector_Ct`) raw value (uint64); omit if not present (NVMe media errors are not reallocated sectors).
  - Per-drive parse/command failure: drive row kept with `Health: "unknown"`, `Error`, and `Remedy` (OS permission remedy when classified permission, otherwise generic "install/update smartmontools or check device support").
- Global state: `ok` when scan works (even if some individual drives have error rows; top-level `Message` may summarize partial errors and `Remedy` carry common permission guidance); `permission_denied` when discovery/every drive is permission-blocked; `missing_tool` when smartctl absent; `error` for other scan failures. `CheckedAt` = Unix time at poll completion.
- OS-specific remedies (short, actionable; detailed examples in `docs/smart-status.md`):
  - Linux: install `smartmontools` via the distro package manager; grant the non-root agent read-only SMART access to the device paths (documented sudoers/capability options) or point `-smartctl` at an allowed wrapper.
  - Windows: install smartmontools for Windows, ensure `smartctl.exe` is on `PATH` or set `-smartctl`; reading physical drives requires administrator/device access (document elevating the agent task or providing a privileged wrapper).
  - macOS: install smartmontools (e.g. Homebrew) and ensure `smartctl` is on `PATH`; grant the agent device access/run with sufficient privileges as needed.
  - All OSes: require smartmontools 7.0+ (`-j` JSON support).
- Agent diagnostics: `RuntimeStatus` adds `SmartState`, `SmartMessage`, `SmartRemedy`, `SmartCheckedAt`, `SmartDriveCount`; `FormatStatus` prints `smart: ok (N drives)` or `smart: <state> — <message> [remedy]`, and `smart: disabled` when `-smart-interval 0` (state persisted in `status.json` as `disabled`). Agent event log logs once per state transition and on drive health becoming `failed`/error transition, with no secret data.
- `smartctl` JSON output requires smartmontools 7.0+; an older binary that rejects `-j` lands in `error` state, and the remediation/docs tell the user to upgrade `smartmontools`.
- Tests with an injectable runner/probe function (no real smartctl dependency): parser fixtures for ATA SSD/HDD, NVMe, failed health, missing attributes, partial permission error, missing tool, timeout, scan JSON failure; collector caching/disable/no-overlap; status formatting; log transition dedup.

### Server Prometheus (`internal/server`)

In `MetricsHandler`, when `mm.Smart != nil` emit (labels `machine`, `name`; plus `device`, `model` where relevant):

- `roost_smart_available{machine,name} 1` if `State=="ok"` else `0`
- `roost_smart_health{machine,name,device,model} 1|0` for `passed`/`failed` (omit `unknown`)
- `roost_smart_temperature_celsius{machine,name,device,model}` if set
- `roost_smart_wear_percent{machine,name,device,model}` if set
- `roost_smart_reallocated_sectors{machine,name,device,model}` if set

No new endpoint/state; the existing metrics sample/ring carries the report. Update `deploy/otel/README.md` series list and add server tests for known/unknown/missing smartctl/partial drive metrics.

### Dashboard (`web/static`)

- Machine detail Storage area: after mounted filesystems table, render a **SMART drives** table (columns Device, Model, Health badge, Temp, Wear, Reallocated) and, when `report` is missing, "SMART status not collected yet"; when `State` is `missing_tool`/`permission_denied`/`error` show a callout with `Message` and `Remedy`; partial drive errors appear on the row/title. Health badges: passed green, failed red, unknown muted; numeric missing values render `—`. No inline scripts; CSP-safe DOM via existing `h()`.
- No machine-list change.
- Verify `node --check`, local visual check (local Mac without `smartctl` should show the missing-tool callout), and confirm fixture/API smoke rendering for a sample report.

### Docs / ADR

- Add ADR-0021: external `smartctl`, no auto-install, background poll, normalized schema/metrics, remediation/unknown semantics, privacy (no serials), non-root privilege guidance.
- Update `deploy/README.md`/new `docs/smart-status.md` with install/privilege instructions per OS and Prometheus series; `AGENTS.md` architecture/status and `ROADMAP.md` SMART item status when shipped.
- `SPECS.md` add storage health mention if needed.

## Testing and verification

- Agent: fixture-based parser/classification tests, collector lifecycle/timeout/no-overlap tests, status/log dedup tests, cross-builds (linux arm/amd64, darwin, windows).
- Server: metrics handler tests for SMART gauges, available state, partial drives, nil report; `make check` green (lint + govulncheck).
- Dashboard: `node --check`, visual check of missing-tool detail page and a sample SMART report (manual/fixture).
- Live smoke: on a host without `smartctl` verify missing_tool remediation appears in detail/log/status and `roost_smart_available 0`; on a host with smartmontools + permission verify drive rows and Prometheus metrics (without installing smartmontools from the agent/repo).
