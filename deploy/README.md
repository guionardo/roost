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
- Windows: the scheduled task runs as the installing user with a limited token,
  not `SYSTEM`. A dedicated non-admin account is recommended. The task has no
  execution time limit and restarts up to three times after a self-update.
- Legacy Linux installs that run `/usr/local/bin/roost-agent` as root are not
  non-root. Re-run `install-agent.sh` (as sudo) to migrate them to an existing
  login user or the hardened `roost-agent` fallback.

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
- `install-agent.sh`, `install-agent.ps1`
- `manifest.json` (version + SHA-256 per agent, Ed25519 signature)
- `SHA256SUMS`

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

Republishing the old manifest unchanged is rejected as a replay. Stable/beta
channels are not implemented yet.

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
comparison.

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
# Windows (Administrator)
irm http://<roost-host>:8080/download/install-agent.ps1 -OutFile $env:TEMP\install-agent.ps1
& $env:TEMP\install-agent.ps1 -Server http://<roost-host>:8080 -Token <machine-token>
```

Use the HTTPS public URL when installing over Cloudflare Tunnel. `--binary`/
`-Binary` installs a local build. `install-agent.sh --dry-run` prints the plan
without changing anything.

On Linux, run the installer with `sudo` as the user that should own the
terminal (or pass `--user NAME`). That user runs the agent and the terminal, so
its `sudo` rights are available in the terminal. The installer reuses the token
from an existing `/etc/roost/agent.conf` when `--token` is omitted.

The token is stored in a `0600` config owned by the service user on Linux/macOS
(`/etc/roost/agent.conf`, `~/Library/Application Support/Roost/agent.conf`) or
admin-only on Windows, and read by a wrapper service.
