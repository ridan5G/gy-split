# Plan 4 — Prometheus Alerts

## Purpose

Specify alert rules with explicit severity, paging policy, and a one-line runbook for each. Two principles:

- **Forward-path alerts page billing on-call.** They protect charging and must wake people up.
- **Mirror-path alerts page the integration on-call only.** They never wake billing.

This is a planning document — the actual alert YAML is delivered later at `deploy/prometheus/alerts/gy-split.yml`.

## Severity model

| Level | Meaning | Routing |
|---|---|---|
| **P1** | Billing impact in progress or imminent. | Page billing on-call immediately, 24/7. |
| **P2** | Customer mirror integration impact. No billing impact. | Page mirror / integration on-call during business hours; ticket overnight. |
| **P3** | Hygiene. Not user-impacting yet. | Ticket only. Reviewed daily. |

## Forward path (P1 — billing-critical)

### `GySplitForwardLatencyHigh`
- **Expression**: `histogram_quantile(0.99, sum by (le) (rate(gy_forward_latency_ms_bucket[5m]))) > <baseline_p99> + 50`
- **For**: 5 m
- **Why**: forward latency through the proxy regressed beyond the budget; the upstream sender may start timing out.
- **Runbook**: check Dashboard A panel #4 to spot a sick instance; if one instance is hot, terminate it (NLB will refill). If both are hot, check Existing CMP Rater health; this may be downstream slowness, not the proxy.

### `GySplitForward5xxHigh`
- **Expression**: `sum(rate(gy_forward_requests_total{status=~"5.."}[2m])) / sum(rate(gy_forward_requests_total[2m])) > 0.001`
- **For**: 2 m
- **Why**: > 0.1% 5xx rate to the upstream means CCRs are not getting CCAs.
- **Runbook**: forward errors panel (Dashboard A #7) shows the breakdown. If `error_class=upstream_timeout` or `upstream_5xx`, escalate to the rater team. If `error_class=dns_error`, check VCN / DNS resolver.

### `GySplitNoHealthyBackends`
- **Expression**: NLB healthy backend count metric `< 1`
- **For**: 30 s
- **Why**: zero healthy proxies behind the NLB → upstream connections fail → billing outage.
- **Runbook**: page immediately. Check Container Instance status. Restart, or roll back to last known good image.

### `GySplitInstanceDown`
- **Expression**: `up{job="gy-split"} == 0`
- **For**: 1 m
- **Why**: Prometheus can't scrape an instance — it's gone or partitioned.
- **Runbook**: confirm against the NLB healthy-backend metric. If both agree, the instance is truly down.

## Mirror path (P2 — customer integration)

### `GySplitMirrorDropRateHigh`
- **Expression**: `sum(rate(gy_mirror_dropped_total[5m])) / sum(rate(gy_mirror_received_total[5m])) > 0.01`
- **For**: 5 m
- **Why**: > 1% of mirror events are being dropped — customer monitoring is degraded but billing is fine.
- **Runbook**: check Dashboard B panel #2 for the drop reason. `channel_full` → customer is slow; `send_error` → customer endpoint failing; `timeout` → customer is slow or network.

### `GySplitMirrorQueueDepthHigh`
- **Expression**: `gy_mirror_queue_depth / gy_mirror_queue_capacity > 0.8`
- **For**: 2 m
- **Why**: in-memory mirror buffer is filling; we're heading toward drops.
- **Runbook**: check customer webhook latency (Dashboard B #4). If the customer is slow, expect drops to follow. Consider notifying the customer.

### `GySplitCustomerWebhookErrors`
- **Expression**: `sum(rate(gy_mirror_send_total{status=~"[45].."}[5m])) / sum(rate(gy_mirror_send_total[5m])) > 0.05`
- **For**: 5 m
- **Why**: > 5% non-2xx from the customer's webhook — their integration may be broken.
- **Runbook**: notify the customer integration channel. We do not retry; events lost during the window will not be recovered.

### `GySplitMirrorReceivedDivergesFromForward`
- **Expression**: `abs(rate(gy_mirror_received_total[5m]) - rate(gy_forward_requests_total{status=~"2.."}[5m])) / rate(gy_forward_requests_total{status=~"2.."}[5m]) > 0.001`
- **For**: 10 m
- **Why**: mirror should track forward 1:1; sustained divergence indicates a code-path bug (the tee is silently failing).
- **Runbook**: check proxy logs for tee-related errors. This points at a regression in the proxy itself — not infrastructure.

## Resource / hygiene (P3 — ticket only)

### `GySplitMemoryGrowth`
- **Expression**: `deriv(process_resident_memory_bytes[6h]) > <slope_threshold>`
- **For**: 30 m
- **Why**: slow leak; fix before it becomes a P1 OOM.
- **Runbook**: capture heap profile from `/debug/pprof`. Compare to baseline.

### `GySplitGoroutineLeak`
- **Expression**: `deriv(go_goroutines[6h]) > <slope_threshold>`
- **For**: 30 m
- **Why**: goroutines accumulating; usually a missed cancel / context.
- **Runbook**: capture goroutine profile. Compare to baseline.

### `GySplitCertExpiringSoon`
- **Expression**: `(gy_split_tls_cert_expiry_seconds - time()) < 14 * 86400`
- **For**: 1 m
- **Why**: customer-facing or upstream-facing TLS cert under 14 days.
- **Runbook**: rotate cert via the documented procedure. Coordinate with whoever owns the cert.

### `GySplitHmacFailuresPresent`
- **Expression**: `rate(gy_mirror_hmac_failures_total[10m]) > 0`
- **For**: 1 m
- **Why**: should always be 0. Non-zero means Vault couldn't supply the secret, or the customer's verification logic has drifted from ours.
- **Runbook**: check Vault access logs and the deployed secret version.

## Alert grouping & inhibition

- All `GySplit*` alerts share a label `service: gy-split` for grouping.
- `GySplitNoHealthyBackends` **inhibits** `GySplitForwardLatencyHigh`, `GySplitForward5xxHigh`, `GySplitInstanceDown`, `GySplitMirrorDropRateHigh`, `GySplitMirrorQueueDepthHigh` — when the proxy is dark, those will all fire and add noise without information.
- `GySplitInstanceDown` (one instance) does **not** inhibit anything — the survivor must keep meeting SLO.

## Storage

- Alert rules YAML at `deploy/prometheus/alerts/gy-split.yml`, loaded by Prometheus via `rule_files` in its config.
- Routing config in Alertmanager (`deploy/alertmanager/`) maps `severity: P1` → billing-pager, `severity: P2` → integration-pager, `severity: P3` → ticket-system.

## Dependencies on other plans

- All metric names must match `03-grafana-dashboards.md` exactly. Rename in lockstep.
- Baseline numbers (`<baseline_p99>`, `<slope_threshold>`) must be set during the post-cutover stabilization week and reviewed quarterly.
