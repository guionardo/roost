<p align="center">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="web/static/roost-mark.svg">
    <source media="(prefers-color-scheme: light)" srcset="docs/roost-mark-light.svg">
    <img src="docs/roost-mark-light.svg" alt="Roost" width="96" height="96">
  </picture>
</p>

# Roost

Self-hosted monitoring and remote access for machines on a LAN (and reachable
remote hosts). Roost is a small Go server with an embedded dashboard and
cross-platform agents.

- Live CPU, memory, uptime, and per-filesystem storage
- On-demand process list with search and paging
- Authenticated browser terminal (per-machine opt-in)
- Remote agent server-address switching between LAN and tunnel URLs
- Built-in dashboard troubleshooting/help page (`#/help`) for agents, terminal, file transfer, SMART, server address, Windows accounts, and roles
- Local single-admin login or OIDC SSO (Keycloak-compatible) with
  `admin`/`operator`/`viewer` roles and admin maintenance mode
- Agent self-update with signed manifests, replay protection, failure reporting
  and outdated-version detection
- Local agent diagnostics (`roost-agent -status`) for hosts the server cannot reach
- Best-effort idle time and foreground application detection (process/app name only)
- JSONL agent logs with size rotation and a dashboard viewer
- Prometheus metrics and Grafana compatibility

## Download

Download server and agent binaries from the
[GitHub Releases](https://github.com/guionardo/roost/releases/latest) page.

| Asset | Platform |
|-------|----------|
| `roost_linux_amd64` | server, Linux x86-64 |
| `roost_linux_armv7` | server, Linux ARMv7 (NanoPi and similar) |
| `roost-agent_linux_amd64` | agent, Linux x86-64 |
| `roost-agent_linux_armv7` | agent, Linux ARMv7 |
| `roost-agent_darwin_amd64` / `_arm64` | agent, macOS |
| `roost-agent_windows_amd64.exe` | agent, Windows |

Release assets are covered by GitHub build provenance attestations. Verify a
downloaded asset with:

```bash
gh attestation verify roost_linux_amd64 --repo guionardo/roost
```

The Windows agent is Authenticode-signed only when the release workflow has a
Windows signing certificate configured; otherwise Windows Device Guard or Smart
App Control may block it.

## Quick start

```bash
./roost \
  -addr :8080 \
  -metrics-addr :9091 \
  -agents-dir ./agents \
  -data ./data/control.json \
  -admin-user admin \
  -admin-pass 'change-me'
```

Open `http://<server>:8080`, sign in, create a machine, and run the installation
command shown in the dashboard. The server also serves installers and agent
updates under `/download/...`; the GitHub release is the manual download path.

Authentication defaults to `local` (single admin, no migration needed). For
multi-user SSO, run with `-auth-mode oidc` and the `-oidc-*` flags/`ROOST_OIDC_*`
environment variables; Keycloak client, role-mapper and Cloudflare Tunnel
instructions are in [`deploy/README.md`](./deploy/README.md#authentication).

See [AGENTS.md](./AGENTS.md) for architecture, build, and deployment details,
[ROADMAP.md](./ROADMAP.md) for status, and [`docs/adr/`](./docs/adr/) for
architecture decisions.

## Build

```bash
make check
make build
make release VERSION=v0.0.0-test SIGNING_KEY=~/.roost/agent-signing.key
```
