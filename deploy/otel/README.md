# Roost metrics in Prometheus / Grafana

The Roost server exposes Prometheus-format gauges on `-metrics-addr` (default
`127.0.0.1:9091`). In this deployment the k3s **kube-prometheus-stack**
Prometheus scrapes them with a `ScrapeConfig`; Grafana loads the dashboard from
a labeled ConfigMap. The OTEL collector is Helm/Flux-managed, so its ConfigMap is
not edited here.

## Prerequisites

1. Run the Roost server with a listener the Prometheus pod can reach, e.g.:

   ```bash
   roost -metrics-addr :9091 ...
   ```

2. Set a metrics bearer token on the server. Keep it out of argv:

   ```bash
   install -d -m 0750 -o root -g roost /etc/roost
   printf 'ROOST_METRICS_TOKEN=%s\n' "$(openssl rand -hex 32)" > /etc/roost/server.env
   chown root:roost /etc/roost/server.env && chmod 0640 /etc/roost/server.env
   systemctl restart roost
   ```

   The NanoPi unit reads `EnvironmentFile=-/etc/roost/server.env`. Without a
   token the endpoint stays open for local development; the server logs a
   warning at startup.

3. Create the matching Secret used by the ScrapeConfig:

   ```bash
   kubectl -n monitoring create secret generic roost-metrics \
     --from-literal=token="$ROOST_METRICS_TOKEN"
   ```

4. The scrape target in `roost-scrapeconfig.yaml` is `192.168.88.55:9091`
   (the NanoPi); change it if Roost runs elsewhere. Keep `:9091` LAN-only;
   authentication is defense in depth, not a reason to expose it.

## Apply

```bash
kubectl apply -f deploy/otel/roost-scrapeconfig.yaml
kubectl apply -f deploy/prometheus/roost-rules.yaml
kubectl apply -f deploy/grafana/roost-dashboard-configmap.yaml
```

The `release: kube-prometheus-stack` label matches the Prometheus
`scrapeConfigSelector`/`ruleSelector`; the `grafana_dashboard: "1"` label is
picked up by the Grafana dashboard sidecar.

## Verify

```bash
kubectl -n monitoring get scrapeconfig roost
kubectl -n monitoring get prometheusrule roost
kubectl -n monitoring get configmap roost-grafana-dashboard
```

In Prometheus, query `up{job="roost"}`; in Grafana, open the **Roost** dashboard
(folder may be the sidecar default).

## Alert

`RoostMachineOffline` fires when `roost_up == 0` for 2 minutes. It routes through
the existing Alertmanager configuration in the `monitoring` namespace.

## Series

```
roost_up{...}
roost_cpu_percent{...}
roost_mem_used_bytes{...}
roost_mem_total_bytes{...}
roost_disk_used_bytes{...,device="...",mountpoint="..."}
roost_disk_total_bytes{...,device="...",mountpoint="..."}
roost_disk_free_bytes{...,device="...",mountpoint="..."}
roost_smart_available{...,machine="...",name="..."}
roost_smart_health{...,device="...",model="..."}
roost_smart_temperature_celsius{...,device="...",model="..."}
roost_smart_wear_percent{...,device="...",model="..."}
roost_smart_reallocated_sectors{...,device="...",model="..."}
roost_uptime_seconds{...}
roost_agent_uptime_seconds{...}
roost_idle_seconds{...}
roost_last_seen_seconds{...}
roost_server_uptime_seconds
roost_server_goroutines
roost_server_rss_bytes
roost_server_heap_alloc_bytes
roost_server_heap_sys_bytes
roost_server_gc_count
roost_server_gc_pause_seconds_total
```

`roost_idle_seconds` is emitted only when the agent knows the idle time (`-1` is
reported as unknown and omitted). The Roost dashboard treats `< 300` seconds as
active and `>= 300` seconds as inactive; unknown periods are gaps. Grafana's
**User active** and **Active time %** panels use this threshold (`< bool 300`)
over the selected time range (1–7 days).

`roost_smart_available` is `1` when the agent's cached SMART report state is
`ok` (including partial drive errors) and `0` for missing tool, permission, or
error; `roost_smart_health` is `1` for `passed` and `0` for `failed`, with
`unknown` omitted. Temperature, wear, and reallocated-sector gauges are emitted
only when the drive report carries a value. The SMART series are absent for
older agents and when polling is disabled (`-smart-interval 0`). Grafana owns
durable history (ADR-0004, ADR-0021).
