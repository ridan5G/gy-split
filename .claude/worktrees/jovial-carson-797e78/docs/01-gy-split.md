# Plan 1 — Gy-split Core Proxy Design

## Purpose

Authoritative design document for the **Gy-tee proxy**: a small transparent HTTP reverse proxy that sits in front of the **Existing CMP Rater** and tees a copy of every CCR-update request to a customer-supplied webhook for real-time monitoring. Anyone implementing the proxy reads this first.

## Context

The Existing CMP Rater receives Gy CCR-update events as HTTP POSTs (decoded JSON `ccr-update` payloads with `imsi`, `charging-id`, `used`, `requested`, `session-id`, etc.) and replies on the same HTTP call with the CCA. A customer wants a real-time copy of those CCRs for monitoring — without participating in the answer, without being in the billing critical path, and without any change to the Existing CMP Rater.

## Hard constraints

- **The Existing CMP Rater must not be modified.** No code, config, or deployment change.
- **Mirror failure must never affect billing.** The forward path must be fully isolated from the mirror path.
- **Fire-and-forget to the customer.** No retries, no persistence, drop under back-pressure.
- **Target throughput: 100 events/sec sustained**, with redundancy.
- Single downstream customer at launch. Design must extend to multiple customers without refactor.

## Architecture — transparent reverse proxy ("tee")

The new component is a small HTTP proxy that sits **between** the upstream sender and the Existing CMP Rater. Two jobs per request:

1. **Forward path (synchronous, must succeed):** receive the POST, buffer the body, forward to the Existing CMP Rater unchanged, wait for the CCA, return that CCA verbatim to the upstream.
2. **Mirror path (asynchronous, fire-and-forget):** push a copy of the buffered request body onto an in-memory bounded channel. A worker pool drains the channel and POSTs the body to the customer webhook. Failures, timeouts, and channel-full conditions are silently dropped and counted.

The mirror path is fully decoupled from the forward path: it never blocks the forward, and its failure cannot affect the CCA returning to the upstream.

```
                    answer (CCA) returned verbatim
        ┌────────────────────────────────────────────────────────────┐
        │                                                            │
        ▼                                                            │
  [ Upstream PCEF / sender ] ──HTTP POST CCR──▶ [ OCI NLB (internal) ]
                                                       │
                                  ┌────────────────────┴────────────────────┐
                                  ▼                                         ▼
                         [ Gy-tee proxy A ]                       [ Gy-tee proxy B ]
                          (Container Instance,                     (Container Instance,
                           Fault Domain 1)                          Fault Domain 2)
                                  │   │                                 │   │
                forward (sync) ──┘   │                  forward (sync) ─┘   │
                                     │                                      │
                            ┌────────┴──────────────────────────────────────┘
                            ▼
                   [ Existing CMP Rater — UNCHANGED ]
                       (its existing LB / IP / DNS)

                                  │   │                                 │   │
                                  │   └─── fire-and-forget HTTP POST ───┴───┐
                                  └─── fire-and-forget HTTP POST ───────────┤
                                                                            ▼
                                                                  [ Customer webhook URL ]
```

The only change outside the new proxy itself is **DNS / endpoint config on the upstream sender** so it points at the proxy NLB instead of directly at the Existing CMP Rater. No code change anywhere else.

### Why a transparent proxy and not "traffic mirroring"

OCI Network Load Balancers and API Gateway don't expose native HTTP request mirroring. Network-level VTAP packet mirroring exists but requires reassembling HTTP off raw packets and dealing with TLS — heavy and fragile. A purpose-built tiny reverse proxy is the clean OCI-native answer and gives complete control over mirror semantics (timeouts, dropping, signing, headers).

## Components

### Gy-tee proxy (new container)

- Runtime: Go (small footprint, predictable GC, `net/http` + `httputil.ReverseProxy` is enough). Python or Node.js are acceptable alternatives if the team prefers.
- Hosted on **OCI Container Instances** — 2 instances, different Fault Domains, behind an internal NLB.
- Stateless. Two responsibilities:
  - **Forward**: standard reverse proxy to `UPSTREAM_TARGET_URL`. 5 s timeout. Preserves headers, status, body, chunked semantics. This path must be boring and reliable.
  - **Tee/mirror**: as soon as the request body is read, hand a copy to an in-memory bounded channel (capacity ~50_000 ≈ 500 s of buffer at 100 ev/sec). A 16-worker pool drains the channel and POSTs to the customer webhook with a hard 2 s timeout, **no retries**.
- Output adapter interface (`Send(event []byte) error`):
  - `http_webhook` (launch impl): POST JSON body, optional HMAC-SHA256 header `X-Gy-Signature`, 2 s timeout.
  - `kafka` (future stub).
  - `websocket` (future stub).
- **Back-pressure rule**: if the local channel is full, drop the new event and increment `gy_mirror_dropped_total{reason="channel_full"}`. Forward path unaffected.
- **Critical safety property**: the goroutine doing the tee must never block the forward path. The body is read, copied to a `[]byte`, forwarded, and *attempted* to be enqueued for mirroring with a non-blocking `select { case ch <- evt: default: drop++ }`.

### Existing CMP Rater

- **Untouched.** No code, config, or deployment change beyond the upstream sender now reaching it through the new NLB→proxy hop instead of directly.
- The proxy's forward target is whatever URL/IP the upstream sender uses today.

## Configuration & secrets

All config via env vars + **OCI Vault** for secrets:

| Variable | Description |
|---|---|
| `UPSTREAM_TARGET_URL` | Existing CMP Rater endpoint (where the proxy forwards). |
| `FORWARD_TIMEOUT_MS` | Hard timeout for forward path. Default 5000. |
| `OUTPUT_ADAPTER` | `http_webhook` (launch). |
| `WEBHOOK_URL` | Customer webhook URL (mirror destination). Stored in Vault, env-injected at startup. |
| `WEBHOOK_HMAC_SECRET_OCID` | Vault OCID of HMAC secret. Optional. |
| `MIRROR_QUEUE_CAP` | In-memory channel capacity. Default 50000. |
| `MIRROR_WORKERS` | Worker pool size. Default 16. |
| `MIRROR_SEND_TIMEOUT_MS` | Hard timeout for customer webhook POST. Default 2000. |

## Output payload to the customer

The mirrored payload is the **same JSON body** the upstream sent. Headers added:

- `Content-Type: application/json`
- `X-Gy-Event-Id: <id from payload, parsed best-effort>`
- `X-Gy-Signature: sha256=<hex>` (if HMAC enabled).
- `X-Gy-Mirror-Ts: <ISO-8601 receive time at proxy>`

The customer never sees the CCA; only the CCR. That matches the requirement ("same request without answering").

## Capacity & redundancy (target: 100 events/sec)

### Volume math
- 100 ev/sec × ~1 KB/event ≈ **100 KB/sec**, ~360 MB/hour, ~260 GB/month of egress to the customer.
- Two proxy instances each handle ~50 ev/sec normally; either alone can carry 100 ev/sec if the other dies.
- A 50_000-slot in-memory mirror channel = ~500 s of buffer per proxy at full input rate.

### Redundancy

| Layer | Strategy |
|---|---|
| **NLB in front of proxies** | OCI Network Load Balancer, internal, health-checks both proxies on `/healthz`. Single regional resource; managed, multi-AD. |
| **Gy-tee proxy** | 2 active container instances, different Fault Domains. NLB round-robins; either survives the other's loss. |
| **Forward path failure isolation** | Forward and mirror are independent goroutines. Mirror failures cannot delay or fail the forward. Forward failures cause an immediate 502 to the upstream and still mirror the request. |
| **Existing CMP Rater** | Untouched. Its existing redundancy is preserved. |
| **OCI Vault** | Regional, multi-AD by default. |
| **Webhook delivery to customer** | No retries by design. 2 s timeout. |
| **Network egress** | Service Gateway for OCI services (free). NAT Gateway for outbound webhook to public customer URL (or FastConnect / Site-to-Site VPN if private). |
| **Image / config** | Proxy image in OCIR, pinned by digest; config in env vars + Vault. |

### Sizing

- Proxy: **0.5 vCPU, 512 MB RAM** per instance × 2 instances. Generous; CPU at 100 ev/sec sits in single-digit percent. Each instance can handle ~5,000 ev/sec — 50× headroom.
- Latency overhead added by the proxy (forward path): typically **< 2 ms** in-region. The mirror tee adds zero to the forward path (non-blocking enqueue).

### Failure-mode cheat sheet

- **Customer webhook down** → mirror drops on timeout, drop counter rises. Forward and billing unaffected.
- **One proxy dies** → NLB removes it in ~10 s. Survivor takes 100% of traffic.
- **Both proxies die** → upstream gets connection failures from the NLB. **Breaks billing** — alarm at highest priority.
- **Existing CMP Rater down** → proxy returns 502 to the upstream. Mirror still copies the request (customer sees attempted-but-undelivered).
- **Network partition between proxy and customer** → mirror drops at the source. Forward unaffected.

## OCI cost line items

Sized for 100 ev/sec sustained, ~1 KB/event, single customer, two proxy replicas.

| # | Service | What is billed | Quantity |
|---|---|---|---|
| 1 | OCI Container Instances | vCPU-hour + GB-hour | 2 × 0.5 vCPU × 730 h = 730 vCPU-h + 730 GB-h |
| 2 | OCI Network Load Balancer (internal) | Per LB-hour and per Mbps band | 1 NLB × 730 h |
| 3 | OCI Vault — key versions | Per software key version per month | ~3 key-versions/mo |
| 4 | OCI Vault — API calls | Per 10k crypto operations | a few thousand/mo |
| 5 | OCI Monitoring — custom metric ingestion | Per million data points | ~0.9 M/mo |
| 6 | OCI Logging — log ingestion | Per GB | sampled to ~1 GB/mo |
| 7 | NAT Gateway *(if customer URL is public)* | Per GB processed | up to ~260 GB/mo |
| 8 | Outbound data transfer | First 10 TB/region/mo free; then per GB | 260 GB/mo → likely $0 |
| 9 | OCIR | Per GB-month image storage | ~50 MB → negligible |
| 10 | FastConnect / VPN *(if customer endpoint is private)* | Per port-hour or VPN connection-hour | conditional |
| 11 | OCI Service Gateway | Free | — |

### What's NOT on the bill
- ❌ OCI Streaming partition-hours, PUT/GET, retained-message storage. No durable bus exists in this design.
- ❌ Database / object storage. Nothing is persisted.
- ❌ Any cost line for the Existing CMP Rater. Untouched.

### Cost-control levers
- Don't log every event at INFO. Sample at 1% or aggregate to counters. Single biggest swing factor.
- Use the smallest NLB shape that meets throughput.
- 2 proxy replicas is the redundancy minimum; resist adding a third unless metrics show saturation.

## Suggested code layout (for the future implementation phase)

No code is written now. When the team builds it:

- `cmd/tee/main.go` — entry point.
- `internal/forward/proxy.go` — reverse proxy to `UPSTREAM_TARGET_URL`.
- `internal/tee/tee.go` — non-blocking enqueue from the forward path; never affects forward.
- `internal/output/adapter.go` — `Send(event []byte) error` interface + registry.
- `internal/output/http_webhook.go` — launch adapter, HMAC, timeout, no-retry.
- `internal/queue/bounded.go` — bounded channel + worker pool with drop-on-full.
- `deploy/oci/container-instance.tf` — 2 instances, different FDs.
- `deploy/oci/nlb.tf` — internal NLB + health checks.
- `deploy/oci/vault.tf` — secrets for webhook URL and HMAC.

## Out of scope for v1

- Per-tenant filtering / multi-customer routing (the adapter interface and a routing layer slot in cleanly).
- Replay of historical events (would require a durable bus + storage — explicitly removed from v1).
- Encryption of the payload at rest (no rest in v1; in-flight TLS only).
- Mirroring the CCA back to the customer (only the CCR is mirrored, per the requirement "same request without answering").

## Cross-references

- Regression tests: see `02-regression-tests.md`.
- Dashboards: see `03-grafana-dashboards.md`.
- Alerts: see `04-prometheus-alerts.md`.
- Build / deploy / undeploy targets: see `05-makefile.md`.
- Decommissioning: see `06-uninstall.md`.
- Installation walkthrough: see `07-installation-guide.md`.
