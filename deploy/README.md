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

## Releases

```bash
make release VERSION=v0.1.0
```

Builds, into `dist/`:

- `roost_linux_armv7`, `roost_linux_amd64`
- `roost-agent_linux_amd64`, `roost-agent_linux_armv7`
- `roost-agent_darwin_arm64`, `roost-agent_darwin_amd64`
- `roost-agent_windows_amd64.exe`
- `SHA256SUMS`

Pushing a `v*` tag runs `.github/workflows/release.yml` and publishes `dist/*`
to the GitHub release.

## One-command agent install

```bash
# Linux (root)
curl -fsSL https://raw.githubusercontent.com/guionardo/roost/main/deploy/install-agent.sh \
  | sudo sh -s -- --server https://roost.example.com --token <machine-token>

# macOS
curl -fsSL https://raw.githubusercontent.com/guionardo/roost/main/deploy/install-agent.sh \
  | sh -s -- --server https://roost.example.com --token <machine-token>
```

```powershell
# Windows (Administrator)
irm https://raw.githubusercontent.com/guionardo/roost/main/deploy/install-agent.ps1 -OutFile $env:TEMP\install-agent.ps1
& $env:TEMP\install-agent.ps1 -Server https://roost.example.com -Token <machine-token>
```

Add `--repo owner/repo` (or `-Repo`) if you forked the project. `--binary`/`-Binary`
installs a local build instead of downloading. `install-agent.sh --dry-run`
prints the plan without changing anything.

The token is stored root/admin-only (`/etc/roost/agent.conf`,
`C:\ProgramData\Roost\agent-token`) and read by a wrapper service.
