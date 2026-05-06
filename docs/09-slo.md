# Plan 9 — Service Level Objectives & Error Budget

## Purpose

State, in concrete numbers, what Gy-split commits to. The alert thresholds in `04-prometheus-alerts.md` and the latency budgets in `02-regression-tests.md` reference "baseline" without anchoring; this document is the anchor.

Two SLO regimes, because the proxy serves two paths with very different stakes:

- **Forward path** (sender ↔ proxy ↔ Existing CMP Rater) — **billing-critical**. Strict SLO. Error budget. Release freezes when burned.
- **Mirror path** (proxy → customer webhook) — **best-effort, no SLA**. Documented as such, intentionally.

## Forward-path SLO

The forward path is the part that affects billing. The proxy is in series with the upstream sender's path to the rater — its SLO must be **strictly tighter** than whatever the rater itself promises so the proxy is never the weakest link.

### Latency

- **Objective**: p99 of `gy_forward_latency_ms` ≤ **5 ms** added on top of the rater's own p99, measured over a 30-day window.
- **Measurement**: `histogram_quantile(0.99, sum by (le) (rate(gy_forward_latency_ms_bucket[5m])))` minus a same-window baseline of the rater's standalone latency captured during cutover.
- **Why 5 ms**: matches the regression budget in `02-regression-tests.md` so a regression in CI is the same threshold as a violation in prod.

### Availability / success rate

- **Objective**: ≥ **99.99%** of forward requests return a 2xx CCA from the rater **as carried by the proxy**.
- **Definition of "good" request**: `gy_forward_requests_total{status=~"2.."}` divided by `gy_forward_requests_total`.
- **Excluded from the count**: requests whose failure is provably the rater's fault (rater returned 5xx) or the upstream sender's fault (malformed body rejected by the proxy with 400). These count as "rater" or "client" errors, not Gy-split errors.

### Error budget

- 99.99% over 30 days → budget ≈ **4.3 minutes/month** of downtime-equivalent.
- Budget is consumed by:
  - Time when the NLB has < 1 healthy backend.
  - Time when 5xx rate > 0.1%.
  - Time when p99 latency exceeds the budget by more than 50 ms.
- Budget is **not** consumed by: rater-caused 5xx, rater-caused latency, single-instance failures absorbed by the survivor.

### Burn-rate alerts

Two alert tiers (the standard Google SRE pattern):

- **Fast burn**: 2% of monthly budget burned in 1 hour → page billing on-call. Indicates an active outage.
- **Slow burn**: 10% of monthly budget burned in 6 hours → ticket. Indicates a chronic regression.

Concrete PromQL goes into `04-prometheus-alerts.md` once the rater baseline is captured.

### What happens when the budget is exhausted

- **Release freeze on Gy-split itself.** No new image rolls except for fixes targeting the cause of the burn. Lasts until the trailing 30-day window recovers.
- The rater's own release pipeline is unaffected — Gy-split's freeze is its own.
- Postmortem required for any single incident that consumed > 50% of the monthly budget.

## Mirror-path posture (no SLA)

The customer mirror is **explicitly best-effort**. This is documented in `08-customer-webhook-contract.md` as well, but stated formally here:

- **No availability target.** Drops are expected under back-pressure, customer outages, or our own scaling events.
- **No latency target.** Typical is tens of ms in-region; we do not commit.
- **No completeness target.** "At-most-once."
- **What we DO commit to**: emitting accurate metrics so the customer (via the operator) can see drop rates and patterns. See Dashboard B in `03-grafana-dashboards.md`.

If the customer needs SLO-backed delivery, that is a v2 design (durable bus + retries + replay) — out of scope today and explicitly priced differently.

## SLO ownership

| Item | Owner |
|---|---|
| Forward latency SLO | Gy-split team |
| Forward availability SLO | Gy-split team |
| Mirror "no SLA" posture | Gy-split team (documented commitment to *not* commit) |
| Rater baseline values that the SLO is anchored to | Rater team — re-validated with Gy-split team quarterly |
| Error-budget bookkeeping | Gy-split team |
| Customer-facing communication when an SLO is at risk | Gy-split team owns the message; customer success owns the channel |

## Review cadence

- **Quarterly** review of the SLO numbers themselves: are 5 ms and 99.99% still the right targets, given how the rater has evolved?
- **After every postmortem** that touches Gy-split: did the SLO catch the issue early enough? Adjust burn-rate thresholds if not.
- **At every customer onboarding**: confirm that "no SLA on mirror" is acceptable to the new customer (see `10-customer-onboarding.md`). If not, escalate before sign-off.

## Anti-goals (intentionally NOT promised)

- **No availability promise on the rater itself.** Gy-split being healthy is necessary but not sufficient for billing to succeed; the rater has its own SLO and we don't shadow it.
- **No regional SLO yet.** The system runs in one OCI region. If the region is down, we are down. A multi-region SLO is a separate v2 design.
- **No SLO on the customer's webhook.** That's the customer's own service; we measure it but make no promise about it.

## Cross-references

- Alert thresholds anchored to these numbers: `04-prometheus-alerts.md`.
- Regression budget that mirrors the latency SLO: `02-regression-tests.md`.
- Customer-facing version of the "no SLA on mirror" statement: `08-customer-webhook-contract.md`.
