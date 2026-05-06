# Plan 7 — Installation Guide

## Purpose

Lead a new operator from "empty repo" to "Gy-split running in production" without surprises. The hard part is **not** the OCI provisioning; it's understanding why several similar-looking URLs are configured separately. This document spends explicit time on that, because confusing the URLs is the #1 cause of operator mistakes — including ones that break billing.

## Prerequisites

- OCI tenancy access with rights to create Container Instances, an internal NLB, and Vault secrets in the target compartment.
- A target compartment OCID.
- A VCN with a private subnet for the proxy and a service gateway for OCI services. NAT Gateway only if the customer webhook is on the public internet.
- An OCIR repository for the proxy image.
- Local tooling installed: `oci` CLI (logged in), `terraform` (≥ the version pinned in `deploy/oci/`), `make`, `go` (matching the `go.mod` toolchain).
- The customer's webhook URL agreed and documented.
- A 32-byte HMAC secret agreed (or generated); plan to store it in Vault, never in env files.
- The Existing CMP Rater's URL — exactly the URL the upstream sender uses today.

## Step 1 — Clone & configure

```
git clone <repo>
cd Gy-split
cp .env.example .env
```

Edit `.env`. Every variable is explained in **The four URLs** below before you set them.

## The four URLs (read this BEFORE setting anything)

This is the most important section in this guide. The proxy sits between **three different actors** (upstream sender, Existing CMP Rater, customer), and each has its own URL with its own owner, lifecycle, and failure policy. If you confuse two of them, you can break billing or silently lose monitoring traffic.

### Why they must be separate variables

| Variable | What it is | Who owns it | Failure policy | Why it must be separate |
|---|---|---|---|---|
| `UPSTREAM_TARGET_URL` | The URL the proxy **forwards CCRs to**. **Today's URL of the Existing CMP Rater.** | The CMP Rater team. | **Hard.** A failure here is a billing outage and pages immediately. | This is the billing endpoint. The proxy must be a transparent passthrough to *exactly* this URL. **Confusing it with the listener URL** would make the proxy forward to itself → infinite loop. **Confusing it with the webhook URL** would send real billing traffic to the customer's monitoring endpoint and CCAs would never be generated → outage. |
| `WEBHOOK_URL` | The URL the proxy sends the **mirror copy** to, for monitoring. | The customer (or their integration team). | **Soft.** Failures are silently dropped, counted, and alarmed at P2. Never affects billing. | This is read-only monitoring. It must NOT be in the billing path. **Confusing it with `UPSTREAM_TARGET_URL`** would silently swallow CCRs and break billing. |
| **Listener URL** (the proxy's NLB FQDN, e.g. `gy-split.internal.company.tld`) | The URL the **upstream sender (PCEF) posts to**. The new entry point. | The Gy-split / SRE team. Set up by Terraform. | **Hard.** If unreachable, billing breaks (same as if a load balancer in front of the rater died). | This is the only URL the upstream sender's config changes to. The Existing CMP Rater's URL doesn't change; it just stops being directly addressed by the sender. **Treating these as the same field** is what causes the most operator mistakes during cutover. |
| `WEBHOOK_HMAC_SECRET_OCID` (a Vault OCID, not a URL — but on the same form) | OCI Vault secret OCID for HMAC-signing mirror payloads. | The Gy-split team; the secret value is shared with the customer out-of-band. | Soft. If signing fails, mirror events drop with a P3 alert. | Stored in Vault, never in code or env files; rotated independently. The mental model is the same as a URL: **a credential attached to the customer destination, with its own lifecycle**. |

### Rule of thumb

- `UPSTREAM_TARGET_URL` is **inbound to the rater** (proxy → CMP Rater, **billing-critical**).
- `WEBHOOK_URL` is **outbound to the customer** (proxy → customer, **fire-and-forget**).
- The listener URL is **what the sender talks to** (sender → proxy, **billing-critical**).

Three different actors, three different failure policies, three different change windows. Hence three separate configs.

### Self-check before continuing

Answer these out loud:

1. If I post a CCR to `UPSTREAM_TARGET_URL` directly, does the customer see it? (No — the proxy isn't involved.)
2. If I post a CCR to `WEBHOOK_URL` directly, does the rater bill it? (No — that's the customer's monitoring endpoint.)
3. If I post a CCR to the listener URL, who answers? (The Existing CMP Rater, via the proxy. The customer also sees a copy.)

If any answer is unclear, re-read the table before doing Step 2.

## Step 2 — Provision OCI resources

```
make plan                # show what Terraform will create
make deploy              # apply: NLB + 2 Container Instances + Vault entries + image roll
```

What gets created (cross-reference: `01-gy-split.md`):
- An internal NLB with two backends (one per Container Instance).
- 2 Container Instances in different Fault Domains, running the Gy-tee proxy image.
- Vault secret entries for the webhook URL and HMAC key (if not already present).
- IAM policy granting the Container Instances read access to those Vault secrets.
- OCI Monitoring custom-metric registrations.
- OCI Logging log group + log object for the proxy.

What does NOT get created:
- Anything inside the Existing CMP Rater's compartment.
- The shared VCN / subnets (assumed to exist).
- The OCIR repository (assumed to exist).
- The Prometheus and Grafana provisioning — that's a separate plane (see `03-grafana-dashboards.md` and `04-prometheus-alerts.md` for those tasks).

## Step 3 — Smoke test

```
make smoke
```

This:
1. Generates one synthetic CCR JSON payload.
2. POSTs it to the listener URL.
3. Asserts a CCA came back.
4. Asserts the customer mock receiver (or the real customer endpoint, if agreed) saw a copy.
5. Prints PASS/FAIL.

If it fails, check `make logs` and the **Common mistakes** section below before re-running.

## Step 4 — Pre-cutover validation (24 h shadow)

Do not flip the upstream sender's URL yet. Instead:

1. Bring the proxy live on a **parallel DNS name** (`gy-split-shadow.internal.company.tld`) pointing at the same NLB.
2. Configure the upstream sender (or a traffic-replay tool) to send a copy of production traffic at the shadow listener for ≥ 24 h.
3. Watch Dashboard A (`03-grafana-dashboards.md`) — forward latency p99 must be within +5 ms of the rater's direct-call baseline; 5xx rate must be statistically unchanged.
4. Watch Dashboard B — mirror received rate should track the shadow input rate 1:1; drops should be effectively 0.
5. Run `make test` → all regression tests pass.

Only proceed to Step 5 when these are satisfied.

## Step 5 — Cutover

1. Open a change window with billing on-call standing by.
2. Update the upstream sender's destination URL from the Existing CMP Rater's direct URL to the **listener URL**.
3. Wait for DNS / sender config to propagate.
4. Watch Dashboard A for 30 min. Latency p99, 5xx rate, and healthy-backend count must stay green.
5. Notify the customer that mirror traffic is flowing. They confirm receipt.
6. Close the change window.

Rollback at any time: revert the sender's URL to the Existing CMP Rater's direct URL. The Gy-split stack stays up, but receives no traffic until you point the sender back at it.

## Step 6 — Day-2 operations

- **Rotate the HMAC secret**: store a new secret version in Vault; restart the proxy or wait for the next periodic re-read (whichever is implemented). Coordinate with the customer's verification side.
- **Change the customer webhook URL**: update the Vault secret with the new URL; restart or re-read.
- **Scale the proxy**: increase Container Instance vCPU/memory in the Terraform config; `make deploy` rolls them. Adding a third replica is unusual at 100 ev/sec but supported.
- **Roll a new image**: `make build && make push && make deploy IMAGE_TAG=<new-sha>`. Terraform performs an image-only roll (NLB and instances are not recreated).
- **Roll back an image**: `make rollback` (uses the known-good marker).

## Common mistakes & how to recover

### "I set `WEBHOOK_URL` to the Existing CMP Rater"
- **What happens**: every CCR is posted twice to the rater — once via the forward path, once via the mirror. The rater logs duplicates; the customer sees nothing.
- **Fix**: correct the Vault secret value, restart the proxy. No data loss because mirror is fire-and-forget; the customer never received anything yet.

### "I set `UPSTREAM_TARGET_URL` to the listener"
- **What happens**: the proxy forwards to itself → infinite loop → starvation.
- **Fix**: the proxy has a startup self-check that rejects targets equal to its own listener (planned guard). It exits non-zero with a clear error. Set `UPSTREAM_TARGET_URL` to the rater's actual URL and redeploy. Until then, the NLB has no healthy backends, so the upstream sees connection errors — billing is paused, not corrupted.

### "I left the upstream sender pointing at the old direct URL"
- **What happens**: traffic still reaches the rater (good), but the proxy receives nothing (mirror is silently inactive).
- **Detection**: Dashboard A panel #1 shows zero forward request rate. The cutover step 5's 30 min watch catches this.
- **Fix**: actually update the sender's URL.

### "`make deploy` failed half-way"
- **What happens**: Terraform may have created the NLB but not both Container Instances, or vice versa.
- **Fix**: `make deploy` is idempotent — re-run it. Terraform reconciles to desired state.

### "I can't find the listener URL"
- **Where it lives**: emitted as a Terraform output after `make deploy`. Also visible in the OCI console under the NLB's "Public/Private FQDN" field.

## Appendix

- Example `.env`: `.env.example` in the repo root.
- Example Terraform variable file: `deploy/oci/terraform.tfvars.example`.
- `oci` CLI command cheatsheet for ad-hoc inspection (logs, metrics, secret read).

## Cross-references

- Architecture and component design: `01-gy-split.md`.
- Tests that gate the deploy: `02-regression-tests.md`.
- Dashboards to watch during cutover: `03-grafana-dashboards.md`.
- Alerts that page during cutover: `04-prometheus-alerts.md`.
- Make targets used in this guide: `05-makefile.md`.
- The reverse procedure: `06-uninstall.md`.
