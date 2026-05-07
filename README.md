# Gy CCR-Update Mirror ("Gy-split") — Plan

## Context

Today the Existing CMP Rater receives Gy CCR-update events as HTTP POSTs (decoded to JSON, e.g. `ccr-update` payloads with `imsi`, `charging-id`, `used`, `requested`, `session-id`, etc.) and replies on the same HTTP call with the CCA (the answer). A customer wants to receive a real-time copy of those same CCR events for monitoring purposes — they must NOT answer them, must NOT be in the billing critical path, and must not affect the live Existing CMP Rater in any way.

**Hard constraint: the Existing CMP Rater must not be modified.** The mirror must capture the CCR without any code change in the Existing CMP Rater.

Working directory is empty; this is a greenfield design.

Confirmed requirements (from clarifying Q&A):
- Input today: HTTP webhook / REST into the Existing CMP Rater.
- Output to customer: pluggable per tenant (only one customer for now → single HTTP webhook target, but the output adapter is pluggable).
- Reliability: **fire-and-forget** to the customer — drop events under back-pressure rather than block the Existing CMP Rater. **No persistence required.**
- Deployment: **separate service** (sidecar / standalone). A mirror failure must not affect billing.
- Infra: **Oracle Cloud Infrastructure (OCI)**.
- Single downstream customer; design must extend cleanly to multiple later.
- Target throughput: **100 events/sec sustained** with redundancy.
- **Existing CMP Rater is not to be touched.**

## Architecture — transparent reverse proxy ("tee")

The new component is a small HTTP proxy that sits **between** the upstream sender and the Existing CMP Rater. It does two jobs on every request:

1. **Forward path (synchronous, must succeed):** receive the POST, buffer the body, forward it to the Existing CMP Rater unchanged, wait for the CCA, return that CCA verbatim to the upstream.
2. **Mirror path (asynchronous, fire-and-forget):** push a copy of the buffered request body onto an in-memory bounded channel. A worker pool drains the channel and POSTs the body to the customer webhook. Failures, timeouts, and channel-full conditions are silently dropped and counted.

The mirror path is fully decoupled from the forward path: it never blocks the forward, and its failure cannot affect the CCA returning to the upstream.
![Screenshot](Gysplitv1.png)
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
OCI Network Load Balancers and API Gateway don't expose native HTTP request mirroring (the way some L7 proxies do). Network-level VTAP packet mirroring exists but requires reassembling HTTP off raw packets and dealing with TLS, which is heavy and fragile. A purpose-built tiny reverse proxy is the clean OCI-native answer and gives us complete control over the mirror semantics (timeouts, dropping, signing, headers).

## Components

### 1. Gy-tee proxy (new container)
- Runtime: Go (small footprint, predictable GC, `net/http` + `httputil.ReverseProxy` is enough). Python or Node.js are acceptable alternatives if the team prefers.
- Hosted on **OCI Container Instances** — 2 instances, different Fault Domains, behind an internal NLB.
- Stateless. Two responsibilities, separated:
  1. **Forward**: standard reverse proxy to the Existing CMP Rater URL. Configurable timeout (e.g. 5 s), preserves headers, status, body, and trailing chunked semantics. This path must be boring and reliable.
  2. **Tee/mirror**: as soon as the request body is read, hand a copy to an in-memory bounded channel (capacity ~50_000 ≈ 500 s of buffer at 100 ev/sec). A worker pool (16 workers) drains the channel and POSTs to the customer webhook with a hard 2 s timeout, **no retries**.
- Output adapter interface (`Send(event []byte) error`) with implementations:
  - `http_webhook` (launch implementation): POST JSON body, optional HMAC-SHA256 header `X-Gy-Signature`, 2 s timeout.
  - `kafka` (stub for future).
  - `websocket` (stub for future).
  - Selected by config at startup.
- **Back-pressure rule**: if the local channel is full (customer slow/down), drop the new event and increment `gy_mirror_dropped_total{reason="channel_full"}`. The forward path is unaffected.
- **Critical safety property**: the goroutine doing the tee must never block the forward path. The body is read, copied to a `[]byte`, forwarded, and *attempted* to be enqueued for mirroring with a non-blocking `select { case ch <- evt: default: drop++ }`. The forward path never awaits the customer call.

### 2. Existing CMP Rater
- **Untouched.** No code, config, or deployment change beyond the upstream sender now reaching it through the new NLB→proxy hop instead of directly.
- The proxy's forward target is whatever URL/IP the upstream sender uses today.

### 3. Configuration & secrets
All config via env vars + **OCI Vault** for secrets:
- `UPSTREAM_TARGET_URL` (the Existing CMP Rater endpoint)
- `FORWARD_TIMEOUT_MS`
- `OUTPUT_ADAPTER` = `http_webhook`
- `WEBHOOK_URL`, `WEBHOOK_HMAC_SECRET_OCID` (optional)
- `MIRROR_QUEUE_CAP`, `MIRROR_WORKERS`, `MIRROR_SEND_TIMEOUT_MS`
- The customer webhook URL and HMAC secret live in OCI Vault; rotated without redeploy.

### 4. Observability
- **OCI Monitoring** custom metrics from the proxy:
  - `gy_forward_requests_total{status}`, `gy_forward_latency_ms` (histogram).
  - `gy_mirror_received_total`, `gy_mirror_dropped_total{reason}`, `gy_mirror_send_latency_ms` (histogram), `gy_mirror_queue_depth`.
- **OCI Logging**: structured JSON logs; **sample event-level logs at 1%** to keep ingest cost down. Counters are aggregated and emitted on a fixed cadence.
- Alarms:
  - Forward path: `gy_forward_latency_ms p99 > baseline + 50 ms` for 5 min, OR any 5xx rate > 0.1% for 2 min — page immediately (this is billing-critical now).
  - Mirror path: drop rate > 1% of input rate over 5 min, or queue depth > 80% of capacity for 2 min — page on-call but do not page billing.
- The CCR contains IMSI/MSISDN — confirm with security/legal that mirroring this to the customer is contractually allowed before go-live.

## Output payload to the customer

The mirrored payload is the **same JSON body** the upstream sent. Headers added:
- `Content-Type: application/json`
- `X-Gy-Event-Id: <id from payload, parsed best-effort>`
- `X-Gy-Signature: sha256=<hex>` if HMAC is enabled.
- `X-Gy-Mirror-Ts: <ISO-8601 receive time at proxy>`

The customer never sees the CCA; only the CCR. That matches the requirement ("same request without answering").

## Capacity & redundancy (target: 100 events/sec)

### Volume math
- 100 ev/sec × ~1 KB/event ≈ **100 KB/sec**, ~360 MB/hour, ~260 GB/month of egress to the customer.
- Two proxy instances each handle ~50 ev/sec normally; either can carry 100 ev/sec alone if the other dies.
- A 50_000-slot in-memory mirror channel = ~500 s of buffer per proxy at full input rate.

### Redundancy design

| Layer | Strategy |
|---|---|
| **NLB in front of proxies** | OCI Network Load Balancer, internal, health-checks both proxies on `/healthz`. Single regional resource; managed, multi-AD. |
| **Gy-tee proxy** | **2 active container instances**, **different Fault Domains** (or different ADs in 3-AD regions). NLB round-robins; either survives the other's loss. |
| **Forward path failure isolation** | Forward and mirror are independent goroutines/tasks; mirror failures cannot delay or fail the forward. Forward failures (Existing CMP Rater unreachable) cause an immediate 502 to the upstream, *and* still mirror the request (configurable; default ON, so the customer also sees attempted-but-undelivered events). |
| **Existing CMP Rater** | Untouched. Its existing redundancy (whatever it has today) is preserved. The proxy forwards to the same target it always reached. |
| **OCI Vault** | Regional, multi-AD by default. |
| **Webhook delivery to customer** | No retries by design. 2 s timeout to avoid head-of-line blocking. |
| **Network egress** | **Service Gateway** for OCI services (Vault, Monitoring, Logging) — no charge. **NAT Gateway** for outbound webhook to a public customer URL (or **FastConnect / Site-to-Site VPN** if private). |
| **Image / config** | Proxy image in **OCIR**, pinned by digest; config in env vars + Vault. |

### Sizing for 100 ev/sec
- Proxy: **0.5 vCPU, 512 MB RAM** per instance × 2 instances. Generous; CPU at 100 ev/sec sits in single-digit percent. Each instance can comfortably handle ~5,000 ev/sec on this shape — 50× headroom.
- Latency overhead added by the proxy (forward path): typically **< 2 ms** in-region (TCP connect reuse + body buffer). The mirror tee adds zero to the forward path (it's a non-blocking enqueue).
- Headroom: this absorbs ~10× bursts (1000 ev/sec) before the mirror channel even starts to fill.

### Failure-mode cheat sheet
- **Customer webhook down** → mirror drops on timeout, drop counter rises. Forward path and billing unaffected. Alarm fires.
- **One proxy dies** → NLB removes it from rotation in ~10 s. Survivor takes 100% of traffic; has the headroom.
- **Both proxies die** → upstream gets connection failures from the NLB. **This breaks billing**, same as if a load balancer in front of the Existing CMP Rater died — it must be alarmed at the highest priority. Mitigations: 2 replicas in different FDs, simple/audited code, fast restart, automatic instance replacement.
- **Existing CMP Rater down** → proxy returns 502 to the upstream (forward failure). Mirror still copies the request to the customer (so they see what was attempted). This is the same outcome the upstream would see today minus the proxy.
- **Network partition between proxy and customer** → mirror drops at the source. Forward path and billing unaffected.

## OCI cost line items

Sized for 100 ev/sec sustained, ~1 KB/event, single customer, two proxy replicas.

| # | OCI service | What is billed | Quantity at 100 ev/sec |
|---|---|---|---|
| 1 | **OCI Container Instances** | vCPU-hour + GB-hour | 2 instances × 0.5 vCPU × 730 h = **730 vCPU-h** + 2 × 0.5 GB × 730 h = **730 GB-h** |
| 2 | **OCI Network Load Balancer** (internal) | Per LB-hour and per Mbps band depending on shape | 1 NLB × 730 h |
| 3 | **OCI Vault** — key versions | Per software key version per month (HSM-protected costs more) | 2–3 secrets → **~3 key-versions/mo** |
| 4 | **OCI Vault** — API calls | Per 10k cryptographic operations | a few thousand/mo; usually under any free tier |
| 5 | **OCI Monitoring** — custom metric ingestion | Per million data points ingested | ~10 metrics × 1/min × 2 instances × 43,800 min ≈ **~0.9 M/mo** |
| 6 | **OCI Logging** — log ingestion | Per GB ingested | structured logs, **sampled** to ~1 GB/mo. Without sampling, ~52 GB/mo. |
| 7 | **NAT Gateway** *(only if customer URL is on the public internet)* | Per GB processed | up to ~260 GB/mo |
| 8 | **Outbound data transfer to internet** | First 10 TB/region/mo free; then per GB | 260 GB/mo → **likely $0** under the free tier |
| 9 | **OCIR (Container Registry)** | Per GB-month image storage | 1 image × ~50 MB → negligible |
| 10 | **FastConnect / Site-to-Site VPN** *(only if customer endpoint is private)* | Per port-hour or per VPN connection-hour | 1 connection × 730 h |
| 11 | **OCI Service Gateway** | No charge (free) | — |

Items in *italics* are conditional. Items 1, 2, 5, 6 are unavoidable; 3–4 nearly free; 7–8 only if the customer is on the public internet; 10 only if private connectivity is required.

### What's NOT on the bill
- ❌ OCI Streaming partition-hours, PUT/GET, retained-message storage. No durable bus exists in this design.
- ❌ Database / object storage. Nothing is persisted.
- ❌ Any cost line for the Existing CMP Rater. Untouched.

### Cost-control levers
- Don't log every event at INFO. Sample at 1% or aggregate to counters. Single biggest swing factor.
- Use the smallest NLB shape that meets throughput.
- 2 proxy replicas is the redundancy minimum; resist adding a third unless metrics show the 2 are saturated.

## Verification

1. **Forward parity**: with the proxy in the path, replay a recorded set of CCRs from a non-prod sender and assert that for every request the Existing CMP Rater receives byte-identical body, headers, and method, and the upstream receives byte-identical CCA. This is the must-pass test before any cutover.
2. **Forward latency budget**: measure p50/p95/p99 with and without the proxy at 100 ev/sec. Added latency must be < 5 ms p99 in-region.
3. **Mirror receive → webhook**: spin up a local HTTP receiver as the customer, point `WEBHOOK_URL` at it, send a known CCR through the proxy, assert the receiver gets byte-identical JSON plus correct headers and HMAC.
4. **Mirror failure isolation**: stop the customer webhook; assert (a) forward path latency and success rate are unchanged, (b) `gy_mirror_dropped_total{reason="channel_full" or "send_error"}` increments cleanly, (c) memory usage stays flat.
5. **Back-pressure / drop behavior**: pause the customer for 30 s while sending 1000 ev/s; mirror drops cleanly, no memory growth, recovery immediate when receiver returns.
6. **Redundancy**: kill one proxy container; verify NLB removes it within ~10 s, in-flight forward requests on that instance fail closed (upstream sees 502 on those few), traffic flows to the survivor immediately.
7. **Auth / signing**: customer verifies the HMAC of a sample event using the shared secret pulled from OCI Vault.
8. **Cutover dry-run**: shadow the proxy on a parallel DNS name first; only flip the production sender's URL once items 1–2 pass for 24 h.

## Critical files (to be created)

Greenfield, so no existing files. Suggested layout:
- `cmd/tee/main.go` — entry point.
- `internal/forward/proxy.go` — reverse proxy to `UPSTREAM_TARGET_URL`.
- `internal/tee/tee.go` — non-blocking enqueue from the forward path; never affects forward.
- `internal/output/adapter.go` — `Send(event []byte) error` interface + registry.
- `internal/output/http_webhook.go` — launch adapter, HMAC, timeout, no-retry.
- `internal/queue/bounded.go` — bounded channel + worker pool with drop-on-full.
- `deploy/oci/container-instance.tf` — 2 instances, different FDs.
- `deploy/oci/nlb.tf` — internal NLB + health checks.
- `deploy/oci/vault.tf` — secrets for webhook URL and HMAC.

## Out of scope for v1 (note for later)

- Per-tenant filtering / multiple customers (the adapter interface and a routing layer slot in cleanly).
- Replay of historical events (would require adding a durable bus + storage — explicitly removed from v1).
- Encryption of the payload at rest (no rest in v1; in-flight TLS only).
- Mirroring the CCA back to the customer (only the CCR is mirrored, per the requirement "same request without answering").
