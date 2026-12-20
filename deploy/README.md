# Deployment assets

| Path | Purpose |
|------|---------|
| `install-agent.sh` | One-command agent install on Linux (systemd) and macOS (launchd) |
| `install-agent.ps1` | One-command agent install on Windows (scheduled task) |
| `nanopi/` | systemd units and board notes for the NanoPi NEO Air |
| `cloudflare-tunnel/` | WAN exposure with Cloudflare Tunnel |
| `otel/` | Prometheus `ScrapeConfig` and scrape docs |
| `prometheus/` | alert rules |
| `grafana/` | dashboard ConfigMap |

## Service users

- Linux: the agent runs as an existing non-root login user, selected with
  `--user` or defaulting to `$SUDO_USER`. The terminal inherits that user's
  home and `sudo` rights. Without an existing user the installer creates the
  hardened `roost-agent` system user, whose terminal cannot sudo.
- macOS: the agent runs as the installing user (launchd).
- Windows: the `RoostAgent` scheduled task runs at startup as the installing
  user with a limited token (not `SYSTEM`, `LogonType S4U`) by default. For a
  dedicated non-admin identity, pass `-User NAME` with an existing account or
  `-CreateUser` to create/reuse local `roost-agent` (combine `-CreateUser -User
  NAME` for a custom local name). Explicit accounts must not be members of the
  local Administrators group; the installer grants the account
  `SeBatchLogonRight` for S4U, resets ACLs on the managed `agent`/`logs`
  directories, and makes `agent-token` readable only by that account, `SYSTEM`
  and Administrators. A newly created account gets a random unreported password
  that the S4U task does not need. `RoostAgentIdle` stays in the installing
  user's interactive session (granted access to `logs\idle` and the helper
  executable), because only that session can read console input idle time. With
  a dedicated agent account, the dashboard terminal, file-transfer roots,
  process visibility and SMART access run as that account — grant it access to
  the chosen roots/drives you want to manage. Re-running the installer with a
  different account resets the managed directory/token ACLs for the new one.
  The task has no execution time limit and restarts up to three times after a
  self-update. The installer also registers `RoostAgentIdle`, an at-logon
  interactive task running the GUI-subsystem
  helper `roost-agent-idle.exe` in the user session so local console idle time
  is available to the session-0 main agent without opening a console window.
  Re-run `install-agent.ps1` once on existing Windows hosts to add the helper
  task. After that, agent self-updates also refresh `roost-agent-idle.exe` from
  the signed manifest's `windows/idle` asset (the running helper keeps serving
  until the next logon), so helper updates no longer need an installer re-run.
- Legacy Linux installs that run `/usr/local/bin/roost-agent` as root are not
  non-root. Re-run `install-agent.sh` (as sudo) to migrate them to an existing
  login user or the hardened `roost-agent` fallback.

## Authentication

Roost runs in one explicit auth mode (ADR-0005):

- `local` (default): single admin username/password in `control.json`; the
  `-admin-user`/`-admin-pass` bootstrap and password change flow are
  unchanged. No migration is needed for existing deployments.
- `oidc`: sign-in through Keycloak or any standard OpenID Connect provider.
  Local login and password change are disabled; `-admin-user`/`-admin-pass`
  are ignored with a warning.

Roles are fixed: `admin` and `operator` can control machines and open
terminals; `viewer` is read-only. `admin` also toggles maintenance mode and
(in local mode) changes the password. Users without a mapped role are denied
with 403 and receive no session cookie.

### OIDC configuration

All flags have environment fallbacks, so secrets need not appear in argv or
unit files:

| Flag | Environment | Notes |
|------|-------------|-------|
| `-auth-mode oidc` | `ROOST_AUTH_MODE=oidc` | Default `local` |
| `-oidc-issuer` | `ROOST_OIDC_ISSUER` | Discovery URL, e.g. `https://sso.example.com/realms/roost` |
| `-oidc-client-id` | `ROOST_OIDC_CLIENT_ID` | Confidential client id |
| `-oidc-redirect-url` | `ROOST_OIDC_REDIRECT_URL` | Must match the IdP redirect URI, e.g. `https://roost.example.com/auth/callback` |
| `-oidc-role-claim` | `ROOST_OIDC_ROLE_CLAIM` | Dot-separated claim path; default `realm_access.roles` |
| `-oidc-role-map` | `ROOST_OIDC_ROLE_MAP` | Comma-separated `claimValue=role`; default identity map for `admin`/`operator`/`viewer` |
| `-oidc-provider-name` | `ROOST_OIDC_PROVIDER_NAME` | Login button label; default `SSO` |
| `-oidc-client-secret-file` | — | Path to a secret file; takes precedence over the env secret |
| — | `ROOST_OIDC_CLIENT_SECRET` | Client secret value (prefer a `0600` `EnvironmentFile`) |
| `-trust-proxy` | `ROOST_TRUST_PROXY=1` | Required behind Cloudflare Tunnel/reverse proxy |

Issuer and redirect URL must be absolute HTTPS (plain HTTP is accepted only for
loopback development). A custom `-oidc-role-map` **replaces** the default
identity map, so include every provider role you want mapped; values must be
`admin`, `operator`, or `viewer`. If a user has several mapped roles, the
highest (`admin` > `operator` > `viewer`) wins.

The systemd unit reads `/etc/roost/server.env` (`EnvironmentFile=-/etc/roost/server.env`).
Create it root-owned with mode `0600`:

```bash
sudo install -m 600 /dev/null /etc/roost/server.env
sudo tee /etc/roost/server.env >/dev/null <<'EOF'
ROOST_AUTH_MODE=oidc
ROOST_OIDC_ISSUER=https://sso.example.com/realms/roost
ROOST_OIDC_CLIENT_ID=roost
ROOST_OIDC_REDIRECT_URL=https://roost.example.com/auth/callback
ROOST_OIDC_CLIENT_SECRET=replace-with-client-secret
ROOST_OIDC_ROLE_CLAIM=roles
ROOST_OIDC_PROVIDER_NAME=Keycloak
ROOST_TRUST_PROXY=1
EOF
```

With `-oidc-client-secret-file`, the file must be readable by the `roost`
service user (for example `root:roost` mode `0640`).

### Keycloak setup

1. Create a realm (for example `roost`).
2. Create a confidential client (for example `roost`) with **Client
   authentication** on and **Standard flow** enabled. Set **Valid redirect
   URIs** to the exact `-oidc-redirect-url` value, e.g.
   `https://roost.example.com/auth/callback` (or
   `http://localhost:8080/auth/callback` only for loopback development).
3. Create roles `admin`, `operator`, and `viewer` (realm roles are simplest)
   and assign them to users. Users without one of these mapped roles cannot
   sign in.
4. **Emit the roles in the ID token.** Roost reads the role claim from the
   verified ID token, and Keycloak's default realm-role mapper adds
   `realm_access.roles` to access tokens only. Either enable **Add to ID
   token** on that mapper (and for client roles if used), or add a mapper on
   the client's dedicated scope:
   - Clients → `roost` → Client scopes → `roost-dedicated` → Mappers → Add
     mapper → By configuration → **User Realm Role**;
   - Token Claim Name `roles`, **Multivalued** on, **Add to ID token** on;
   - set `ROOST_OIDC_ROLE_CLAIM=roles` (or `-oidc-role-claim roles`).
   For client roles instead, use **User Client Role** and either claim `roles`
   or the nested path `resource_access.roost.roles` with a matching
   `ROOST_OIDC_ROLE_CLAIM`.
5. If existing provider roles/groups have different names, map them with
   `ROOST_OIDC_ROLE_MAP`, for example
   `roost-admins=admin,roost-ops=operator,roost-viewers=viewer`.

OIDC discovery is fetched at startup with a 15 s timeout; invalid or missing
configuration exits with an error. Throttling (5 attempts/minute per client IP),
Origin checks, CSP/security headers and `Secure` cookies are enabled
automatically. `GET /api/auth/config` reports the configured mode/provider to
the login page.

### Cloudflare Tunnel and HTTPS

Use the public HTTPS hostname for both `-oidc-redirect-url` and the Keycloak
client redirect URI. Run the server with `-trust-proxy` (or
`ROOST_TRUST_PROXY=1`) when every request arrives through Cloudflare Tunnel or
another trusted proxy: this makes session/OIDC cookies `Secure` from
`X-Forwarded-Proto: https` and uses `CF-Connecting-IP` for rate limiting. Do
not enable it for direct LAN access, where headers could be spoofed. See
[`cloudflare-tunnel/README.md`](./cloudflare-tunnel/README.md).

### Maintenance mode

An admin can toggle maintenance from the dashboard header or with
`POST /api/maintenance` and body `{"enabled":true}` / `{"enabled":false}`
(session cookie required). The flag is persisted in `control.json` and survives
restarts. While enabled:

- non-admin HTTP requests (existing sessions included) return
  `503 {"error":"maintenance mode"}`;
- non-admin live (`/api/ws`) and terminal WebSockets are closed immediately;
  closing a terminal sends `term_close` to the agent and ends the PTY;
- new OIDC sign-ins for non-admin users are refused with 503 and no session
  cookie;
- admins remain signed in with full access. In local mode the only account is
  admin, so the switch has no practical effect.

## Releases

Agent manifests are signed with Ed25519 (ADR-0016). Generate the operator key
pair once, outside the repository:

```bash
mkdir -p ~/.roost
go run ./cmd/agent-manifest -gen-key ~/.roost/agent-signing.key
# prints the public key; it is compiled into internal/agent/update.go
```

Keep `~/.roost/agent-signing.key` private (`0600`, not in git). Losing it means
generating a new pair and reinstalling agents once; a compromised server cannot
forge updates without it.

```bash
make release VERSION=v0.1.0 SIGNING_KEY=~/.roost/agent-signing.key
```

Builds, into `dist/`:

- `roost_linux_armv7`, `roost_linux_amd64`
- `roost-agent_linux_amd64`, `roost-agent_linux_armv7`
- `roost-agent_darwin_arm64`, `roost-agent_darwin_amd64`
- `roost-agent_windows_amd64.exe`
- `roost-agent_windows_idle.exe` (Windows GUI-subsystem idle helper; manifest asset `windows/idle`)
- `install-agent.sh`, `install-agent.ps1`
- `manifest.json` (version + SHA-256 per agent, Ed25519 signature)
- `SHA256SUMS`

Windows executables embed File Properties (`RT_VERSION`): product name
(`Roost Agent` / `Roost Agent Idle Helper`), description of what the process
does, company (`Guiosoft`), copyright, original filename, and the release
`ProductVersion` plus numeric `FileVersion`. The values come from
`deploy/windows/*-versioninfo.json` plus `VERSION` at release time (generated
with pinned `go-winres`; no `.syso` is committed).

Pushing a `v*` tag runs `.github/workflows/release.yml`, builds and signs the
manifest, attests the build provenance, and publishes `dist/*` to the GitHub
release. The workflow requires the `AGENT_SIGNING_KEY` repository secret (the
base64 contents of the private key file) and refuses to publish an unsigned
manifest.

GitHub attestations prove which workflow built the assets, but they are **not
Authenticode signatures** and do not satisfy Windows Device Guard/Smart App
Control. To Authenticode-sign the Windows agent, add these optional repository
secrets:

- `WINDOWS_CERT_PFX_BASE64` — base64 of the code-signing PFX;
- `WINDOWS_CERT_PASSWORD` — PFX password.

The workflow signs the Windows exe with `osslsigncode` before generating the
manifest; without those secrets it publishes an unsigned Windows binary with a
warning. Verify a downloaded asset with:

```bash
gh attestation verify roost_linux_amd64 --repo guionardo/roost
```

The GitHub release is the manual download path for server and agent binaries;
the server-hosted `/download/...` endpoints remain the agent install and
self-update path.

### Update channels

The default channel is `stable`. A beta directory is optional and separate:

```bash
make release DIST=dist-beta VERSION=v0.1.0-beta.1 \
  SIGNING_KEY=~/.roost/agent-signing.key
# copy dist-beta/* into the server's agents/beta/
```

Agents fetch `manifest.json` and `/download/agent/...` on stable, or
`beta/manifest.json` and `/download/agent/beta/...` on beta. Install a beta
agent with `--channel beta` (Linux/macOS) or `-Channel beta` (Windows), or run
the agent with `-update-channel beta`. Each channel maintains its own sequence
high-water mark. The tag workflow builds the stable release; beta builds are
operator-published into the beta directory.

## Server-hosted installers

The server serves these from `-agents-dir` (default `agents`):

- `/download/install-agent.sh`
- `/download/install-agent.ps1`
- `/download/agent/manifest.json`
- `/download/agent/<os>/<arch>` → `roost-agent_<os>_<arch>[.exe]`
- `/download/agent/windows/idle` → `roost-agent_windows_idle.exe` (the idle helper)
- `/download/agent-idle/windows/amd64` → same helper (legacy URL)

`make release` copies both scripts and generates `manifest.json` in `dist/`; put
the agent binaries, scripts and manifest in the server's agents directory.
Downloads are unauthenticated (public artifacts).

Agents check `manifest.json` at startup and every 6 hours. The manifest signature
is verified before the version is considered, then the binary SHA-256; a version
change triggers a replace and restart (`-no-update` disables it). To publish an
update, copy the new agent binaries and **signed** manifest into the agents
directory; the server picks them up without a restart.

The manifest also carries a signed monotonic sequence. Agents `v0.0.19+` persist
the highest applied sequence and reject an older manifest, so replaying a
previously signed release is blocked. Roll back intentionally by building a new
manifest with a higher sequence:

```bash
make release VERSION=v0.0.18-test SIGNING_KEY=~/.roost/agent-signing.key \
  SEQUENCE=1796950000000000000
```

Republishing the old manifest unchanged is rejected as a replay. Stable and
beta channels keep separate sequence high-water marks.

On Windows the agent renames the running `.exe`, swaps in the new binary, and
exits with status 1. The installer-generated `agent-run.cmd` loops on exit code
1 and starts the new binary itself; the scheduled task restart policy is a
backup. The installer also disables the task's default 3-day execution limit.
Before replacing the binary, the installer stops the wrapper and agent and
unregisters/re-registers the task, which clears stale Task Scheduler states such
as `0x800710E0`.

Windows agents older than the first self-updating build cannot bootstrap this
path: run `install-agent.ps1` once. After that, updates are automatic.

The dashboard's **Check update** and **Check updates** buttons send a
`check_update` message so agents check immediately instead of waiting for the
6-hour ticker. Agents `v0.0.17` and later reply with `update_status`
(`up_to_date`, `updating`, or `failed`); older agents fall back to a version
comparison. Background update results are also reported and persisted per
machine in `control.json`; the dashboard shows **update failed** with the error
and flags machines whose version differs from the hosted manifest as **update
available**.

When the server has no data for a host (offline, wrong token, update failure,
idle failure), run on the machine:

```bash
roost-agent -status
```

It needs no token or server connection. It reads the local status file next to
the agent log (`status.json`) and prints the version, server/channel, token
presence, connection state and last error, idle value/error, and the last update
status/error. A missing or stale status file means the agent is not running or
is using a different log/status path. On Windows run
`C:\ProgramData\Roost\agent\roost-agent.exe -status`.

## Agent SMART storage status

Hosts need smartmontools **7.0+** (`smartctl`) installed separately; Roost never
bundles or installs it. The agent polls `smartctl` read-only in the background
(`-smart-interval` / `ROOST_SMART_INTERVAL`, default `30m`, default `-smartctl`
/ `ROOST_SMARTCTL` looks up `smartctl` on `PATH`; `-smart-interval 0` disables
polling). Per-drive health, temperature, wear, and reallocated sectors appear
on the machine detail page and as `roost_smart_*` Prometheus gauges. Missing
tooling or permissions surface install/privilege remediation on the detail
page, in the agent event log (`smart status`/`smart drive`), and in
`roost-agent -status`. See [`../docs/smart-status.md`](../docs/smart-status.md)
and ADR-0021 for per-OS install and privilege guidance.

## Agent event logs

Agents write JSONL events to the service user's state directory:

- Linux: `~/.local/state/roost-agent/agent.log` (the `roost-agent` fallback
  account resolves this under `/var/lib/roost-agent/.local/state/...`);
- macOS: `~/Library/Logs/Roost/agent.log`;
- Windows: `C:\ProgramData\Roost\logs\agent.log`.

Each file rotates at 2 MiB with three backups (`-log-max-size`,
`-log-backups`). Start/stop, connect/disconnect, update transitions, server
command metadata, terminal open/close, and errors are recorded; tokens,
terminal contents, file contents, and command payloads are not.

The dashboard machine detail page has an **Agent log** table with Time, Level,
Message, and Details columns and a Refresh button. It requests a tail through
`GET /api/machines/{id}/logs?max_bytes=65536`; the server relays `get_logs` to
the agent and caps the response at 256 KiB.

Terminal access is disabled per machine by default. Enable it from the machine
detail page; the server rejects disabled machines before opening a PTY.

## One-command agent install

The dashboard shows these commands after creating a machine:

```bash
# Linux (root)
curl -fsSL http://<roost-host>:8080/download/install-agent.sh \
  | sudo sh -s -- --server http://<roost-host>:8080 --token <machine-token>

# macOS
curl -fsSL http://<roost-host>:8080/download/install-agent.sh \
  | sh -s -- --server http://<roost-host>:8080 --token <machine-token>
```

```powershell
# Windows (Administrator): default runs as the installing user (limited S4U)
irm http://<roost-host>:8080/download/install-agent.ps1 -OutFile $env:TEMP\install-agent.ps1
& $env:TEMP\install-agent.ps1 -Server http://<roost-host>:8080 -Token <machine-token>

# Optional dedicated local non-admin account (roost-agent):
& $env:TEMP\install-agent.ps1 -Server http://<roost-host>:8080 -Token <machine-token> -CreateUser

# Or use an existing non-admin account:
& $env:TEMP\install-agent.ps1 -Server http://<roost-host>:8080 -Token <machine-token> -User 'DOMAIN\account'
```

Use the HTTPS public URL when installing over Cloudflare Tunnel. `--binary`/
`-Binary` installs a local build. `install-agent.sh --dry-run` prints the plan
without changing anything.

## Changing an agent's server address

On an online machine's detail page, **Change server** switches the agent between
the same Roost server's LAN and Cloudflare Tunnel URLs (`http(s)://` or
`ws(s)://`). The agent preflights the target with its machine token
(`GET /agent/probe`), saves `server-url.json` next to its log/status files, then
reconnects; the setting survives restarts and overrides `-server`/
`ROOST_SERVER`. Operators/admins can also call
`PUT /api/machines/{id}/server-url` with `{"url":"https://roost.guiosoft.info"}`.
Only point it at a trusted Roost server that accepts the machine token. See
[`../docs/agent-server-address.md`](../docs/agent-server-address.md) and
ADR-0022 for details and local recovery.

On Linux, run the installer with `sudo` as the user that should own the
terminal (or pass `--user NAME`). That user runs the agent and the terminal, so
its `sudo` rights are available in the terminal. The installer reuses the token
from an existing `/etc/roost/agent.conf` when `--token` is omitted.

The token is stored in a `0600` config owned by the service user on Linux/macOS
(`/etc/roost/agent.conf`, `~/Library/Application Support/Roost/agent.conf`) or
admin-only on Windows, and read by a wrapper service.
