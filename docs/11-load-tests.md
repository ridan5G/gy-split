# Plan 11 — Load Test Plan

## Purpose

Define the load tests that validate Gy-split meets its capacity and SLO claims, and that catch regressions in throughput / latency / drop behavior **before** they reach production.

Load testing is separate from the regression suite (`02-regression-tests.md`):
- **Regression tests** answer: *Does the code still do the right thing on every PR?* Cheap, fast, in-process mocks, every PR.
- **Load tests** answer: *Does the deployed system still hit its numbers under realistic shape?* Expensive, scheduled, real OCI environment, nightly + pre-release.

Both reference the same SLO numbers in `09-slo.md` so a load-test failure and an SLO breach in production line up.

## Test profiles

Each profile has a fixed shape so trend lines across runs are comparable. Numbers below are based on the v1 target of 100 events/sec sustained.

### A. Steady-state baseline
- Shape: **100 ev/sec** for **30 min**, after a 1 min warm-up.
- Purpose: produce the canonical latency histogram. This run's p99 becomes the baseline that regression test #2 compares against.
- Pass: p99 forward latency ≤ rater baseline + 5 ms. p99 mirror send latency ≤ 200 ms (in-region). Drop count = 0.

### B. Ramp / find-the-knee
- Shape: **0 → 1000 ev/sec** linear ramp over **10 min**, hold at 1000 for **5 min**.
- Purpose: find the rate at which forward latency starts to degrade. Confirms the documented "50× headroom" claim from `01-gy-split.md`.
- Pass: forward p99 stays inside SLO right up to the ramp peak. If p99 starts climbing before 1000 ev/sec, that is a regression even if no test fails.

### C. Burst absorption
- Shape: 100 ev/sec base, with a **1000 ev/sec spike for 30 s** every 5 min, for 1 h.
- Purpose: confirm the in-memory mirror queue absorbs short bursts without dropping. Validates that the 50_000-slot capacity claim holds.
- Pass: forward path unaffected during bursts. Mirror queue depth peaks below 50% of capacity. Zero drops.

### D. Customer-slow scenario
- Shape: 100 ev/sec for 30 min, with the **mock customer endpoint adding 1500 ms of artificial latency**.
- Purpose: validate that a slow customer causes graceful drops, not a cascading forward-path slowdown.
- Pass: forward p99 unchanged. Mirror queue fills, drops with `reason="channel_full"` are counted, no panics, no goroutine leak.

### E. Customer-down scenario
- Shape: 100 ev/sec for 30 min, with the **mock customer endpoint returning 503 immediately**.
- Purpose: same as D but with fast errors instead of slow successes — different code path inside the worker.
- Pass: forward p99 unchanged. `gy_mirror_dropped_total{reason="send_error"}` rises at ≈ 100/sec. Zero forward errors caused by mirror.

### F. Upstream-slow scenario
- Shape: 100 ev/sec for 30 min, with the **mock rater adding 1000 ms of artificial latency**.
- Purpose: confirm the proxy's added latency stays small even when the rater is slow. Catches regressions where the proxy holds extra resources during slow upstream calls.
- Pass: proxy-added latency (forward latency minus rater latency) stays within the steady-state delta. No upstream-slow-induced mirror drops.

### G. Stair-step / capacity ceiling
- Shape: 100 → 200 → 500 → 1000 → 2000 ev/sec, each held for **5 min**.
- Purpose: locate the capacity cliff. Used to validate scaling decisions ("when do we add a third replica?") and to populate the cost model.
- Pass criteria are looser here — we are *measuring* not *gating*. Required outcome: the cliff is no lower than the previous run's cliff.

### H. Soak (long-running)
- Shape: **100 ev/sec for 24 h**, against a stable set of mocks.
- Purpose: leak detection — RSS, file descriptors, goroutine count.
- Pass: per-instance RSS slope < 1 MB/h. fd count flat. `go_goroutines` flat after the first 10 min.
- Already referenced as regression test #9; this doc owns the harness.

### I. Failover under load
- Shape: 500 ev/sec sustained. At minute 10, terminate one Container Instance via `oci compute-instance terminate`.
- Purpose: validate the failover-under-load story. The survivor must absorb 500 ev/sec alone.
- Pass: forward error count during failover ≤ in-flight requests on the killed instance (small, bounded). Forward latency p99 stays inside SLO within 30 s of the kill. Mirror queue depth on the survivor recovers to baseline within 60 s.
- Already referenced as regression test #6; this doc owns the harness.

## Tooling

- **Generator**: `vegeta` or `k6` (either is fine; pick one and stick with it for run-to-run comparability). Custom Go is acceptable if specific request shapes (chunked transfer, weird headers) need to be exercised — `httptest`-style replay of the CCR corpus from `02-regression-tests.md`.
- **Mock rater**: a tiny Go process that returns a canned CCA after a configurable delay. Same binary across all profiles; latency parameter is per-run.
- **Mock customer**: a tiny Go process configurable per-request: response code, response delay, drop rate. Logs every received body for parity comparisons (this is also what regression test #4 uses).
- **Harness**: a shell or Go runner that orchestrates a profile (start mocks → ramp generator → collect metrics → compare to baseline → emit pass/fail JSON).

## Environment

- **Dedicated non-prod OCI compartment.** Same shape as prod — 2 Container Instances, internal NLB. Different region is fine; results are normalized against a per-region baseline.
- **Mocks run on Container Instances of similar shape** in the same VCN / subnet. Generator runs on a third instance in the same subnet to remove WAN noise.
- **The Existing CMP Rater is never used** for load tests. The whole point of mocks is to characterize the proxy in isolation.
- **Customer URL points at the mock customer**, never a real customer endpoint, even theirs.

## What is measured

Per-run, captured to the run's report:

- Forward path: request rate, status distribution, latency histogram (full, not just percentiles), per-instance breakdown.
- Mirror path: received rate, send rate, drop rate by reason, send latency histogram, queue depth (sampled every 1 s).
- Resources: per-instance RSS, CPU, fd count, goroutine count, GC pause percentiles.
- NLB: healthy backend count over time, connection rate.
- Generator: actual achieved rate vs target rate, generator-side errors (these are excluded from the proxy's pass/fail).

## Pass / fail thresholds

Every profile produces a JSON report:

```json
{
  "profile": "A-steady-state",
  "started": "2026-05-06T12:00:00Z",
  "duration_s": 1800,
  "achieved_rate": 99.7,
  "forward_latency_p99_ms": 4.2,
  "forward_success_rate": 0.99998,
  "mirror_drop_rate": 0.0,
  "verdict": "PASS"
}
```

Verdicts are computed against thresholds anchored in `09-slo.md` and the previous canonical run's baseline. A regression compared to baseline is a fail even if the absolute number is still within SLO — surface deltas early.

## Schedule

- **Nightly**: profiles A, B, D, E, F, I against the latest `main` build. Total wall-clock ≈ 90 min.
- **Pre-release** (any image promoted to prod): all profiles A through I, including soak (H). Total wall-clock ≈ 26 h.
- **Ad-hoc**: profile G (stair-step) when capacity assumptions change (new instance shape, traffic forecast spike, considering a 3rd replica).

CI integration: nightly suite is a scheduled OCI DevOps pipeline. Pre-release suite is a release-pipeline gate; promotion to prod is blocked until it passes.

## Cost considerations

Load tests are not free. Rough monthly cost (very approximate, must be sized in your OCI calculator):

- Nightly suite: ~90 min/night × 30 = 45 h/month of generator + mock + 2 proxy instances = a few hundred vCPU-hours.
- Pre-release soak: 26 h × however many releases/month.
- Egress between mock customer and proxy stays inside the VCN (zero charge); no NAT Gateway involved.
- Storage of run reports: tiny (JSON + histograms ≈ KBs per run); keep last 90 days for trend analysis.

Cost-control: tear down the load-test environment when not in use. Use `make deploy ENV=loadtest` and `make undeploy ENV=loadtest` mirroring the prod targets in `05-makefile.md`. Keeping the environment up 24/7 wastes vCPU-hours on idle.

## Artifacts and trend tracking

- Each run's JSON report committed to a long-term store (OCI Object Storage bucket `gy-split-loadtest-reports`).
- A small dashboard (separate from operational dashboards in `03-grafana-dashboards.md`) plots p99 latency and achieved throughput over time for profile A. This is the canonical "are we drifting?" view.
- Baselines (`testdata/baselines/forward-latency.json`) are updated only on **explicitly approved** baseline shifts — a PR with a justification, not auto-updated.

## What is NOT load-tested

- The Existing CMP Rater. Out of scope; we mock it.
- Customer-side capacity. The customer's webhook receiver has its own load testing on their side.
- Cross-region / multi-region. Single region for v1.
- Cost / billing correctness. That's the rater's domain.
- Authentication / authorization paths under load (no auth in front of the proxy by design — the upstream sender is trusted via network).

## Cross-references

- Pass/fail anchors: `09-slo.md`.
- Tests that overlap with this plan but run cheap-and-fast on every PR: `02-regression-tests.md`.
- Dashboards used to inspect load-test runs interactively: `03-grafana-dashboards.md` (same metrics; different time range).
- The `make` target that runs a profile: `05-makefile.md` (e.g. `make load PROFILE=A`).
