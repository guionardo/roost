# Roost roadmap

Tracking the development milestones. Update this file in the same commit that
changes a status.

Legend: `[x]` done · `[~]` in progress · `[ ]` planned · `[-]` deferred

## Status at a glance

| Milestone | Scope | Status |
|-----------|-------|--------|
| M0 | Decisions and docs | done |
| M1 | Server control plane | done |
| M2 | Agent core (collectors, WSS, reconnect) | done |
| M3 | Dashboard live view | done |
| M4 | Processes on demand | done |
| M5 | Terminal relay (PTY/ConPTY) | done |
| M6 | Machine management and hardening | done |
| M7 | Prometheus/Grafana integration | done |
| M8 | Packaging and deployment | done |
| v2.0 | OIDC auth, roles and maintenance (implemented) | done |
| — | Deferred backlog | deferred |

Measured so far: release armv7 server **~7.6 MB**, agent **~7.2 MB**; macOS host
RSS **~15 MB**. NanoPi RSS under load still to measure.

## Live deployment

Snapshot of the operator's test deployment (2026-12-20):

- NanoPi NEO Air `192.168.88.55`: server `v0.0.28-test`; agents self-update from
  the signed manifest (currently v0.0.24–v0.0.28-test); server `:8080`,
  metrics `:9091`, systemd units for server and agent. Server runs in `local`
  auth mode; v2.0 OIDC/roles/maintenance code is available via configuration.
- `mauricio` (Windows) runs `v0.0.28-test` with the `RoostAgentIdle` GUI helper,
  active idle detection, and live PowerShell terminal; its executable embeds
  Roost/Guiosoft version properties.
- kube-prometheus-stack scrapes `192.168.88.55:9091` with a bearer token from the
  `roost-metrics` Secret; `up{job="roost"} == 1`.
- Server self-metrics are exposed on `/metrics` and `/api/server`; the dashboard
  shows uptime, RSS, goroutines, and GC. Live sample: ~6 MB RSS, 21 goroutines.
- Storage is per mounted filesystem with used/free/total; the detail page shows
  every mount. Live counts: NanoPi 1, guionote-hp 5, guionardo-mac 3,
  guiosoft-info 11.
- Process lists support server-side search by name/user/PID and offset/limit
  pagination; the dashboard has a search box and **Load more**.
- The server can trigger `check_update`; the dashboard has per-machine and bulk
  update-check buttons. Background update results are persisted per machine
  and the dashboard flags failed updates and outdated agent versions.
- Agent `-status` prints the local `status.json` (connection, idle error, last
  update result, paths) on hosts the server cannot reach. Windows idle helper
  updates automatically from signed manifest asset `windows/idle`.
- Dashboard live updates use an authenticated `/api/ws` refresh signal with a
  15-second polling fallback.
- Agent manifests are Ed25519-signed; the legacy signature let v0.0.17 agents
  update to v0.0.19 while the new sequence signature enforces replay protection.
- Replay test: a signed manifest with sequence `1` was rejected with 502
  (`older than last applied`); restoring the real manifest returned `up_to_date`.
- Terminal is per-machine opt-in; the NanoPi machine is enabled.
- Terminal occupancy is exposed as `terminal_busy`; the dashboard disables the
  action and shows **Terminal busy**, updating live when a session starts/ends.
- Agent logs are JSONL with 2 MiB × 3 rotation; the dashboard retrieves a tail
  through `get_logs` and shows a Time/Level/Message/Details table. Live files are
  present on NanoPi, guiosoft-info, and the Mac.
- Agent update channels: stable at the root and beta under `agents/beta`, with
  per-channel sequence files and installer flags.
- Six machines are registered (five online at the last check; `Benjamin PC` was
  still on `v0.0.23-test`). Windows code signing remains an open policy issue.
- `guiosoft-info` and `guionote-hp` were migrated from legacy root units under
  `/usr/local/bin` to the non-root installer and now run as the existing
  `guionardo` user; their terminals inherit `sudo`.
- Server RSS measured at **6.5 MB baseline** and **7.9 MB with 20 machines**
  (VmRSS, 8.0 MB peak) during a 15-agent load test; `control.json` was 5.6 KB.
- Grafana dashboard and `RoostMachineOffline` alert rule are loaded.
- Services run as `roost` (server) and `roost-agent` (agent); terminal sessions
  are non-root (ADR-0015).

## M0 — Decisions and docs (done)

- [x] ADRs 0001–0020 under `docs/adr/`
- [x] `AGENTS.md` contributor/agent guide
- [x] `SPECS.md` aligned (macOS agents, JSON control store)
- [x] Repo/name decision: Roost

## M1 — Server control plane (done)

- [x] Atomic JSON control store, 0600, debounced `last_seen` flush (ADR-0003)
- [x] bcrypt users + HS256 JWT cookie; per-machine token (SHA-256 hash) (ADR-0005)
- [x] In-memory hub: online state, latest metrics, sparkline ring (ADR-0004)
- [x] Agent WebSocket endpoint with bearer-token auth (ADR-0002)
- [x] `POST/GET /api/machines`, `DELETE /api/machines/{id}`, login/logout/me
- [x] Prometheus `roost_*` metrics handler on a separate listener (ADR-0004)
- [x] Embedded static dashboard (`go:embed`) (ADR-0013)
- [x] Store/auth tests; `go fix` + tests pre-commit gate; armv7 cross-build

## M2 — Agent core (done)

Goal: a real agent connects, identifies itself, and streams metrics.

- [x] `cmd/agent` flags: server URL, token, heartbeat/metrics intervals
- [x] Outbound WSS client, `Authorization: Bearer`, keepalive
- [x] Exponential-backoff reconnect forever
- [x] `register` payload: hostname, os, arch, version, hashed hardware id (`mid`)
- [x] Heartbeat loop
- [x] Collectors via `gopsutil/v4`: CPU, memory, disk, host/agent uptime
- [x] Metrics push loop
- [x] Cross-builds for linux (amd64/armv7), darwin (arm64/amd64), windows (amd64)

**Exit:** agent shows `online: true` in `/api/machines`, samples appear on
`/metrics`, and it reconnects after a server restart.

## M3 — Dashboard live view (done)

- [x] Login page and session handling
- [x] Machine list: online/offline, last seen, current CPU/mem/disk, agent version
- [x] Machine detail with sparkline from the hub ring (`GET /api/machines/{id}`)
- [x] Live updates via 5 s polling
- [x] Logout and error states
- [x] Headless visual check via Obscura (`make visual`)

**Exit:** LAN browser can log in and watch machines update with no build step.

## M4 — Processes on demand (done)

- [x] `get_processes` request/response with correlation IDs
- [x] Agent process collector, top-N by CPU (two-sample 200 ms window)
- [x] Server pending-response map with timeout
- [x] Dashboard process table, fetched on demand
- [x] Hub/collector tests and a process screenshot in the visual check

**Exit:** clicking a machine lists its processes without periodic cost.

## M5 — Terminal relay (PTY/ConPTY) (done)

- [x] Agent PTY via `creack/pty` on Linux/macOS and ConPTY on Windows 10 1809+ (HPCON `UpdateProcThreadAttribute` fixed; live-verified on `mauricio`)
- [x] `term_open`/`term_data`/`term_resize`/`term_close` relay
- [x] Server terminal WS; one session per machine lock
- [x] Vendored `xterm.js` + addon-fit UI (`make vendor-web`)
- [x] PTY and hub-session tests; terminal captured with Chrome

**Exit:** interactive shell from the dashboard on Linux/macOS/Windows; relay has unit tests.

## M6 — Machine management and hardening (done)

- [x] Create-machine UI (token shown once), delete/regenerate token
- [x] Regenerate/delete disconnect the current agent immediately
- [x] Login rate limiting (5 failures/min/IP), request size limits, idle timeout
- [x] Terminal authorization decided: any authenticated user (ADR-0007)
- [x] `/healthz` and build-time version stamping

**Exit:** operator can provision and revoke machines end-to-end.

## M7 — Prometheus/Grafana integration (done)

- [x] Prometheus `ScrapeConfig` for kube-prometheus-stack (collector is Helm/Flux-managed)
- [x] Document scrape setup and metrics listener exposure
- [x] Grafana dashboard ConfigMap (CPU/mem/disk/host+agent uptime/up)
- [x] PrometheusRule: `RoostMachineOffline` when `roost_up == 0`
- [x] Scrape the NanoPi (`192.168.88.55:9091`); verified `up{job="roost"} == 1`

**Exit:** Prometheus scrape and the Grafana dashboard/alert rule are live (alert
firing not yet observed).

## M8 — Packaging and deployment (done)

- [x] systemd units for server and agent (`deploy/nanopi/`)
- [x] Deploy notes and live install on the NanoPi NEO Air
- [x] Cloudflare Tunnel docs for WAN (`deploy/cloudflare-tunnel/`, ADR-0009)
- [x] Release builds: `make release` + tag-driven GitHub workflow
- [x] One-command agent install: `deploy/install-agent.sh` / `.ps1`
- [x] Server-hosted agent binaries/installers and dashboard-generated commands
- [x] Server-driven agent self-update (manifest + SHA-256; Unix)
- [x] Server and agent versions shown in the dashboard
- [x] Non-root service users and non-root terminal sessions (ADR-0015)

**Exit:** reproducible deploy on the board and one-command agent install.

**v1 scope complete.** Remaining work is in the deferred backlog.

## v2.0 — Public-internet auth (implemented)

- [x] Explicit `local` single-admin or `oidc` auth mode; local behavior unchanged (ADR-0005)
- [x] Generic OIDC Authorization Code + PKCE (Keycloak-compatible), ID-token role mapping, deny unmapped roles
- [x] Fixed roles `admin`/`operator`/`viewer` enforced server-side on HTTP and WebSocket; viewer read-only UI
- [x] Admin-only persistent maintenance mode; non-admin HTTP/WS blocked and live/terminal sockets closed
- [x] Session-expiring browser WebSockets; terminal sends `term_close` to the agent
- [x] Origin guard, CSP/security headers, OIDC throttling, secure cookies behind `-trust-proxy`
- [x] Keycloak and Cloudflare Tunnel setup documented in `deploy/README.md`

## Deferred backlog

Ordered by criticality: `P0` security/correctness, `P1` reliability/operations,
`P2` product/performance, `P3` tooling/housekeeping.

### P0 — security and correctness

- [x] Authenticate `:9091` with a bearer token (`-metrics-token` /
  `ROOST_METRICS_TOKEN`); the ScrapeConfig reads a `roost-metrics` Secret
- [x] Signed agent manifest (Ed25519) with an operator-held private key; rollback
  by republishing a previous signed manifest (ADR-0016)
- [x] Admin password change/rotation flow (`POST /api/password`, rotates the JWT
  secret and signs out all sessions)
- [x] Persist login rate-limit state across restarts; honor forwarded client IPs
  only with `-trust-proxy`

### P1 — reliability and operations

- [x] Windows agent self-update (rename + scheduled-task restart; ADR-0014)
- [x] Per-machine terminal allowlist, default off, with dashboard toggle (ADR-0007)
- [x] Validate the control-store flush interval against eMMC endurance (ADR-0003:
  ~1.6 MB/day at 20 machines; 5 min kept)
- [x] Measure server RSS on the NanoPi under load (6.5 MB baseline, 7.9 MB with
  20 machines, 8.0 MB peak)
- [x] Test cross-built agents live: all five agents are online on `v0.0.8-test`
  (Linux, macOS, Windows), including 15 darwin load-test agents
- [x] Rolled the v0.0.8 Windows agent out once with the installer; automatic
  updates are now enabled
- [x] Migrated the legacy root Linux agents (`guiosoft-info`, `guionote-hp`) to
  the non-root installer (`roost-agent`, `/usr/local/lib/roost-agent`)
- [x] Reinstalled `guiosoft-info` and `guionote-hp` with `--user guionardo`; the
  terminal runs as the existing login user and can use sudo

### P2 — product and performance

- [x] Agent update channels: stable (`manifest.json`) and beta
  (`beta/manifest.json` + `/download/agent/beta/...`) with per-channel sequence
  files and installer `--channel`/`-Channel` support
- [x] Update replay/rollback protection: dual-signed monotonic sequence and a
  persisted high-water mark; old manifests rejected (ADR-0019)
- [x] Agent event log: JSONL start/stop, update, command, terminal, and error
  events with 2 MiB × 3 rotation; `get_logs` tail retrieval and dashboard card
  (ADR-0020, `v0.0.20-test`)
- [x] Windows ConPTY terminal (Windows 10 1809+): CreatePseudoConsole,
  resize/close, `%COMSPEC%`; HPCON attribute fixed and live-verified in PowerShell on `mauricio` (ADR-0007)
- [-] Windows code signing / Device Guard: the unsigned agent executable is
  blocked by policy on `mauricio`; evaluate SignPath/Certum/self-signed signing
  and the required publisher/hash policy exception. See
  [`docs/windows-code-signing.md`](./docs/windows-code-signing.md).
- [x] Windows: optional dedicated non-admin agent account via
  `install-agent.ps1 -User <existing> | -CreateUser [-User <local-name>]`;
  rejects Administrators members, grants S4U batch-logon right, resets managed
  directory/token ACLs, keeps `RoostAgentIdle` in the interactive installer
  session; default remains installing user with admin warning (ADR-0015)
- [x] Friendly terminal-busy state: `terminal_busy` in the machine view, disabled
  **Terminal busy** action, and live updates when sessions start/end
- [x] Terminal reconnect/resume after a browser or network drop: 2-minute
  grace, 128 KiB in-memory byte-offset replay, per-session resume token +
  `sessionStorage`/`terminal_session_id`, page-refresh **Resume terminal**,
  explicit close endpoint, maintenance/JWT-expiry/agent-disconnect termination
  (ADR-0007)
- [-] Multiple terminal sessions per machine
- [x] Agent file transfer: opt-in `file_transfer_allowed` per machine,
  `os.Root` configured roots (`-transfer-root`/`ROOST_TRANSFER_ROOTS`, no
  defaults; `-transfer-max-bytes` default 100 MiB), list/stat/download/upload
  with 64 KiB seq/ack chunks, temp+SHA-256 commit (`os.Root.Link` no-clobber or
  explicit `Rename` overwrite), 1/machine + 4 global caps, metadata-only audit,
  maintenance/disable/JWT/agent-reset cancellation, remote/CLI editable roots
  (`roost-agent transfer-roots`, `/api/machines/{id}/files/roots`, Files roots
  editor) with new-machine setup instruction, dashboard file browser and
  pure-JS checksum verification (ADR-0018)
- [x] Remote agent server address switch between LAN and tunnel URLs from the
  machine detail page (`PUT /api/machines/{id}/server-url`, persisted
  `server-url.json`, token-checked `/agent/probe` before saving; ADR-0022)
- [x] User idle time detection: active/inactive/unknown in dashboard, 5 min
  threshold, idle module (Linux/macOS) + interactive-session GUI helper
  `roost-agent-idle.exe` (Windows), auto-updated via signed manifest asset
  `windows/idle`, Grafana panels (ADR-0010)
- [x] Foreground process detection: best-effort application/process name on the
  agent (`Metrics.Foreground`), Linux X11 EWMH + `/proc`, macOS `lsappinfo`,
  Windows interactive idle helper foreground window; 2 s timeout/in-flight
  guard, no window titles, dashboard Activity detail + `-status` +
  `roost_foreground_info` gauge, help documentation (ADR-0010;
  [#4](https://github.com/guionardo/roost/issues/4))
- [x] Server self-metrics (Go runtime, RSS, goroutines) on `/metrics`, `/api/server`,
  and the dashboard server line
- [x] Per-filesystem storage: used/free/total for every real mount, with
  `device`/`mountpoint` Prometheus labels and a dashboard storage table
- [x] SMART status for storage: external read-only `smartctl` 7.0+ background
  poll (30m, 5 s timeout, no auto-install), per-drive health/temperature/wear/
  reallocated sectors in dashboard detail + `roost_smart_*` Prometheus gauges,
  and install/permission remediation in detail/log/`-status` (ADR-0021)
- [x] Frontend troubleshooting/help page (`#/help` and `#/help/<topic>`)
  with setup/permission guides for agents, terminal, file transfer, SMART,
  server address, Windows accounts, and auth/roles, linked from detail/setup
  surfaces ([#5](https://github.com/guionardo/roost/issues/5))
- [x] Dashboard live updates over authenticated `/api/ws` refresh signal; 15 s
  polling fallback
- [x] Process list search/pagination: agent-side name/user/PID filter, offset/limit
  pages, dashboard search and **Load more**
- [x] Server-triggered `check_update` with per-machine and bulk dashboard actions;
  `update_status` acknowledgments in `v0.0.17-test`
- [x] Update failure/outdated detection and local agent diagnostics: background
  update results persisted per machine, dashboard failed/update-available state,
  `roost-agent -status` local `status.json` (connection, idle/update errors, paths)
- [x] Improve process CPU sampling accuracy: 500 ms two-sample window
- [-] OTLP push exporter fallback if the collector cannot scrape the server (ADR-0004)
- [-] Optional direct TLS (`-tls-cert`/`-tls-key`) when not behind Cloudflare Tunnel (ADR-0009)
- [x] Multi-user roles and OIDC auth for v2.0: local single-admin or OIDC with
  `admin`/`operator`/`viewer`, maintenance mode, session-expiring WebSockets
  and public-internet hardening (ADR-0005, `deploy/README.md`). No per-machine
  user ACLs: admin/operator control every machine, viewers view everything.

### P3 — tooling and housekeeping

- [x] Investigate Obscura's missing PTY/WebSocket output: Obscura 0.2.9 has no
  runtime WebSocket/SSE client (its shim fires `open`, drops sends, never
  connects); terminal capture stays Chrome-only (`CHROME_PATH`)
- [x] Project README with quickstart, download links, and deployment notes
- [x] Tag-driven GitHub release workflow for server/agent assets with build
  provenance attestations and optional Windows Authenticode signing
- [x] Windows executable version properties (`RT_VERSION`) embedded via pinned
  `go-winres` during release: product/company/description/copyright/original
  filename and numeric FileVersion + release ProductVersion
- [x] Add `govulncheck` and `golangci-lint` (modernize) to `make check` and CI
- [x] Pre-commit hook: detect `go fix` changes to untracked Go files
- [-] Run the visual check in CI, with Chrome as a reference renderer
- [-] Android agent
- [-] Session recording (out of v1 scope)
- [-] Rename the checkout directory from `mesh-lab` to `roost`

## Working agreement

- One milestone is a releasable slice; keep exit criteria small.
- Every commit passes `make check` (gofmt, `go fix`, vet, tests).
- Architecture changes update or add an ADR.
