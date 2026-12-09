# Cloudflare Tunnel (WAN access)

Per ADR-0009, the LAN stays plain HTTP and WAN access goes through a Cloudflare
Tunnel, which terminates TLS. The server does no certificate management.

## One-time setup

Run `cloudflared` on a host that can reach Roost's HTTP port (the NanoPi itself,
or another LAN host):

```bash
cloudflared tunnel login
cloudflared tunnel create roost
cloudflared tunnel route dns roost roost.example.com
```

Copy `config.yml.example` to `/etc/cloudflared/config.yml` and replace the tunnel
ID, credentials file and hostname. If cloudflared does not run on the Roost host,
point `service` at the LAN address (`http://192.168.88.55:8080`).

```bash
sudo cloudflared service install
```

## Agents over WAN

Point agents at the public hostname; `ResolveURL` converts `https://` to `wss://`:

```bash
roost-agent -server https://roost.example.com -token <machine-token>
```

Only expose the dashboard port (`:8080`). **Do not** publish `:9091`; metrics stay
on the LAN for the Prometheus scraper.

## Access

- Put Cloudflare Access in front of the dashboard.
- Agents still need `/agent/ws`; add an Access bypass (or a service token) for
  that path. The agent bearer token is still enforced by Roost.
- Session cookies get `Secure` automatically from `X-Forwarded-Proto: https`.

## Verify

```bash
curl -s https://roost.example.com/healthz
cloudflared tunnel info roost
```

The tunnel must forward WebSocket upgrades (agent channel and terminal).
