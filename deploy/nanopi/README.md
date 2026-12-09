# NanoPi NEO Air deployment

Ubuntu/Debian armv7 board (Allwinner H3, 512 MB RAM). Run the server and agent
under systemd.

## Install

```bash
GOOS=linux GOARCH=arm GOARM=7 go build -ldflags="-s -w" -o roost ./cmd/server
GOOS=linux GOARCH=arm GOARM=7 go build -ldflags="-s -w" -o roost-agent ./cmd/agent

ssh root@<board> 'mkdir -p /opt/roost /opt/roost/agents /var/lib/roost /etc/roost'
scp roost roost-agent root@<board>:/opt/roost/
ssh root@<board> 'chmod 755 /opt/roost/roost /opt/roost/roost-agent'
```

### Bootstrap the admin user

```bash
ssh root@<board> 'umask 077; openssl rand -hex 12 > /root/roost-admin-password'
ssh root@<board> '
  timeout 3 /opt/roost/roost \
    -addr 127.0.0.1:18081 -metrics-addr "" \
    -data /var/lib/roost/control.json \
    -admin-user admin -admin-pass "$(cat /root/roost-admin-password)"
'
```

### Services

```bash
scp deploy/nanopi/roost.service root@<board>:/etc/systemd/system/
scp deploy/nanopi/roost-agent.service root@<board>:/etc/systemd/system/
scp deploy/nanopi/agent-run.sh root@<board>:/opt/roost/
ssh root@<board> 'chmod 700 /opt/roost/agent-run.sh'
ssh root@<board> 'systemctl daemon-reload && systemctl enable --now roost'
```

Create a machine token with the dashboard or API, then:

```bash
printf '%s' '<machine-token>' | ssh root@<board> 'umask 077; cat > /etc/roost/agent-token'
ssh root@<board> 'systemctl enable --now roost-agent'
```

## Server-hosted installers

Put the release assets and installers in `/opt/roost/agents`; the service serves
`/download/agent/<os>/<arch>`, `/download/install-agent.sh` and
`/download/install-agent.ps1` from there.

```bash
scp dist/roost-agent_* dist/install-agent.* dist/manifest.json root@<board>:/opt/roost/agents/
```

Copying a new agent binary plus an updated `manifest.json` triggers connected
agents to self-update (Unix); no server restart is needed.

## Exposure

- Dashboard: `:8080` (auth required).
- Metrics: `:9091` (unauthenticated; firewall it to the Prometheus scraper).
- The current board is `192.168.88.55`; the k3s `ScrapeConfig` targets
  `192.168.88.55:9091`.

## Upgrades

```bash
scp roost root@<board>:/opt/roost/roost
ssh root@<board> 'systemctl restart roost'
```
