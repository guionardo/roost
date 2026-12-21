# ADR-0004: Ephemeral metrics; durable history is Grafana's job

- Status: Accepted
- Date: 2026-12-09
- Updated: 2026-12-10; server runtime gauges and per-filesystem storage; 2026-12-21 offline machines hide live metrics

## Context

The server runs on 512 MB / eMMC hardware. The operator runs
kube-prometheus-stack and Grafana in k3s (namespace `monitoring`); an OTEL
collector is also present but is Helm/Flux-managed. Prometheus can reach the
server over the LAN. The dashboard needs a live view; users may want a short
trend, but long-term storage on the server is undesirable (RAM and flash wear).

## Decision

- The server keeps, per machine, the **latest sample** plus a **fixed-size ring**
  (default 120 samples at ~30 s = ~1 h) **in memory only**. No metrics are
  written to disk.
- The dashboard shows current values and a **sparkline from the ring**. The ring
  resets on server restart.
- **Offline machines expose no live metrics.** When the agent disconnects,
  `Hub.Unregister` clears the current sample, `HasMetrics`, and the ring while
  keeping `last_seen`; `MachineView` omits `metrics`, the detail endpoint omits
  `ring`, and `/metrics` emits only `roost_up` (`0`) and
  `roost_last_seen_seconds` for that machine. CPU, memory, disk, uptime,
  idle, foreground, and SMART gauges are omitted until fresh samples arrive;
  the dashboard renders `—`, `unknown`, or `machine offline` instead of the
  last values.
- **Durable history is owned by Grafana.** The server exposes current gauges in
  Prometheus text format at a separate metrics listener (default
  `127.0.0.1:9091`, configurable). Any Prometheus-compatible scraper can scrape
  it; the live deployment uses a kube-prometheus-stack `ScrapeConfig`. When the
  scraper runs on another host, listen on a reachable LAN address (e.g. `:9091`),
  set `ROOST_METRICS_TOKEN`/`-metrics-token`, and keep it LAN-only. The scraper
  sends `Authorization: Bearer <token>`; an empty token leaves the endpoint open
  for local development and logs a warning.
- A push exporter can be added alongside the `/metrics` handler later without
  changing the hub.
- The listener also exposes the server's own runtime footprint: uptime,
  goroutines, RSS, Go heap allocation, and GC counters.
- Disk metrics are **per real mounted filesystem**: device, mountpoint, fstype,
  used, free, and total. Virtual/pseudo mounts are filtered, duplicate
  mountpoints are removed, and the dashboard shows a storage table. The legacy
  `disk_used`/`disk_total` fields keep the root volume for older clients.

Example series:

```
roost_up{machine="...",hostname="...",os="linux"} 1
roost_cpu_percent{...} 12.3
roost_mem_used_bytes{...} ...
roost_mem_total_bytes{...} ...
roost_disk_used_bytes{...,device="...",mountpoint="..."} ...
roost_disk_total_bytes{...,device="...",mountpoint="..."} ...
roost_disk_free_bytes{...,device="...",mountpoint="..."} ...
roost_uptime_seconds{...} ...
roost_agent_uptime_seconds{...} ...
roost_idle_seconds{...} ...
roost_last_seen_seconds{...} ...
roost_server_uptime_seconds 3600
roost_server_goroutines 18
roost_server_rss_bytes 7920000
roost_server_heap_alloc_bytes ...
roost_server_heap_sys_bytes ...
roost_server_gc_count 42
roost_server_gc_pause_seconds_total 0.03
```

## Consequences

- Zero metric writes to eMMC; no TSDB in the server.
- Pull model: the Prometheus scraper does the scraping, the server only renders
  current gauges — the leanest option for this board.
- Requires a scrape configuration (a `ScrapeConfig` or a collector receiver),
  provisioned once.
- The metrics bearer token is a shared secret between the server and scraper;
  rotate both sides together.
- History and long retention depend on Grafana; the local sparkline is not
  durable.
- If the scraper cannot reach the server (network topology), switch to the
  deferred OTLP-push exporter.

## Alternatives considered

- **Server pushes OTLP/HTTP** — works regardless of direction, but adds OTLP
  payload code (or protobuf deps) to the lean server.
- **Agent pushes OTLP directly** — per-agent collector config and NAT issues;
  splits the single egress.
- **Local time-series DB (SQLite/rollover files)** — rejected: RAM and flash
  wear on this hardware; duplicates Grafana.
