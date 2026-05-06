# Plan 3 — Grafana Dashboards

## Purpose

Specify the operational dashboards an SRE opens at 3 a.m. The Gy-tee proxy has two distinct concerns with different paging policies, so it gets **two dashboards**:

- **Dashboard A — Forward path (BILLING-CRITICAL).** What's between the upstream sender and the Existing CMP Rater. Any anomaly here threatens billing and pages immediately.
- **Dashboard B — Mirror path (customer monitoring).** What gets fanned out to the customer webhook. Anomalies here matter to the customer integration but never threaten billing.

Two dashboards also let on-call tell at a glance which problem they're looking at.

## Dashboard A — Forward path (BILLING-CRITICAL)

Header banner shows red/yellow/green status derived from the forward SLO (one of: latency p99, 5xx rate, healthy backend count).

### Panels

| # | Panel | Query (PromQL sketch) | Notes |
|---|---|---|---|
| 1 | Forward request rate, by status code | `sum by (status) (rate(gy_forward_requests_total[1m]))` | Stacked area. 2xx green, 5xx red. |
| 2 | Forward latency p50 / p95 / p99 (1m) | `histogram_quantile(0.99, sum by (le) (rate(gy_forward_latency_ms_bucket[1m])))` (and 0.95, 0.5) | One panel, three series. Threshold line at SLO. |
| 3 | 5xx error rate | `sum(rate(gy_forward_requests_total{status=~"5.."}[1m])) / sum(rate(gy_forward_requests_total[1m]))` | Threshold at 0.1%. |
| 4 | Per-instance forward latency p99 | same as #2 but `by (instance)` | Spot a sick replica. |
| 5 | NLB healthy backend count | OCI Monitoring metric, via the OCI Grafana plugin | Critical: if this drops to 0, billing is dead. |
| 6 | CPU + memory per instance | `rate(process_cpu_seconds_total[1m])`, `process_resident_memory_bytes` | One panel split. |
| 7 | Forward path error breakdown | `sum by (error_class) (rate(gy_forward_errors_total[5m]))` | DNS error vs upstream-timeout vs upstream-5xx. |

### Annotations
- Mark deploys (release tag annotations).
- Mark Existing CMP Rater incidents (manually annotated by the rater team during incidents).

## Dashboard B — Mirror path (customer monitoring)

### Panels

| # | Panel | Query (PromQL sketch) | Notes |
|---|---|---|---|
| 1 | Mirror received rate vs forward rate | `sum(rate(gy_mirror_received_total[1m]))` overlaid on `sum(rate(gy_forward_requests_total[1m]))` | Should track 1:1. Divergence = silent drop somewhere. |
| 2 | Mirror dropped rate by reason | `sum by (reason) (rate(gy_mirror_dropped_total[1m]))` | Reasons: `channel_full`, `send_error`, `timeout`, `non_2xx`. |
| 3 | Mirror queue depth (% of capacity) | `gy_mirror_queue_depth / gy_mirror_queue_capacity` | Gauge with thresholds at 50%/80%. |
| 4 | Customer webhook latency p50/p95/p99 | `histogram_quantile(0.99, sum by (le) (rate(gy_mirror_send_latency_ms_bucket[1m])))` (and 0.95, 0.5) | Customer-side health proxy. |
| 5 | Customer webhook 2xx vs non-2xx | `sum by (status) (rate(gy_mirror_send_total[1m]))` | Stacked. Customer integration health. |
| 6 | HMAC signing failures | `rate(gy_mirror_hmac_failures_total[5m])` | Should be 0. Non-zero indicates a Vault / config problem. |
| 7 | Customer webhook DNS resolution time | optional — `gy_mirror_dns_latency_ms` if instrumented | Catches customer-side DNS regressions. |

## Variables (template variables)

- `instance` — pick a single proxy replica or "all".
- `region` — for future multi-region rollout.
- `customer` — for future multi-tenant. Default "all".

## Layout & cadence

- Auto-refresh: **30 s** (frequent enough for incidents, quiet enough not to thrash).
- Default time range: **last 1 h**.
- Provisioned via Grafana JSON model, checked into `deploy/grafana/dashboards/gy-split-forward.json` and `gy-split-mirror.json`.
- Dashboards are tagged `gy-split` and `billing-critical` (forward) / `customer-integration` (mirror) for filtering.

## Source of metrics

- **Prometheus** scrapes the proxy `/metrics` endpoint. Implementation should use `prometheus/client_golang`.
- **OCI Monitoring** metrics (NLB health, Container Instance CPU / mem) imported via Grafana's OCI plugin and overlaid on the same dashboards.

## Required metrics from the proxy

The proxy must export at least these Prometheus metrics:

```
gy_forward_requests_total{status}                       counter
gy_forward_latency_ms_bucket{le}                        histogram
gy_forward_errors_total{error_class}                    counter

gy_mirror_received_total                                counter
gy_mirror_dropped_total{reason}                         counter
gy_mirror_send_total{status}                            counter
gy_mirror_send_latency_ms_bucket{le}                    histogram
gy_mirror_queue_depth                                   gauge
gy_mirror_queue_capacity                                gauge
gy_mirror_hmac_failures_total                           counter

# standard Go runtime
go_goroutines                                           gauge
process_resident_memory_bytes                           gauge
process_cpu_seconds_total                               counter
```

Names and labels are **load-bearing**: they must match exactly across the proxy, the alert rules in `04-prometheus-alerts.md`, and the dashboards here. Renaming any of these requires updating all three.

## Out of scope

- Per-customer dashboards (no per-tenant routing in v1).
- Long-term capacity planning dashboards (generic Grafana cluster-level views are reused).
- Business-level dashboards (CCRs by IMSI, MSISDN aggregates, etc.) — those belong to the customer's own monitoring.
