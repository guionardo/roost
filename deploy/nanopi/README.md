# NanoPi NEO Air deployment

Ubuntu/Debian armv7 board (Allwinner H3, 512 MB RAM). The server runs as the
system user `roost`; the agent runs as `roost-agent`, so terminal sessions are
**non-root**.

## Users and directories

```bash
ssh root@<board> '
  id roost >/dev/null 2>&1 || useradd --system --no-create-home --home-dir /var/lib/roost --shell /bin/sh roost
  id roost-agent >/dev/null 2>&1 || useradd --system --no-create-home --home-dir /var/lib/roost-agent --shell /bin/sh roost-agent
  install -d -o roost -g roost -m 0700 /var/lib/roost
  install -d -o roost-agent -g roost-agent -m 0700 /var/lib/roost-agent
  install -d -o root -g roost -m 0755 /opt/roost/agents
  install -d -o roost-agent -g roost-agent -m 0755 /opt/roost/agent
  install -d -o root -g roost-agent -m 0750 /etc/roost
'
```

## Install

```bash
GOOS=linux GOARCH=arm GOARM=7 go build -ldflags="-s -w" -o roost ./cmd/server
GOOS=linux GOARCH=arm GOARM=7 go build -ldflags="-s -w" -o roost-agent ./cmd/agent

scp roost root@<board>:/opt/roost/roost
scp roost-agent root@<board>:/opt/roost/agent/roost-agent
ssh root@<board> '
  chown root:root /opt/roost/roost; chmod 0755 /opt/roost/roost
  chown roost-agent:roost-agent /opt/roost/agent/roost-agent; chmod 0755 /opt/roost/agent/roost-agent
'
```

### Bootstrap the admin user

```bash
ssh root@<board> 'umask 077; openssl rand -hex 12 > /root/roost-admin-password'
ssh root@<board> '
  timeout 3 /opt/roost/roost \
    -addr 127.0.0.1:18081 -metrics-addr "" \
    -data /var/lib/roost/control.json \
    -admin-user admin -admin-pass "$(cat /root/roost-admin-password)"
  chown -R roost:roost /var/lib/roost
  chmod 0600 /var/lib/roost/control.json
'
```

The admin password stays root-only; read it with `sudo cat
/root/roost-admin-password`. Rotate it from the dashboard's **Password** dialog;
after a rotation, update (or delete) `/root/roost-admin-password`.

### Metrics token

The server reads `ROOST_METRICS_TOKEN` from `/etc/roost/server.env` (root:roost,
`0640`), never argv. Create it once and use the same value for the
`roost-metrics` Secret in `monitoring`:

```bash
ssh root@<board> '
  umask 027
  printf "ROOST_METRICS_TOKEN=%s\n" "$(openssl rand -hex 32)" > /etc/roost/server.env
  chown root:roost /etc/roost/server.env
  chmod 0640 /etc/roost/server.env
  systemctl restart roost
'
```

### Services

```bash
scp deploy/nanopi/roost.service deploy/nanopi/roost-agent.service root@<board>:/etc/systemd/system/
scp deploy/nanopi/agent-run.sh root@<board>:/opt/roost/agent/
ssh root@<board> '
  chown roost-agent:roost-agent /opt/roost/agent/agent-run.sh
  chmod 0700 /opt/roost/agent/agent-run.sh
  systemctl daemon-reload
  systemctl enable --now roost
'
```

Create a machine token with the dashboard or API, then write the agent config
(0600, owned by `roost-agent`) and start the agent:

```bash
printf 'ROOST_SERVER=http://127.0.0.1:8080\nROOST_TOKEN=%s\n' '<machine-token>' \
  | ssh root@<board> 'umask 077; cat > /etc/roost/agent.conf'
ssh root@<board> '
  chown roost-agent:roost-agent /etc/roost/agent.conf
  chmod 0600 /etc/roost/agent.conf
  systemctl enable --now roost-agent
'
```

### Server-hosted installers

Put the release assets and installers in `/opt/roost/agents` (root-owned,
readable by `roost`); the server serves `/download/agent/<os>/<arch>`,
`/download/install-agent.sh`, `/download/install-agent.ps1` and
`/download/agent/manifest.json` from there.

```bash
scp dist/roost-agent_* dist/install-agent.* dist/manifest.json root@<board>:/opt/roost/agents/
```

Copying a new agent binary plus an updated **signed** `manifest.json` triggers
connected agents to self-update (Unix); no server restart is needed. Agents verify
the Ed25519 signature before the SHA-256. The agent can write only its own
directory (`/opt/roost/agent`), not the distribution directory or the server
binary.

## Terminal privileges

Terminal access is **disabled per machine by default**. Enable a machine from its
detail page (or `PATCH /api/machines/{id}` with `{"terminal_allowed":true}`); the
server returns 403 for disabled machines before opening a PTY. The live NanoPi
machine is enabled.

Terminal sessions run as `roost-agent`, and `NoNewPrivileges=true` prevents
setuid escalation (including `sudo`). To allow privileged commands, deliberately
configure a sudoers rule for `roost-agent` and remove `NoNewPrivileges` from the
unit.

## Exposure

- Dashboard: `:8080` (auth required).
- Metrics: `:9091` (bearer token from `/etc/roost/server.env`; keep it LAN-only
  and let only the Prometheus scraper reach it).
- The current board is `192.168.88.55`; the k3s `ScrapeConfig` targets
  `192.168.88.55:9091`.

## Upgrades

```bash
scp dist/roost_linux_armv7 root@<board>:/opt/roost/roost
ssh root@<board> 'chown root:root /opt/roost/roost; chmod 0755 /opt/roost/roost; systemctl restart roost'
```

Agent binaries update through the server manifest; manual server-side upgrades
of the agent should keep `/opt/roost/agent` owned by `roost-agent`.
