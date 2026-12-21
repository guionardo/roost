# AGENTS.md

Guidance for agents working in this repository. Read this before changing code.

## What this is

**Roost** — a self-hosted monitoring and remote-access system for machines on a
LAN (and reachable remote machines). A lightweight Go **agent** runs on each
monitored host and reports to one Go **server** that serves a web dashboard and
relays interactive terminals.

- Module: `github.com/guionardo/roost`
- Binaries: `roost` (server), `roost-agent` (agent)
- Module starts at `go 1.27.5`; agents target Linux, Windows and macOS; the
  server targets Linux.

The product spec lives in [`SPECS.md`](./SPECS.md) and the development plan in
[`ROADMAP.md`](./ROADMAP.md). Architectural decisions live as ADRs in
[`docs/adr/`](./docs/adr/) — **read the relevant ADR before changing a decision,
and add or amend one when you make a new one.** ADRs prevail where they diverge
from `SPECS.md`.

## Repository layout

```
cmd/server/        roost server entrypoint
cmd/agent/         roost-agent entrypoint
cmd/agent-manifest/ generates dist/manifest.json for agent self-update
internal/protocol/ shared wire types (Envelope + payloads)
internal/server/   control plane: auth, control store, hub, HTTP, terminal relay
internal/agent/    collectors, PTY, WSS client, updater
web/               dashboard asset package (embed.go)
web/static/        plain HTML/JS/CSS + vendored xterm.js, embedded with go:embed
deploy/            systemd units, installers, Cloudflare and metrics assets
tools/visual/      Obscura/Puppeteer screenshot check (dev only)
docs/adr/          architecture decision records
```

Keep server-only and agent-only packages apart. `cmd/server` **must never**
import collector, PTY, or other agent-only packages — that would pull them into
the server binary (ADR-0001).

## Build, test, run

```bash
go build ./...                                   # both binaries
go build -o roost ./cmd/server
go build -o roost-agent ./cmd/agent
go test ./...

make check          # gofmt + go fix + go vet + go test + golangci-lint + govulncheck
make hooks          # enable the versioned hook: git config core.hooksPath .githooks
make release VERSION=v0.1.0  # cross-build dist/ binaries + manifest + SHA256SUMS

# no dashboard build step: plain static assets embedded via go:embed
# refresh vendored xterm.js when needed
make vendor-web

# low-spec server target (NanoPi NEO Air: 32-bit ARMv7, no cgo)
GOOS=linux GOARCH=arm GOARM=7 go build -ldflags="-s -w" -o roost ./cmd/server

# agent cross-builds
GOOS=linux   GOARCH=amd64 go build -o roost-agent ./cmd/agent
GOOS=darwin  GOARCH=arm64 go build -o roost-agent ./cmd/agent
GOOS=darwin  GOARCH=amd64 go build -o roost-agent ./cmd/agent
GOOS=windows GOARCH=amd64 go build -o roost-agent.exe ./cmd/agent
```

Run the server with `GOGC=50` and `GOMEMLIMIT=64MiB` (or rely on
`runtime/debug.SetMemoryLimit`) on low-spec hardware.

## Auth configuration (ADR-0005)

- `-auth-mode local|oidc` (`ROOST_AUTH_MODE`, default `local`): local is the
  unchanged single-admin bcrypt login; oidc uses Keycloak/OpenID Connect.
  Modes are mutually exclusive; there is no mixed login.
- OIDC flags with `ROOST_OIDC_*` env fallbacks: `-oidc-issuer`, `-oidc-client-id`,
  `-oidc-redirect-url`, `-oidc-role-claim` (default `realm_access.roles`),
  `-oidc-role-map` (comma-separated `claimValue=role`, default identity map
  for `admin`/`operator`/`viewer`; a custom map replaces it), `-oidc-provider-name`
  (default `SSO`). The client secret comes only from `ROOST_OIDC_CLIENT_SECRET`
  or `-oidc-client-secret-file` (file takes precedence); never argv.
- `-trust-proxy` / `ROOST_TRUST_PROXY=1` honors `X-Forwarded-Proto`,
  `CF-Connecting-IP`, `X-Real-IP`, `X-Forwarded-For` behind a trusted reverse
  proxy/Cloudflare Tunnel; leave it off for direct LAN access.
- Roles: `admin` and `operator` share machine control (including terminal);
  `viewer` is read-only; `admin` also toggles maintenance and changes the local
  password. Unmapped OIDC roles are denied with 403 and no session cookie.
- Maintenance: admin-only `POST /api/maintenance {"enabled":bool}`, persisted in
  `control.json`; non-admin requests get 503 `{"error":"maintenance mode"}` and
  open non-admin WebSockets are closed.
- Keycloak/client setup and secret handling are in
  [`deploy/README.md`](./deploy/README.md#authentication).

## Visual check (dev only)

The dashboard is validated with [Obscura](https://github.com/h4ckf0r0day/obscura),
a lightweight CDP headless browser — no Chrome/Playwright needed. It is not part
of the release path.

1. Install the Obscura binary from its GitHub releases and run:
   `obscura serve --port 9222 --allow-private-network`
2. Start the server and an agent (get a token from `POST /api/machines`).
3. Capture login, list, token, detail, processes and terminal screenshots:

```bash
make visual        # .visual/{01-login,02-list,02b-add-machine,02c-token,
                   #          03-detail,04-processes,05-terminal,
                   #          06-help,06b-help-smart}.png
```

Override `BASE`, `ROOST_USER`, `ROOST_PASS`, `CDP`, or set `CHROME_PATH` to use
local Chrome instead of Obscura. Terminal capture requires `CHROME_PATH`:
Obscura renders xterm but its WebSocket is a stub (fires `open`, never connects
or delivers frames), so no live PTY output (nor `/api/ws` refresh).

## Hard constraints (do not regress)

- **No cgo.** The server builds for `linux/arm` GOARM=7.
- **Server RSS budget < 50 MB** with ~20 machines connected. Measured at
  **~7.9 MB** (VmRSS) with 20 machines on the NanoPi; re-measure after changes
  that touch the hub or metrics ring.
- **No disk writes on hot paths.** Control data is a single JSON file; metrics
  and `last_seen` stay in memory (ADR-0003, ADR-0004).
- **Non-root services.** Linux server `roost`; the agent runs as an existing
  non-root login user (`--user`, default `$SUDO_USER`) and the terminal inherits
  that user's sudo rights. The fallback `roost-agent` system user keeps the
  hardened unit (ADR-0015).
- **No SQLite, no ORM, no config framework.** Stdlib first.
- **No Node.js in the release path.** The dashboard is plain static assets
  (ADR-0013); `go build` alone produces the complete binary.
- **Dependencies are a budget.** Server-side allow-list: `gorilla/websocket`,
  `golang-jwt/jwt/v5`, `golang.org/x/crypto` (bcrypt),
  `github.com/coreos/go-oidc/v3` (with transitive `go-jose/v4`), and
  `golang.org/x/oauth2` (ADR-0005). Agent may additionally use
  `github.com/shirou/gopsutil/v4`, `github.com/creack/pty`,
  `github.com/guionardo/go/mid` (ADR-0012), and `github.com/lextoumbourou/idle`
  with its transitive `purego`, `godbus/dbus/v5`, and the directly imported
  `jezek/xgb` for foreground-window lookup (ADR-0010).
  Anything else needs an ADR. The optional read-only `smartctl` subprocess
  (smartmontools 7.0+, ADR-0021) is a runtime tool, not a Go dependency.
- **No `release` package from `guionardo/go`** — it cannot build as a dependency
  (the swapper binaries are generated, not committed).

## Architecture in one breath

- Agent dials **outbound WSS** to the server with a per-machine bearer token; the
  server never dials agents (ADR-0002). The agent server address can be changed
  remotely by operator/admin (`PUT /api/machines/{id}/server-url` or machine
  page **Change server**): it probes `/agent/probe` with the token, persists
  `server-url.json` beside its log/status (overrides `-server`), and reconnects
  (ADR-0022). Offline machines expose no live metrics or ring: the API omits
  `metrics`/`ring`, Prometheus emits only `roost_up 0` and
  `roost_last_seen_seconds`, and the dashboard shows `—`/`unknown` until fresh
  samples arrive (ADR-0004).
- Every frame is a JSON envelope `{type, id, data}`; terminal bytes are base64
  inside `data`.
- Control plane (users, machines, token hashes) is one atomic JSON file at
  `data/control.json`, mode 0600 (ADR-0003).
- Metrics are **ephemeral**: latest sample + a short in-memory ring per machine.
  Durable history is Grafana's job; a Prometheus scraper (kube-prometheus-stack
  in the live deployment) pulls `/metrics` with a bearer token from
  `ROOST_METRICS_TOKEN` (ADR-0004). The same endpoint exposes server uptime,
  goroutines, RSS, heap, and GC counters. Disk metrics are emitted per mounted
  filesystem with `device`, `mountpoint`, and `fstype` labels. Optional
  read-only `smartctl` polling (smartmontools 7.0+, default 30m,
  `-smart-interval 0` disables) attaches cached per-drive
  health/temperature/wear/reallocated-sector gauges (`roost_smart_*`), with
  install/permission remediation on the detail page, agent log, and `-status`
  (ADR-0021).
- Sessions are HS256 JWTs (12 h, `sub`/`name`/`role`/`auth_mode` claims) in
  `HttpOnly` `SameSite=Lax` cookies (`Secure` over TLS or trusted-proxy HTTPS);
  agent tokens are 32-byte random secrets stored only as SHA-256 hashes
  (ADR-0005). Local mode is the single-admin bcrypt login; OIDC mode uses
  Authorization Code + PKCE via `go-oidc`/`x/oauth2` with state/nonce cookies and
  maps ID-token role claims to `admin`/`operator`/`viewer` (highest wins,
  unmapped denied 403). Viewers are read-only; admin/operator control machines
  and terminal. Local password change rotates the JWT secret and signs out every
  session; it and local login are disabled in OIDC mode.
- Maintenance mode is a persistent admin-only flag (`POST /api/maintenance`);
  while on, non-admin HTTP/WS get 503 `{"error":"maintenance mode"}`, open
  non-admin live/terminal WebSockets are closed (terminal sends `term_close` to
  the agent and terminates detached non-admin terminal sessions too), and admins
  are unaffected. Browser WebSockets also close at JWT expiry through the same
  connection registry, and detached terminal sessions expire with the owner JWT.
- `/healthz`, `/api/auth/config` and `/download/...` are unauthenticated; local
  login failures and OIDC login/callback attempts are limited to 5 per minute per
  client IP and persisted across restarts. Origin is checked on state-changing
  `/api`/`/auth` requests and WebSocket upgrades; responses carry CSP and
  security headers. Forwarded client headers are honored only with
  `-trust-proxy`.
- Dashboard is plain HTML/JS under `web/static`, embedded with `go:embed`
  (ADR-0013); it shows the server version, a server runtime line
  (uptime/RSS/goroutines/GC), each machine's agent version, a detail-page
  table of every mounted filesystem with used, free, and total bytes, each
  machine's activity state (`active` under 5 min idle / `inactive` /
  `unknown`) in the list and detail page, and an agent log table. Live updates
  arrive over an authenticated `/api/ws` refresh signal, with a 15-second poll
  as fallback.
- Terminal is a PTY relay on Linux/macOS and ConPTY on Windows 10 1809+;
  one session per machine, each machine requires `terminal_allowed` (default
  off) and the dashboard shows **Terminal busy** / **Resume terminal** while a
  session is active (ADR-0007). Browser WS drops keep the PTY for a 2-minute
  grace with a 128 KiB in-memory byte-offset replay buffer; `term_ready`
  carries a 32-byte random resume token, and tab-scoped `sessionStorage` +
  `terminal_session_id` drive auto-reconnect or page-refresh resume. Explicit
  Close uses `term_close` or `POST /api/machines/{id}/terminal/close`;
  maintenance, JWT expiry, agent disconnect, PTY exit and grace expiry
  terminate sessions (including detached non-admin sessions).
- File transfer is opt-in per machine (`file_transfer_allowed`, default off,
  operator/admin only) and only serves configured agent roots
  (`-transfer-root`/`ROOST_TRANSFER_ROOTS` bootstrap roots plus editable
  `transfer-roots.json` roots changed via `roost-agent transfer-roots
  list|add|remove|clear` or remote `GET`/`PUT /api/machines/{id}/files/roots`
  and the Files roots editor, live-reloaded on next operation; no defaults;
  `-transfer-max-bytes` default 100 MiB). 64 KiB raw chunks stream through the agent WebSocket with
  seq/ack flow control, bounded channels, one active transfer per machine and
  four server-wide; server stages nothing on disk. All paths go through
  `os.Root` (reject outside roots/`..`/symlink escapes); uploads write 0600
  temp files, server+agent SHA-256/size verify, then commit via atomic
  `os.Root.Link` for no-clobber (default) or `Rename` for explicit overwrite;
  downloads pre-hash, verify the final chunk before writing it, and expose
  `X-Roost-SHA256` verified by pure-JS dashboard SHA-256. Maintenance,
  allowlist disable, JWT expiry, agent reset/disconnect and request abort cancel
  active transfers (`file_cancel`); logs carry metadata only (ADR-0018).
- Process lists are on demand: the agent filters by name, user, or PID before
  applying offset/limit; the dashboard has a search box and **Load more**.
- Agent event logs are JSONL with size rotation (2 MiB × 3) under the service
  user's state directory; `GET /api/machines/{id}/logs` asks the agent for a tail
  and the dashboard renders it as a time/level/message/details table.
- The server hosts agent binaries, installers and `manifest.json` under
  `-agents-dir`; `/download/...` is unauthenticated (public artifacts).
- Agents self-update from `/download/agent/manifest.json`; the manifest is
  Ed25519-signed and the binary SHA-256 is verified (ADR-0014, ADR-0016).
  A separately signed monotonic sequence is persisted by the agent and rejects
  replayed/older manifests (ADR-0019).
  The server can send `check_update`; `v0.0.17+` agents reply with
  `update_status` (`up_to_date`/`updating`/`failed`), and the dashboard has
  per-machine and bulk update-check buttons. Agents also report background
  update results; the server persists the last `update` record per machine in
  `control.json` and the dashboard shows failed updates and version mismatches
  (`latest_version`/`update_available`). Windows uses rename + an
  installer-generated wrapper loop; the scheduled task restart policy is a
  backup. Pre-v0.0.8 Windows agents need one installer rollout before
  self-update works. Windows also needs the `RoostAgentIdle` at-logon helper
  task (registered by `install-agent.ps1` once) for local console idle
  detection; the GUI helper is the signed manifest asset `windows/idle` and is
  refreshed by agent self-updates automatically. Windows release binaries embed
  `RT_VERSION` properties (Guiosoft / Roost Agent / version) generated with
  pinned `go-winres` at release time. `install-agent.ps1` defaults to the
  installing user (S4U limited) and supports `-User`/`-CreateUser` for a
  dedicated non-admin account, resetting managed ACLs/token access and granting
  `SeBatchLogonRight` while keeping the idle helper in the interactive user
  session (ADR-0015).
- Local agent diagnostics: `roost-agent -status` prints the on-host status file
  (next to the log file, `status.json`) without needing token/network — version,
  server/channel, connection state and last error, idle value/error, and last
  update status/error. The agent writes this file on state changes and metrics
  ticks; a stale/missing file indicates the agent is not running.
- Linux server runs as `roost`; the agent runs as an existing non-root login
  user (fallback `roost-agent`). The terminal inherits that user; the token is
  read from a `0600` config via the environment, not argv (ADR-0015).

## Conventions

- **Before every commit run `make check`** (`gofmt`, `go fix`, `go vet`,
  `go test`, `golangci-lint` with `modernize`, `govulncheck`); the versioned
  `.githooks/pre-commit` runs the fast subset (`gofmt`, `go fix`, `go vet`,
  `go test`) after `make hooks`. Keep code gofmt-clean and modernized with
  `go fix`.
- Write modern Go (Go 1.27): `slices`/`maps`/`cmp`, `min`/`max`, range-over-int,
  `new(val)`, `errors.AsType`, `strings.SplitSeq`, `t.Context()` in tests.
- Comment only the *why* the code cannot show; keep it to one line.
- Errors are returned, wrapped with context, and logged once at the boundary.
- Bound every queue and buffer; drop-oldest rather than grow without limit.
- Validate at trust boundaries (HTTP input, WS frames, token checks); trust
  internal calls.
- Non-trivial logic (parsers, auth, ring buffers, relay) ships with a small
  table-driven unit test.

## ADR index

| ADR | Decision | Status |
|-----|----------|--------|
| [0001](./docs/adr/0001-single-module-two-binaries.md) | Single module, two binaries | Accepted |
| [0002](./docs/adr/0002-agent-initiated-wss.md) | Agent-initiated outbound WSS | Accepted |
| [0003](./docs/adr/0003-json-control-store.md) | JSON control store, no SQLite | Accepted |
| [0004](./docs/adr/0004-ephemeral-metrics-grafana-history.md) | Ephemeral metrics; Grafana owns history | Accepted |
| [0005](./docs/adr/0005-auth-users-and-machine-tokens.md) | Local/OIDC auth, roles, maintenance; per-machine tokens | Accepted |
| [0006](./docs/adr/0006-embedded-vue-dashboard.md) | Embedded Vue dashboard | Superseded by 0013 |
| [0007](./docs/adr/0007-terminal-relay.md) | PTY/ConPTY terminal relay with bounded resume, operator/admin only | Accepted |
| [0008](./docs/adr/0008-low-spec-target.md) | Low-spec (NanoPi NEO Air) contract | Accepted |
| [0009](./docs/adr/0009-tls-termination.md) | LAN HTTP + Cloudflare Tunnel for WAN | Accepted |
| [0010](./docs/adr/0010-activity-detection.md) | Best-effort activity detection | Accepted |
| [0011](./docs/adr/0011-project-name-roost.md) | Project name: Roost | Accepted |
| [0012](./docs/adr/0012-reuse-guionardo-go.md) | Reuse `guionardo/go` (`mid` only) | Accepted |
| [0013](./docs/adr/0013-plain-html-dashboard.md) | Embedded plain HTML/JS dashboard | Accepted |
| [0014](./docs/adr/0014-agent-self-update.md) | Server-driven agent self-update | Accepted |
| [0015](./docs/adr/0015-non-root-service-users.md) | Non-root service users and terminal boundary | Accepted |
| [0016](./docs/adr/0016-signed-agent-manifests.md) | Ed25519-signed agent manifests | Accepted |
| [0017](./docs/adr/0017-process-search-pagination.md) | Agent-side process search and pagination | Accepted |
| [0018](./docs/adr/0018-agent-file-transfer.md) | Agent file transfer with rooted chunk relay | Accepted |
| [0019](./docs/adr/0019-update-replay-protection.md) | Signed sequence update replay protection | Accepted |
| [0020](./docs/adr/0020-agent-event-log.md) | Agent event log with size rotation and retrieval | Accepted |
| [0021](./docs/adr/0021-smart-storage-status.md) | External smartctl for SMART storage health | Accepted |
| [0022](./docs/adr/0022-remote-agent-server-url.md) | Remote agent server address switching | Accepted |

## Current status

- M1–M8 are implemented; **v1 scope is complete**. Roost is live on the NanoPi
  (server `v0.0.28-test`; agents self-update from the signed manifest, currently
  v0.0.24–v0.0.28-test; `mauricio` runs `v0.0.28-test` with active idle helper
  and working PowerShell terminal); see `ROADMAP.md`.
- **v2.0 auth** is implemented: explicit local/OIDC modes, `admin`/`operator`/
  `viewer` roles, Keycloak-compatible role mapping, admin maintenance mode,
  session-expiring WebSockets, Origin guard, CSP/security headers and OIDC
  throttling (ADR-0005, `deploy/README.md`).
- The P0 and P1 backlogs are closed. Product work is P2–P3.
- P1: Windows self-update and the per-machine terminal allowlist shipped in
  `v0.0.8-test`; 20-machine RSS measured at ~7.9 MB; the 5-minute control-store
  flush is far inside eMMC endurance.
- The Linux agents run as the existing `guionardo` user; the terminal inherits
  its home and `sudo` rights.
- P2: server self-metrics and multi-filesystem storage shipped in `v0.0.10-test`;
  process search/pagination in `v0.0.12-test`; server-triggered update checks in
  `v0.0.14-test`; update-status acknowledgments in `v0.0.17-test`; live
  dashboard refresh in `v0.0.15-test`; terminal-busy state in `v0.0.18-test` and
  bounded terminal reconnect/resume (2-minute grace, 128 KiB replay, resume
  token, explicit close endpoint; ADR-0007) in the SMART follow-up release;
  update replay protection in `v0.0.19-test`; rotating agent logs and table
  viewer in `v0.0.20-test`; stable/beta update channels and a 500 ms process CPU
  window in `v0.0.22-test`; Windows ConPTY in `v0.0.23-test`; `/metrics`,
  `/api/server`, and the dashboard show server runtime and every mounted
  filesystem's used/free/total bytes; user idle-time and foreground-application
  detection are best-effort (5 min threshold, app/process name only — never
  window titles; Linux X11, macOS lsappinfo, Windows interactive idle helper;
  auto-updated from signed manifest asset `windows/idle`, `roost_idle_seconds` +
  `roost_foreground_info` + Grafana panels; ADR-0010); the dashboard shows failed/outdated agent updates, agents expose
  local `-status` diagnostics, and Windows executables embed version properties;
  SMART storage status comes from an existing `smartctl` 7.0+ (background 30m
  poll, no auto-install, remediation on detail/log/`-status`, `roost_smart_*`
  gauges; ADR-0021); agent file transfer is opt-in per machine over configured
  `os.Root` roots with 64 KiB seq/ack chunks, temp+checksum commit, atomic
  no-clobber link or explicit overwrite, 1/machine + 4 global caps, lifecycle
  cancellation, remote/CLI editable roots and new-machine setup instruction,
  and pure-JS download checksum verification (ADR-0018); operators/admins can
  switch an online agent's server address from the machine page or
  `PUT /api/machines/{id}/server-url`; the agent validates the candidate with a
  token-bearing `/agent/probe`, saves `server-url.json` (0600, overrides the
  startup `-server`) and reconnects (ADR-0022).
- Out of v1 scope: session recording, multi-server, plugins, MQTT, ACME
  automation, local time-series storage. See `SPECS.md` §2.
