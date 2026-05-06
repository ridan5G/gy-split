# Plan 2 — Regression Test Suite

## Purpose

Define the test suite that protects billing on every PR and every release after launch. The Gy-tee proxy sits in the billing critical path, so regression discipline is non-optional: any internal change risks correctness or latency for the **Existing CMP Rater**.

This is a planning document — no test code is written here. It specifies *what* must be tested, *where* each test runs, and *what threshold* fails the build.

## Why regression matters specifically here

- The proxy is in the billing path. A subtle byte-for-byte change in the forwarded request — e.g. losing a trailing newline, normalizing JSON, dropping an obscure header — could make the Existing CMP Rater behave differently and corrupt charging.
- The mirror path's whole value proposition is "fire-and-forget cannot affect billing". A regression that introduces a blocking call from forward to mirror would silently violate that contract; only a deliberate test catches it.
- Configuration mistakes are the highest-risk failure mode (see installation guide); fail-closed startup must keep working as the config surface grows.

## Suite

Run on every PR unless noted as nightly or pre-release.

### 1. Forward parity (byte-identical)

- Replay a frozen corpus of CCRs through the proxy + a mock Existing CMP Rater that records what it received.
- Assert: request reaching the rater is byte-identical to what was sent (body bytes, header set, header order where preserved by HTTP, method, path).
- Assert: response returned to the upstream is byte-identical to what the rater produced.
- This is the must-pass test before any deploy. Any failure here is an instant block.

### 2. Forward latency budget

- Replay corpus at 100 ev/sec for 5 min. Measure p50/p95/p99 forward latency through the proxy and compare to a stored baseline.
- Fail the build if p99 regresses beyond a tolerance (suggested: baseline + 5 ms).
- Runs nightly (not on every PR — too expensive).

### 3. Mirror isolation

- Configure proxy with the customer webhook pointing at a chaos receiver that returns 500 / times out / sends TCP reset / has its DNS broken.
- Send 1000 CCRs.
- Assert: forward request count, success count, and latency distribution are statistically unchanged vs the no-failure run.
- Assert: only `gy_mirror_dropped_total{reason="send_error"}` rises.

### 4. Mirror payload parity

- Send a CCR through the proxy. Capture what the customer's mock receiver got.
- Assert: body bytes are identical to what the upstream sent. Headers `X-Gy-Event-Id`, `X-Gy-Mirror-Ts`, `Content-Type` are present and well-formed. `X-Gy-Signature` (when HMAC enabled) verifies against the configured key.

### 5. Drop-on-overflow

- Pin the customer webhook to "block forever" (a receiver that never responds) so the mirror channel saturates.
- Push 100k events at the proxy.
- Assert: drops are counted in `gy_mirror_dropped_total{reason="channel_full"}`. Process does not panic. Goroutine count returns to baseline within 10 s of unblocking. Memory does not grow unboundedly.

### 6. Failover / HA

- Deploy 2 proxy instances behind the NLB on a non-prod environment. Send 100 ev/sec sustained.
- `oci compute-instance terminate` one instance.
- Assert: NLB removes it within ~10 s; in-flight requests on that instance fail closed (counted; small bounded number); the survivor instance handles 100% of traffic; total billing-path errors during the failover < N.
- Runs nightly.

### 7. Fail-closed startup

- Start the proxy with each of these intentionally broken configs:
  - missing `UPSTREAM_TARGET_URL`
  - `UPSTREAM_TARGET_URL` equal to the proxy's own listener (loop guard)
  - unresolvable Vault OCID
  - unparseable webhook URL
- Assert: process exits non-zero within 5 s with a clear error log; no port is opened; no traffic is accepted.

### 8. Secret rotation

- Start the proxy. Rotate `WEBHOOK_HMAC_SECRET` in OCI Vault (or whatever rotation mechanism is implemented — periodic re-read or rolling restart).
- Assert: new events sign with the new secret within the documented window. No events drop during rotation.

### 9. Soak / leak

- Run the proxy at production rate (100 ev/sec) for 24 h on a non-prod environment.
- Assert: RSS, file descriptor count, and goroutine count are flat (allowed slope < tiny tolerance).
- Pre-release only. Not on every PR.

### 10. CCR corpus regression

- Maintain a checked-in directory of anonymized real-world CCR samples covering edge cases:
  - `null` fields (e.g. `ebi: null`, `imei: null`)
  - missing optional fields
  - unusually large bodies
  - non-ASCII UTF-8 content
  - whitespace / formatting variations
- Replay the corpus through tests #1 and #4 every PR. New corpus samples are added when a real-world incident reveals a gap.

## Test infrastructure

| Layer | Where it runs | Tooling |
|---|---|---|
| Unit tests | CI on every PR | `go test ./...` |
| Integration tests (#1, #3, #4, #5, #7, #10) | CI on every PR | In-process mocks via `httptest.Server`. No Docker required. |
| Load + latency (#2) | Nightly scheduled job | Dedicated non-prod OCI environment + load generator. Compares to stored baseline artifact. |
| Chaos / failover (#6) | Nightly scheduled job | Same environment as #2; uses `oci` CLI to terminate instances. |
| Soak (#9) | Pre-release only | Same environment, longer wall-clock. |

## Cutover guard (release gate)

In addition to the suite above, every production release must pass the **cutover guard**:

1. Deploy the candidate to a parallel non-prod NLB.
2. Shadow real traffic to it for ≥ 24 h.
3. Compare forward parity (#1) and forward latency (#2) to the current production deployment.
4. Promote only if no regression.

This is documented as part of the installation guide (`07-installation-guide.md`) but enforced by release tooling, not by humans remembering to do it.

## What's NOT regression-tested

- The **Existing CMP Rater** itself — out of scope, untouched.
- The customer's webhook receiver — that's the customer's problem.
- End-to-end with real PCEF traffic — too expensive for CI; only at cutover.
- OCI's own services (Vault, NLB, Container Instances) — assumed working.

## Storage

- Test corpus: `testdata/ccr-corpus/` in the repo, anonymized samples committed.
- Latency baseline: `testdata/baselines/forward-latency.json`, updated only on intentional baseline shifts (and explicitly approved in PR review).
- CI definitions: `.github/workflows/` or whatever CI provider is chosen.
