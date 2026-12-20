# SMART storage status

Roost can report per-drive SMART health and attributes on the machine detail
page, in the agent event log, in `roost-agent -status`, and as Prometheus
gauges for Grafana history. Smartmontools is **never bundled or installed** by
Roost: the agent only runs an existing `smartctl` (smartmontools **7.0+**,
which provides JSON output with `-j`).

## Requirements and permissions

| OS | Install smartmontools | Access |
|----|-----------------------|--------|
| Linux | Install the distro package (`smartmontools`, 7.0+). | The agent is non-root. Grant it read-only access to the device paths (for example udev/group permissions for the `disk`/`smart` group or an equivalent read-only device ACL), or point `-smartctl` at a sudoers-allowed `smartctl` wrapper. |
| Windows | Install smartmontools for Windows and put `smartctl.exe` on `PATH` or pass `-smartctl C:\Program Files\smartmontools\bin\smartctl.exe`. | Reading physical drives needs administrator/device access. Run the agent task with sufficient privileges or point `-smartctl` at a privileged wrapper; a limited-token task sees `permission_denied`. |
| macOS | `brew install smartmontools` (7.0+), on `PATH` or pass `-smartctl`. | The agent needs read access to the disk devices (or sufficient privileges); otherwise it reports permission guidance. |

The agent's `--user`/task account is unchanged; SMART works best-effort, and
missing tooling or permissions leave the report in `missing_tool` or
`permission_denied` with the steps below while the rest of monitoring
continues.

## Configuration

| Flag | Environment | Default | Meaning |
|------|-------------|---------|---------|
| `-smartctl` | `ROOST_SMARTCTL` | empty (look up `smartctl` on `PATH`) | Path/name of the `smartctl` binary (7.0+). |
| `-smart-interval` | `ROOST_SMART_INTERVAL` | `30m` | Background poll interval (`time.ParseDuration`); `0` disables SMART polling and logs `smart: disabled`. |

An invalid or negative interval fails agent startup with exit code 2.
`-status` still prints local diagnostics without validating the interval. No
`smartctl` lookup or execution happens when polling is disabled.

Polling runs in one sequential background goroutine: an immediate poll at
startup, then every interval. Each command has a 5 s timeout, stdout/stderr are
capped at 1 MiB each, and invocations are read-only (`smartctl --scan -j` and
`smartctl -j -a [-d <type>] <device>`, with one retry without `-d` when a scan
type fails to return usable JSON).

## Where to see it

- **Machine detail page**: the **SMART drives** card lists per-drive Device,
  Model, Health (`passed` green, `failed` red, `unknown` muted), Temp, Wear,
  and Reallocated sectors (`—` when absent). A callout shows the state message
  and `Fix: <remedy>` for `missing_tool`, `permission_denied`, `error`, and
  partial-failure warnings; per-drive errors/remedies appear on the row
  tooltip/title. Older agents or disabled polling show
  `SMART status not collected yet`.
- **Agent event log** (JSONL): `smart status` records state transitions
  (`smart status` WARN for non-ok states), and `smart drive` records each drive
  newly entering `failed` or an error condition. Unchanged state/health does
  not log per poll.
- **Local diagnostics**: `roost-agent -status` / `status.json` include
  `smart_state`, `smart_message`, `smart_remedy`, `smart_checked_at`, and
  `smart_drive_count`. Examples:
  - `smart: disabled`
  - `smart: unknown (not collected yet)`
  - `smart: ok (2 drives)`
  - `smart: ok (2 drives) — 1 of 2 drives reported errors`
  - `smart: missing_tool — smartctl not found (smartctl) [Install smartmontools 7.0+ ...]`

## Normalized report

`protocol.Metrics.Smart` carries the cached report (`state`, `message`,
`remedy`, `checked_at`, `drives`):

- `state`: `ok`, `missing_tool`, `permission_denied`, or `error`. Scan success
  with some drive errors stays `ok` with a partial-failure message; every drive
  permission-blocked becomes `permission_denied`.
- Per drive: `device`, `model` (no serial number), `health`
  (`passed`/`failed`/`unknown`), optional `temperature_c`, `wear_percent`,
  `reallocated_sectors`, plus `error`/`remedy` for a failed row.
- Temperature prefers `temperature.current`, falling back to the NVMe log
  temperature (converted from Kelvin when needed). Wear is NVMe
  `percentage_used`, or ATA attribute 177/233 normalized value `100 - value`.
  Reallocated sectors are ATA attribute 5 raw value. Missing/ambiguous values
  are omitted rather than guessed.

No serial numbers or other unique identifiers are collected or logged.

## Prometheus series

```
roost_smart_available{...,machine="...",name="..."} 1|0
roost_smart_health{...,device="...",model="..."} 1|0
roost_smart_temperature_celsius{...,device="...",model="..."}
roost_smart_wear_percent{...,device="...",model="..."}
roost_smart_reallocated_sectors{...,device="...",model="..."}
```

`roost_smart_available` is `1` when the report state is `ok` (including partial
drive errors) and `0` for missing tool/permission/error; it is absent for older
agents or when polling is disabled. `roost_smart_health` is `1` for `passed`,
`0` for `failed`, and omitted for `unknown`. Attribute gauges are emitted only
when the drive report carries the value. Grafana owns durable history.

Example PromQL:

```promql
roost_smart_available == 0
roost_smart_health == 0
roost_smart_temperature_celsius > 60
max by (name, device, model) (roost_smart_wear_percent)
```

## Troubleshooting

- **`missing_tool`**: install smartmontools **7.0+** or set `-smartctl` to the
  binary. An older `smartctl` that lacks `-j` JSON support lands in `error` with
  the upgrade guidance; upgrade smartmontools.
- **`permission_denied`**: grant the non-root agent/limited-token task
  read-only device access as described above, or provide a privileged
  `-smartctl` wrapper. The remedy appears in the detail callout, agent log, and
  `-status`.
- **Unsupported USB bridge/device**: the drive appears as a row with an error
  and generic upgrade/device-support remedy; check whether the controller
  supports SMART passthrough or needs a `smartctl -d` device type outside the
  scan-provided type.
- **No drives reported**: the report is `ok` with `no SMART devices found`; check
  `smartctl --scan -j` output as the agent user.
