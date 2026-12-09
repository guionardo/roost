# ADR-0004: Ephemeral metrics; durable history is Grafana's job

- Status: Accepted
- Date: 2026-12-09

## Context

The server runs on 512 MB / eMMC hardware. The operator runs an OTEL collector in
k3s (namespace `monitoring`) with Grafana. The dashboard needs a live view; users
may want a short trend, but long-term storage on the server is undesirable (RAM
and flash wear). The collector can reach the server over the LAN.

## Decision

- The server keeps, per machine, the **latest sample** plus a **fixed-size ring**
  (default 120 samples at ~30 s = ~1 h) **in memory only**. No metrics are
  written to disk.
- The dashboard shows current values and a **sparkline from the ring**. The ring
  resets on server restart.
- **Durable history is owned by Grafana.** The server exposes current gauges in
  Prometheus text format at a separate metrics listener (default
  `127.0.0.1:9091`, configurable). Any Prometheus-compatible scraper can scrape
  it; this deployment uses a kube-prometheus-stack `ScrapeConfig` (the OTEL
  collector is Helm/Flux-managed). When the scraper runs on another host, listen
  on a reachable LAN address (e.g. `:9091`) and firewall it — the endpoint is
  unauthenticated.

Example series:

```
roost_up{machine="...",hostname="...",os="linux"} 1
roost_cpu_percent{...} 12.3
roost_mem_used_bytes{...} ...
roost_mem_total_bytes{...} ...
roost_disk_used_bytes{...} ...
roost_disk_total_bytes{...} ...
roost_uptime_seconds{...} ...
roost_agent_uptime_seconds{...} ...
roost_idle_seconds{...} ...
roost_last_seen_seconds{...} ...
```

- The metrics path is written behind a small `Sink` seam so an OTLP push
  exporter can be added later without touching collectors or the hub.

## Consequences

- Zero metric writes to eMMC; no TSDB in the server.
- Pull model: the collector does the scraping, the server only renders current
  gauges — the leanest option for this board.
- Requires a scrape configuration (a `ScrapeConfig` or a collector receiver),
  provisioned once.
- History and long retention depend on Grafana; the local sparkline is not
  durable.
- If the collector cannot scrape the server (network topology), switch to the
  deferred OTLP-push Sink.

## Alternatives considered

- **Server pushes OTLP/HTTP** — works regardless of direction, but adds OTLP
  payload code (or protobuf deps) to the lean server.
- **Agent pushes OTLP directly** — per-agent collector config and NAT/NAT
  issues; splits the single egress.
- **Local time-series DB (SQLite/rollover files)** — rejected: RAM and flash
  wear on this hardware; duplicates Grafana.
