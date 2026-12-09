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

   The endpoint is unauthenticated; restrict it with a host firewall or network
   policy to the scraper.
2. The scrape target in `roost-scrapeconfig.yaml` is `192.168.88.55:9091`
   (the NanoPi); change it if Roost runs elsewhere.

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
roost_disk_used_bytes{...}
roost_disk_total_bytes{...}
roost_uptime_seconds{...}
roost_agent_uptime_seconds{...}
roost_idle_seconds{...}
roost_last_seen_seconds{...}
```
