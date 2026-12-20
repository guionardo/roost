# SMART Storage Status Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Add opt-in, best-effort SMART drive health collection through an existing `smartctl`, surfacing per-drive health/attributes and actionable install/permission remediation on the machine detail page, agent event log, `roost-agent -status`, and Prometheus.

**Architecture:** The agent runs a non-blocking background poll of `smartctl --scan -j` and `smartctl -j -a` (30 min default, 5 s per command, bounded output), caches the last normalized `protocol.SmartReport` in memory, attaches it to metrics samples, writes its summary into `status.json`, and logs transitions only. The server emits Prometheus gauges from that cached report; the embedded dashboard renders a SMART card on the machine detail page. No auto-install and no new Go dependencies.

**Tech Stack:** Go 1.27 (stdlib `exec`, `encoding/json`, `context`), existing protocol/server/agent packages, plain embedded HTML/JS dashboard, Prometheus text format.

**Spec:** `docs/superpowers/specs/2026-12-20-smart-storage-status-design.md`

## Global Constraints

- smartmontools is **never bundled or auto-installed**; `smartctl` is the sole source, requiring smartmontools **7.0+** (`-j` JSON support).
- Read-only invocation only: `smartctl --scan -j` and `smartctl -j -a [-d <type>] <device>` (plus one retry without `-d`); no shell; 5 s timeout per command; stdout and stderr capped at 1 MiB each.
- `-smartctl` / `ROOST_SMARTCTL` (empty = `smartctl` on `PATH`), `-smart-interval` / `ROOST_SMART_INTERVAL` default `30m`; `0` disables polling. Invalid interval fails agent startup with exit 2 (`-status` still works).
- No serial numbers or identifiers beyond device path/model; no secrets in logs/status.
- No new Go runtime dependencies; no cgo; Linux armv7 server build must stay clean.
- Default interval 30m; per-command timeout 5 s; cached report lives in agent memory only (status file update on poll is fine).
- Dashboard uses plain CSP-safe DOM via `h()`; no inline scripts; machine list unchanged.

## Review Focus

- Malformed, truncated, empty, or non-JSON `smartctl` output, or non-zero exit bitmask with valid JSON: must yield an error/unknown drive row or explicit report state, never panic or report healthy.
- Permission failures appearing in JSON `smartctl.messages` or stderr (case-insensitive), including scan-wide and all-drive failures: must classify as `permission_denied` with OS-specific remedy and not loop/retry indefinitely.
- Hung `smartctl` (timeout) or output over 1 MiB: must return bounded error, release the poll goroutine, keep the previous cache usable, and never overlap polls.
- Older agents or `-smart-interval 0`: missing `metrics.smart` must omit Prometheus SMART series, render "SMART status not collected yet" on detail, and show `smart: disabled` in `-status`; nil report must not break server/dashboard.
- Repeated polls in the same state/health: must not spam the agent event log; log only state transitions and new drive failed/error conditions.

---

### Task 1: Protocol SMART types and smartctl parser/classifier

**Files:**
- Modify: `internal/protocol/protocol.go` (add `SmartDrive`, `SmartReport`, `Metrics.Smart`)
- Create: `internal/agent/smart_parse.go`
- Create: `internal/agent/smart_parse_test.go`

**Interfaces:**
- Consumes: existing `internal/protocol.Metrics`.
- Produces:
  - `protocol.SmartDrive{Device string, Model string, Health string, TemperatureC *float64, WearPercent *float64, ReallocatedSectors *uint64, Error string, Remedy string}` with JSON tags `device`, `model,omitempty`, `health`, `temperature_c,omitempty`, `wear_percent,omitempty`, `reallocated_sectors,omitempty`, `error,omitempty`, `remedy,omitempty`.
  - `protocol.SmartReport{State string, Message string, Remedy string, CheckedAt int64, Drives []SmartDrive}` with JSON tags `state`, `message,omitempty`, `remedy,omitempty`, `checked_at,omitempty`, `drives,omitempty`.
  - `Metrics.Smart *SmartReport` JSON tag `smart,omitempty`.
  - In package `agent`:
    - `type smartDevice struct { Name string; Type string }`
    - `func parseSmartScan(stdout []byte) ([]smartDevice, error)`
    - `func parseSmartDrive(device string, stdout []byte, exitCode int) (protocol.SmartDrive, error)`
    - `func isSmartPermissionError(output []byte) bool`
    - `func smartMissingToolRemedy(goos string) string`
    - `func smartPermissionRemedy(goos string) string`
    - `const smartDriveErrorRemedy = "Install or upgrade smartmontools (7.0+ for JSON output) or check -smartctl and device support."`

- [ ] **Step 1: Write failing parser/classifier tests**

Create `internal/agent/smart_parse_test.go` with table-driven tests:

```go
const smartScanFixture = `{"devices":[{"name":"/dev/sda","type":"sat"},{"name":"/dev/nvme0","type":"nvme"}]}`

const smartATAFixture = `{
  "model_name":"Samsung SSD 870",
  "smart_status":{"passed":true},
  "temperature":{"current":42},
  "ata_smart_attributes":{"table":[
    {"id":5,"name":"Reallocated_Sector_Ct","raw":{"value":8}},
    {"id":177,"name":"Wear_Leveling_Count","value":88,"raw":{"value":88}}
  ]}
}`

const smartNVMeFixture = `{
  "model_name":"WD Black SN770",
  "smart_status":{"passed":true},
  "temperature":{"current":36.5},
  "nvme_smart_health_information_log":{"percentage_used":3,"temperature":310}
}`
```

Tests and assertions:
- `TestParseSmartScan`: valid fixture gives two devices with names/types; invalid JSON returns error.
- `TestParseSmartDriveATA`: ATA fixture with device `/dev/sda` and `exitCode=0` gives `Model="Samsung SSD 870"`, `Health="passed"`, `*TemperatureC==42`, `*WearPercent==12`, `*ReallocatedSectors==8`, empty `Error`.
- `TestParseSmartDriveNVMe`: fixture gives `TemperatureC==36.5`, `WearPercent==3`, nil `ReallocatedSectors`.
- `TestParseSmartDriveNVMeKelvinFallback`: same JSON without `temperature` field yields `TemperatureC` about `36.85` (`310-273.15`).
- `TestParseSmartDriveHealthAndMissingAttrs`: `"smart_status":{"passed":false}` gives `failed`; no `smart_status` with `exitCode=0` gives `unknown`; `exitCode=8` (exit bit 3) with no `smart_status` gives `failed`; JSON with no attributes yields nil wear/realloc pointers; `ata_smart_attributes` with id 233 value 70 yields `WearPercent==30`.
- `TestParseSmartDriveInvalidJSON`: `"not-json"` and `""` return errors.
- `TestIsSmartPermissionError`: true for `Permission denied`, `operation not permitted`, `must be root`, `Run as Administrator`, `Access is denied`; false for JSON messages about unsupported device.
- `TestSmartRemedies`: for each of `linux`, `windows`, `darwin`, missing-tool and permission remedies mention `smartmontools`, `7.0`, and an actionable knob (`PATH`, `-smartctl`, or package/brew install); unknown OS falls back to a generic smartmontools instruction.

- [ ] **Step 2: Run tests to verify they fail**

Run: `go test ./internal/agent -run 'TestParseSmart|TestIsSmart|TestSmartRemedies' -v`
Expected: compile failure — undefined `parseSmartScan`, `parseSmartDrive`, `SmartDrive`, etc.

- [ ] **Step 3: Add protocol types and implement `smart_parse.go`**

Add the three protocol types exactly as in Interfaces (`SmartDrive`, `SmartReport`, field `Smart *SmartReport` on `Metrics`).

Implement `smart_parse.go`:
- `parseSmartScan` unmarshals `{devices:[{name,type}]}` and returns only entries with non-empty `Name` (preserving order; empty devices without error returns empty slice).
- `parseSmartDrive` unmarshals into private raw structs:
  - Model lookup order: top-level `model_name`, `device.model_name`, `scsi_model_name`, `nvme_model_number`.
  - Health: pointer `smart_status.passed` (`true`→`passed`, `false`→`failed`); absent→`unknown`; if `exitCode&8 != 0` force `failed`.
  - Temperature pointer: `temperature.current` if present; else `nvme_smart_health_information_log.temperature`; when using the NVMe log fallback and value `> 200`, subtract `273.15` (smartctl JSON log field is Kelvin).
  - Wear pointer: NVMe `nvme_smart_health_information_log.percentage_used` when in `[0,100]`; else first ATA attribute with id `177` or `233` whose `value` is in `[0,100]` → `100 - value`.
  - Reallocated sectors pointer: ATA attribute id `5`, `raw.value` (non-negative uint64).
  - Return error on JSON unmarshal failure or if the JSON contains no recognizable drive info (`smart_status`, model, ATA table, NVMe log, and temperature all absent/empty).
- `isSmartPermissionError` lowercases input and checks the five marker phrases from the test.
- Remedy helpers switch on `goos` and include the `7.0+` requirement; default is the Linux/package-manager wording.

- [ ] **Step 4: Run parser tests to verify they pass**

Run: `go test ./internal/agent -run 'TestParseSmart|TestIsSmart|TestSmartRemedies' -v`
Expected: PASS.

- [ ] **Step 5: Commit**

Run `gofmt -w internal/protocol internal/agent && make check`, then:
```bash
git add internal/protocol/protocol.go internal/agent/smart_parse.go internal/agent/smart_parse_test.go
git commit -m "feat(agent): parse and classify smartctl status"
```

---

### Task 2: Agent runtime status and `-status` SMART diagnostics

**Files:**
- Modify: `internal/agent/status.go`
- Modify: `internal/agent/status_test.go`

**Interfaces:**
- Consumes: `protocol.SmartReport` from Task 1.
- Produces:
  - `RuntimeStatus` fields with JSON tags: `SmartState string \`json:"smart_state,omitempty"\``, `SmartMessage string \`json:"smart_message,omitempty"\``, `SmartRemedy string \`json:"smart_remedy,omitempty"\``, `SmartCheckedAt int64 \`json:"smart_checked_at,omitempty"\``, `SmartDriveCount int \`json:"smart_drive_count,omitempty"\``.
  - `func (w *statusWriter) SetSmart(report protocol.SmartReport)` copying state/message/remedy/checked_at/len(drives).
  - `FormatStatus` renders one runtime line: `  smart: disabled` when state `"disabled"`; `  smart: unknown (not collected yet)` when state empty; otherwise `  smart: <state>` + ` (<n> drives)` when state `"ok"`, then ` — <message>` if message non-empty, then ` [<remedy>]` if remedy non-empty.

- [ ] **Step 1: Extend status tests**

In `internal/agent/status_test.go`:
- In `TestStatusWriterAndFormat`, call `sw.SetSmart(protocol.SmartReport{State:"ok", CheckedAt:123, Drives: []protocol.SmartDrive{{Device:"/dev/sda", Health:"passed"},{Device:"/dev/sdb", Health:"failed"}}})`; assert status JSON contains `"smart_state": "ok"`, `"smart_checked_at": 123`, `"smart_drive_count": 2`, and formatted output contains `"smart: ok (2 drives)"`.
- Add `TestFormatStatusSmartRemediation`: use `newStatusWriter` + `SetSmart(protocol.SmartReport{State:"missing_tool", Message:"smartctl not found (smartctl)", Remedy:"Install smartmontools 7.0+ ..."})`; formatted output contains `smart: missing_tool — smartctl not found (smartctl) [Install smartmontools 7.0+`. Also write `State:"disabled"` → contains `smart: disabled`; and `SetSmart` with `State:"ok", Message:"1 of 2 drives reported errors", Drives: two dummy entries` → contains `smart: ok (2 drives) — 1 of 2 drives reported errors`.
- Add `TestFormatStatusLegacyMissingSmart`: status file written without smart fields (existing writer path before any `SetSmart` or manually unmarshaled old JSON) → formatted output contains `smart: unknown (not collected yet)`.

- [ ] **Step 2: Run tests to verify they fail**

Run: `go test ./internal/agent -run 'TestStatusWriterAndFormat|TestFormatStatus' -v`
Expected: failures/undefined `SetSmart` and missing `smart:` lines.

- [ ] **Step 3: Implement status fields, `SetSmart`, and formatting**

Add the fields/method in `status.go`. In `FormatStatus`, print the smart line after the idle line and before the update line, using the exact formats above. `SetSmart` updates through `w.update` (safe when `w` is nil). Do not store drive rows or model/device strings in `status.json` — only count/state/message/remedy/timestamp.

- [ ] **Step 4: Run status tests to verify they pass**

Run: `go test ./internal/agent -run 'TestStatusWriterAndFormat|TestFormatStatus|TestFormatStatusMissingAndStale' -v`
Expected: PASS.

- [ ] **Step 5: Commit**

Run `gofmt -w internal/agent && make check`, then:
```bash
git add internal/agent/status.go internal/agent/status_test.go
git commit -m "feat(agent): expose SMART state in local status diagnostics"
```

---

### Task 3: Background SMART collector, agent integration, and CLI flags

**Files:**
- Create: `internal/agent/smart.go`
- Create: `internal/agent/smart_test.go`
- Modify: `internal/agent/agent.go`
- Modify: `cmd/agent/main.go`

**Interfaces:**
- Consumes: Task 1 parser/remedy helpers, Task 2 `statusWriter.SetSmart`, `protocol.Metrics`, `Config`.
- Produces:
  - `func ParseSmartInterval(value string) (time.Duration, error)` — `time.ParseDuration`, rejects negative; accepts `"0"`.
  - `var smartCommandTimeout = 5 * time.Second`, `const smartOutputLimit = 1 << 20`.
  - `type smartRunner func(ctx context.Context, name string, args ...string) (stdout, stderr []byte, exitCode int, err error)`
  - `type smartCollector struct { ... }` fields used by tests: `path string`, `interval time.Duration`, `goos string`, `run smartRunner`, `lookPath func(string) (string, error)`, `status *statusWriter`, `now func() time.Time`.
  - `func newSmartCollector(path string, interval time.Duration, status *statusWriter) *smartCollector` (defaults: `run=smartExecRunner`, `lookPath=exec.LookPath`, `goos=runtime.GOOS`, `now=time.Now`).
  - `func (c *smartCollector) Run(ctx context.Context)` — immediate `Poll`, then ticker at `interval`; sequential, stops on ctx cancellation.
  - `func (c *smartCollector) Poll(ctx context.Context) protocol.SmartReport` — one full poll, updates cache/status/logs.
  - `func (c *smartCollector) Snapshot() *protocol.SmartReport` — nil receiver or before first poll returns nil; otherwise deep copy of cached report and drive slice/pointers.
  - `Config` adds `SmartctlPath string`, `SmartInterval time.Duration`; `Agent` adds `smart *smartCollector` and `func (a *Agent) attachSmart(m protocol.Metrics) protocol.Metrics`.
  - `cmd/agent`: flags `-smartctl` default `os.Getenv("ROOST_SMARTCTL")` and `-smart-interval` string default `cmp.Or(os.Getenv("ROOST_SMART_INTERVAL"), "30m")`.

**Collector behavior to implement:**
- Tool resolution: `name := c.path; if name = ""` use `"smartctl"`; call `c.lookPath(name)`. Missing → `SmartReport{State:"missing_tool", Message: fmt.Sprintf("smartctl not found (%s)", name), Remedy: smartMissingToolRemedy(c.goos), CheckedAt: c.now().Unix()}`.
- Command wrapper: create `context.WithTimeout(ctx, smartCommandTimeout)` before every `c.run` call. The real `smartExecRunner` uses `exec.CommandContext(ctx, name, args...)`, env `append(os.Environ(), "LC_ALL=C")`, and separate capped buffers (return error if either stream exceeds 1 MiB). Non-zero exit (including smartctl's health bitmask) is returned as `exitCode` with `err == nil`; only start failure, output cap, or `ctx.Err()`/timeout sets `err`.
- Scan: `run(..., "--scan", "-j")`; if `err != nil` or exit code nonzero with unusable JSON → `State:"permission_denied"` if `isSmartPermissionError(stdout+"\n"+stderr)` else `State:"error"`, with message `smartctl --scan failed: <trimmed detail>` and corresponding proven remedy; `CheckedAt` set. Parse scan with `parseSmartScan`; parse error → `State:"error"`, message includes error, `Remedy: smartDriveErrorRemedy`. Deduplicate devices by `Name` preserving scan order. Zero devices → `State:"ok"`, `Message:"no SMART devices found"`, `CheckedAt` set.
- Per device: args `-j -a`, plus `-d <type>` when scan type non-empty, plus device name. Exit code and stderr are retained. On valid parse (even with exit code bits 1/2/3) use parsed drive; exit bit 3 already marks health failed. On parse failure or runner error: if the combined output is a permission error, row keeps `Health:"unknown"`, `Error` set, `Remedy: smartPermissionRemedy(c.goos)`; otherwise `Error` and `Remedy: smartDriveErrorRemedy`. Error text: first non-empty trimmed line of stderr, else runner error, else parse error; append ` (exit N)` for non-zero exit; truncate to 512 bytes.
- Retry: if `-d <type>` was used and the first query completed with parse failure, is not a permission error, and `err == nil`, retry once without `-d` using `-j -a <name>`. Do not retry timeouts/runner errors or permission failures.
- Overall state after querying all devices:
  - no failed rows → `ok`
  - some failed rows → `ok`, `Message: fmt.Sprintf("%d of %d drives reported errors", failed, total)`, `Message` hints partial failure; `Remedy` = permission remedy if any row was permission-classified else `smartDriveErrorRemedy`
  - every row failed and every row permission-classified → `permission_denied`, `Message` summarizing inaccessible drives, `Remedy: smartPermissionRemedy(c.goos)`
  - every row failed otherwise → `error`, `Message` summarizing failure, `Remedy` same rule (permission remedy if any permission-classified, else `smartDriveErrorRemedy`)
  - Keep failed drive rows in `Drives`; `CheckedAt = c.now().Unix()`.
- Cache/status: store deep copy under mutex; call `c.status.SetSmart(report)` after every poll (even missing tool/error). `Snapshot` deep-copies pointer fields.
- Event log transitions (after cache update): compare with previous report:
  - If previous is nil or `prev.State != report.State`: call `slog.Info("smart status", "state", report.State, "drives", len(report.Drives), "message", report.Message)` for `ok`, else `slog.Warn("smart status", "state", report.State, "message", report.Message, "remedy", report.Remedy)`.
  - For each drive, build previous map keyed by `Device`; trigger `slog.Warn("smart drive", "device", d.Device, "health", d.Health, "error", d.Error, "remedy", d.Remedy)` when the drive is `Health=="failed" || Error!=""` and was not in that condition (missing or previous had other health and empty error) in the previous report. Recovery/unchanged alerts do not log.
- Agent integration: in `New`, if `cfg.SmartInterval > 0` create `a.smart = newSmartCollector(cfg.SmartctlPath, cfg.SmartInterval, a.status)`; else call `a.status.SetSmart(protocol.SmartReport{State:"disabled"})`. In `Run`, `if a.smart != nil { go a.smart.Run(ctx) }` before update loop/backoff. In `session`, pass initial and periodic metrics through `a.attachSmart(...)` before `a.status.SetMetrics` / write. `attachSmart` simply sets `m.Smart = a.smart.Snapshot()` (nil-safe).
- CLI (`cmd/agent/main.go`): after `-status` and `-idle-helper` early returns, parse `*smartInterval` via `agent.ParseSmartInterval`; on error log `slog.Error("invalid smart interval", "value", *smartInterval, "err", err)` and `os.Exit(2)`. Set `SmartctlPath: *smartctl`, `SmartInterval: smartInterval`. Keep `-status` independent of this validation.

- [ ] **Step 1: Write failing collector/integration tests**

Create `internal/agent/smart_test.go` with fake `lookPath`/`run` helpers and fixtures from Task 1. Tests:
- `TestParseSmartInterval`: `"30m"`→30m, `"0"`→0, `"bad"`/`"-1m"`/`""`→error.
- `TestSmartCollectorMissingTool`: `lookPath` returns error; `Poll` returns `State=="missing_tool"`, `CheckedAt` set, `Drives` empty, `Remedy` non-empty, `Message` contains `smartctl`; `Snapshot` returns the cached report.
- `TestSmartCollectorPollDrives`: fake runner returns scan fixture and valid ATA/NVMe JSON; assert runner call args for scan (`--scan -j`) and drives (`-j -a -d sat /dev/sda`, `-j -a -d nvme /dev/nvme0`), `report.State=="ok"`, two drives with expected health/temp/wear/realloc, `CheckedAt==fixed now Unix`. Mutate a returned snapshot's `Drives[0].Device` and pointer value, then call `Snapshot()` again and assert cache unchanged (deep copy).
- `TestSmartCollectorPermissionAndErrors`: scan stderr `Permission denied` exit 2 → `permission_denied` with remedy; scan garbage JSON → `error`; scan device list with one pass + one permission error → `ok` with `Message` containing `1 of 2`, both rows present, permission remedy; scan all devices permission errors → `permission_denied`; scan all devices non-permission parse errors → `error`.
- `TestSmartCollectorRetriesWithoutType`: for device type `sat`, first call (args include `-d sat`) returns `"not-json"`, second call (args `-j -a /dev/sda`, no `-d`) returns ATA JSON → drive passed and exactly two drive calls. Also assert valid first JSON does not trigger retry.
- `TestSmartCollectorTimeout`: set `smartCommandTimeout = 20*time.Millisecond` (restore in `t.Cleanup`); fake scan succeeds, fake drive waits for `ctx.Done()` and returns `ctx.Err()`; `Poll` returns within ~1s with drive `Health=="unknown"`, `Error` containing timeout/deadline and non-empty `Remedy`. Add `TestSmartCappedBuffer`: writing `smartOutputLimit+1` bytes returns error and never retains more than the limit.
- `TestSmartCollectorLogTransitionsDedup`: replace `slog.SetDefault` with JSON handler writing to a buffer (restore in cleanup); fake missing-tool first poll twice → buffer contains `"msg":"smart status"` once with state `missing_tool`; then make scan/drive return failed health twice → new state `ok` log once plus `"msg":"smart drive"` once (not repeated). No serial/token fields appear.
- `TestSmartCollectorRunNoOverlap`: set interval ~5ms; fake runner's first scan blocks on a `release` channel while signaling `started`; call `Run` in goroutine, wait for `started`, sleep 20ms and assert no second scan started; release, wait for second scan call, cancel ctx and wait for `Run` to return. Track max concurrent `run` calls == 1.
- `TestAgentSmartDisabledAndAttach`: `New(Config{StatusFile: path})` with zero interval → `a.smart == nil`, status file contains `"smart_state": "disabled"`, `attachSmart` leaves `Smart` nil. `New(Config{SmartInterval: time.Minute, StatusFile: path2})` → `a.smart != nil`; configure `a.smart.lookPath`/`a.smart.run` fakes and call `a.smart.Poll(context.Background())` to cache a report, then assert `attachSmart(protocol.Metrics{CPU:1}).Smart.State` matches while CPU preserved.

- [ ] **Step 2: Implement `smart.go` and wire agent/CLI**

Implement per the behavior above. Keep `smart.go` focused on collector/runner; parser lives in `smart_parse.go`. Update `agent.go` Config/Agent/New/Run/session and `cmd/agent/main.go` flags/config. Use `slices`/`maps`/`cmp` where natural.

- [ ] **Step 3: Run SMART and existing agent tests**

Run: `go test ./internal/agent -run 'TestSmart|TestAgentSmart|TestParseSmart|TestStatus' -v && go test ./internal/agent`
Expected: PASS.

- [ ] **Step 4: Cross-build check**

Run:
```bash
GOOS=linux GOARCH=arm GOARM=7 go build -o /dev/null ./cmd/agent
GOOS=windows GOARCH=amd64 go build -o /dev/null ./cmd/agent
GOOS=darwin GOARCH=arm64 go build -o /dev/null ./cmd/agent
```
Expected: all succeed (no cgo, no platform-specific code in `smart.go`).

- [ ] **Step 5: Commit**

Run `gofmt -w internal/agent cmd/agent && make check`, then:
```bash
git add internal/agent/smart.go internal/agent/smart_test.go internal/agent/agent.go cmd/agent/main.go
git commit -m "feat(agent): poll smartctl in the background and attach SMART metrics"
```

---

### Task 4: Server Prometheus SMART gauges

**Files:**
- Modify: `internal/server/server.go` (`MetricsHandler`)
- Modify: `internal/server/server_test.go`

**Interfaces:**
- Consumes: `protocol.Metrics.Smart` from Task 1; existing `labels := fmt.Sprintf("machine=%q,name=%q,hostname=%q,os=%q", ...)`.
- Produces Prometheus text series (base labels are existing `labels`; per-drive labels append `,device=%q,model=%q`):
  - `roost_smart_available{labels} 1` when `Smart.State == "ok"`, else `0`, for any non-nil `Smart` report.
  - `roost_smart_health{base,device,model} 1` for `passed`, `0` for `failed`; omit for `unknown`.
  - `roost_smart_temperature_celsius{...} %g` when `TemperatureC != nil`.
  - `roost_smart_wear_percent{...} %g` when `WearPercent != nil`.
  - `roost_smart_reallocated_sectors{...} %d` when `ReallocatedSectors != nil`.
  - No `roost_smart_*` series when `Metrics.Smart == nil`.

- [ ] **Step 1: Write failing server metric tests**

Add to `internal/server/server_test.go`:
- `TestMetricsHandlerSmartGauges`: add machine, `srv.Hub.UpdateMetrics` with `Smart: &protocol.SmartReport{State:"ok", CheckedAt:1, Drives: []protocol.SmartDrive{...}}` where drive 1 `/dev/sda`, model `Samsung SSD 870`, health `passed`, temp `42.5`, wear `12`, realloc `8`; drive 2 `/dev/sdb`, model empty, health `failed`; drive 3 `/dev/nvme0`, health `unknown` with no values. Assert body contains:
  - `roost_smart_available{machine="<id>",name="box",hostname="",os=""} 1`
  - `roost_smart_health{...device="/dev/sda",model="Samsung SSD 870"} 1`
  - `roost_smart_health{...device="/dev/sdb",model=""} 0`
  - `roost_smart_temperature_celsius{...device="/dev/sda",model="Samsung SSD 870"} 42.5`
  - `roost_smart_wear_percent{...} 12`
  - `roost_smart_reallocated_sectors{...} 8`
  - no `roost_smart_health` line containing `/dev/nvme0` and no temp/wear/realloc lines for `/dev/sdb`.
- `TestMetricsHandlerSmartUnavailableAndNil`: missing_tool report emits `roost_smart_available{...} 0` and no `roost_smart_health`; a separate machine with `Smart:nil` contributes no `roost_smart_` lines; partial ok report with one failed drive still emits available `1`.

- [ ] **Step 2: Run tests to verify they fail**

Run: `go test ./internal/server -run TestMetricsHandlerSmart -v`
Expected: FAIL — missing metric series.

- [ ] **Step 3: Implement emission in `MetricsHandler`**

Add HELP/TYPE declarations once after `roost_idle_seconds` (or with related storage metrics) for the five series. Inside the machine loop after idle emission, if `mm.Smart != nil`, emit available and iterate drives per the exact rules above. Use `%g` for floats, `%d` for realloc count; keep existing label ordering.

- [ ] **Step 4: Run server metrics tests**

Run: `go test ./internal/server -run 'TestMetricsHandler' -v`
Expected: PASS.

- [ ] **Step 5: Commit**

Run `gofmt -w internal/server && make check`, then:
```bash
git add internal/server/server.go internal/server/server_test.go
git commit -m "feat(server): expose SMART storage gauges in Prometheus metrics"
```

---

### Task 5: Dashboard SMART drives card

**Files:**
- Modify: `web/static/app.js`
- Modify: `web/static/styles.css`

**Interfaces:**
- Consumes: machine detail `m.metrics.smart` JSON (`state`, `message`, `remedy`, `checked_at`, `drives[]` with fields from Task 1); existing `h()`, `card()` patterns and `.card.storage` styling.
- Produces: `smartCard(smart)` helper rendered from `detail(m)` after `storageTable(disks)` and before CPU history sparkline; always renders a SMART card on the detail page. No machine list changes.

**Rendering rules:**
- Card structure: `h("div", { class: "card storage smart" }, h("h2", {}, "SMART drives"), ...)`.
- Missing `smart` (older agent / not polled): paragraph `SMART status not collected yet` (`class:"muted"`). Never throw.
- Callout: when `smart.state !== "ok"` or `smart.message`/`smart.remedy` non-empty, render `h("div", { class: "notice smart-callout", role: "status" }, ...)` with message paragraph (if any) and remedy paragraph prefixed `Fix: ` (if any). This exposes missing_tool/permission_denied/error remediation and partial ok warnings.
- Drives table: if `smart.drives` non-empty, render a scrollable `.smart-table` with header row `.smartrow.head`: `Device`, `Model`, `Health`, `Temp`, `Wear`, `Reallocated`. Rows `.smartrow`:
  - device `d.device || "—"`, model `d.model || "—"` (truncate classes).
  - health badge: text `d.health || "unknown"`, class `badge on` for `passed`, `badge danger` for `failed`, `badge` otherwise.
  - temp: `d.temperature_c == null ? "—" : `${Number(d.temperature_c.toFixed(1))} °C``
  - wear: `d.wear_percent == null ? "—" : `${Number(d.wear_percent.toFixed(1))}%``
  - reallocated: `d.reallocated_sectors == null ? "—" : String(d.reallocated_sectors)`
  - numeric cells class `num`; if `d.error`/`d.remedy` non-empty, set row `title` and health badge `title` to joined `[d.error, d.remedy].filter(Boolean).join(" — ")`.
- If report exists with no drives and state `ok`: show muted `smart.message || "No SMART drives reported"` instead of an empty table.
- CSS: add `.smart-callout { margin: 8px 0 12px; padding: 8px 12px; border: 1px solid #d29922; border-radius: 8px; background: rgba(210, 153, 34, 0.08); }`, `.smart-callout p { margin: 2px 0; }`, `.smart-table { overflow-x: auto; }`, `.smartrow` grid with six columns (`minmax(90px,1fr) minmax(120px,1.2fr) 78px 88px 78px 108px`), gap 10px, padding 8px 14px, border-top, font-size 13px, min-width 680px; `.smartrow.head` matching `.diskrow.head` styling; `.smartrow .num { text-align: right; white-space: nowrap; }`. Reuse existing `.badge.on`, `.badge.danger`, `.truncate`, `.muted`.

- [ ] **Step 1: Implement `smartCard` and wire into `detail(m)`**

Add helper(s) near `storageTable`/`detail`; in `detail(m)` change the return to `h("div", {}, cards, storageTable(disks), smartCard(met.smart), spark)`. Keep DOM creation CSP-safe (no innerHTML/inline handlers).

- [ ] **Step 2: Add CSS**

Append the SMART card/table/callout rules to `web/static/styles.css` near the existing `.storage`/`.diskrow` section.

- [ ] **Step 3: Verify syntax and behavior**

Run: `node --check web/static/app.js`
Expected: exit 0.

Run `go test ./web ./internal/server` (embed package builds).
Expected: PASS.

Local smoke (using the existing visual workflow described in `AGENTS.md` / `tools/visual`): start a local server + local agent (this Mac has no `smartctl`), open the machine detail page or run `CHROME_PATH=... make visual`; confirm the detail page shows the **SMART drives** card with `smart: missing_tool`-style callout and remedy (install smartmontools 7.0+, `-smartctl`/PATH). If a host with `smartctl` is available, confirm passed/failed/unknown rows and `—` for missing values render without layout overflow.

- [ ] **Step 4: Commit**

```bash
git add web/static/app.js web/static/styles.css
git commit -m "feat(dashboard): show SMART drive health and remediation on detail page"
```

---

### Task 6: ADR-0021, operator docs, roadmap/status

**Files:**
- Create: `docs/adr/0021-smart-storage-status.md`
- Create: `docs/smart-status.md`
- Modify: `deploy/otel/README.md`
- Modify: `deploy/README.md`
- Modify: `AGENTS.md`
- Modify: `ROADMAP.md`

**Interfaces:**
- Consumes: all behavior from Tasks 1–5.
- Produces: operator/agent documentation and ADR index/status updates.

**Content requirements:**
- `docs/adr/0021-smart-storage-status.md`: header style matching existing ADRs (`# ADR-0021: External smartctl for storage health`, `- Status: Accepted`, `- Date: 2026-12-20`), Context (drive health, non-root agents, no smartmontools bundling), Decision (read-only existing `smartctl` 7.0+, background poll 30m with 5s per-command timeout and 1 MiB caps, cached in-memory report attached to metrics, normalized schema, remediation on detail/log/`-status`, Prometheus gauges, no serials, OS-specific privilege guidance), Consequences (no new Go deps/cgo; subprocess optional; no dashboard list/badge; no native fallback; status/log privacy), Alternatives considered (native OS APIs, bundling/auto-install, foreground/on-demand collection, server-side history).
- `docs/smart-status.md`: feature overview; install/use per OS (`smartmontools` 7.0+ never bundled; Linux package + read-only device permissions or sudoers wrapper via `-smartctl`; Windows install smartmontools, `PATH` or `-smartctl`, drive access needs admin/elevated task or privileged wrapper; macOS `brew install smartmontools`, PATH/`-smartctl`, device access privileges); flags/env/default/disable (`-smartctl`/`ROOST_SMARTCTL`, `-smart-interval`/`ROOST_SMART_INTERVAL`, `0` disables, invalid value exit 2); where remediation appears (machine detail SMART card, JSONL agent log `smart status`/`smart drive`, `roost-agent -status`); normalized fields/health/temperature/wear/realloc semantics and no serials; Prometheus series list and example PromQL; troubleshooting (missing tool, permission denied, old smartctl without `-j`, unsupported USB bridge appears as drive error row).
- `deploy/otel/README.md`: add the five `roost_smart_*` series to the Series block with labels `device`/`model` where applicable, and a short paragraph: `roost_smart_available` 1 when polling state ok else 0; health 1 passed/0 failed, unknown omitted; attribute gauges emitted when present; series absent for old agents/disabled polling; Grafana owns history.
- `deploy/README.md`: add a short **Agent SMART storage status** section (near installers/update channels) stating smartmontools 7.0+ is required on hosts, never installed by Roost, flags/env, disabled with `-smart-interval 0`, remediation surfaces, link to `../docs/smart-status.md`.
- `AGENTS.md`: add ADR-0021 row to ADR index; update architecture bullet (metrics include cached SMART availability/health/temperature/wear/realloc gauges; collector uses optional read-only `smartctl` 7.0+, background 30m, no new deps); update Current status P2 line with SMART shipped and ADR-0021. Add agent dependency-budget note that smartctl is an optional runtime subprocess, not a Go dependency.
- `ROADMAP.md`: change SMART checkbox from `[ ]` to `[x]` with summary: external read-only `smartctl` background poll (30m, 5s timeout, no auto-install), per-drive health/temp/wear/realloc in detail page + Prometheus, remediation in detail/log/`-status`, ADR-0021.

- [ ] **Step 1: Write ADR and operator docs**

Create `docs/adr/0021-smart-storage-status.md` and `docs/smart-status.md` with the required content.

- [ ] **Step 2: Update deployment, metrics, and project docs**

Edit `deploy/otel/README.md`, `deploy/README.md`, `AGENTS.md`, `ROADMAP.md` as listed. Keep Markdown links relative and valid.

- [ ] **Step 3: Verify docs and final checks**

Run:
```bash
git diff --check
make check
```
Expected: no whitespace errors; fmt/fix/vet/tests/lint/govulncheck all pass.

Also verify `grep -n "0021" AGENTS.md` shows the ADR index row, and `grep -n "SMART status for storage" -A3 ROADMAP.md` shows `[x]`.

- [ ] **Step 4: Commit**

```bash
git add docs/adr/0021-smart-storage-status.md docs/smart-status.md deploy/otel/README.md deploy/README.md AGENTS.md ROADMAP.md
git commit -m "docs: document SMART storage status and update roadmap"
```

---

## Final verification

- Run `make check` on the final branch: all Go tests, lint, govulncheck pass.
- Run `node --check web/static/app.js`.
- Cross-build agent for Linux armv7, Windows amd64, Darwin arm64; build armv7 server (`GOOS=linux GOARCH=arm GOARM=7 go build -o /dev/null ./cmd/server`).
- Review `git log --oneline` has one commit per task and `git status` is clean.
- Live smoke (when deploying): on the local Mac without `smartctl`, detail page shows missing-tool callout and `roost_smart_available 0`; `roost-agent -status` shows `smart: missing_tool — ... [remedy]`; on a host with smartmontools 7.0+ permitted, detail rows and Prometheus gauges populate. Do not install smartmontools from the agent or repo.
