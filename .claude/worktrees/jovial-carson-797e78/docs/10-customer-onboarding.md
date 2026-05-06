# Plan 10 — Customer Onboarding & Offboarding

## Purpose

Document the end-to-end procedure for bringing a customer onto the Gy-split mirror feed and for taking them off cleanly. v1 supports a single customer; this document is also the groundwork for the v2 multi-customer design (per-tenant routing).

Onboarding has three planes that must all succeed: **legal** (can we send this data at all), **technical** (can the bytes flow), and **operational** (do both sides know what to do when it breaks).

---

## Pre-onboarding (LEGAL plane — must complete first)

Do not proceed to technical onboarding until every line is signed off in writing.

- [ ] **Data scope agreed.** Which fields of the CCR-update are mirrored to the customer. Default: identity-passthrough (everything). If the customer is to receive less, that's a v2 filter and not in scope.
- [ ] **Legal/compliance sign-off.** CCRs contain subscriber identifiers (IMSI, MSISDN, sometimes IMEI). Confirm with legal that mirroring these to this specific customer is allowed under:
  - GDPR (or local equivalent).
  - Local telecom-data regulations.
  - The customer's data-processing agreement (DPA).
  - The customer's data-residency requirements (where the customer's webhook receiver is hosted).
- [ ] **Customer DPA in force.** Signed Data Processing Agreement covering mirror traffic.
- [ ] **Retention agreed.** How long the customer may store the events. Operator does not enforce — this is a contractual obligation.
- [ ] **Subprocessors disclosed.** If the customer uses a third party (e.g. a cloud SIEM) that will see the events, the customer's DPA must permit it.
- [ ] **Incident-notification path.** Who at the customer is notified if mirror data is exposed; SLA on that notification.

A copy of the sign-off lives in the operations record alongside the deploy artifacts.

---

## Technical onboarding

Once legal is clear, this is the order. Most steps map to commands documented elsewhere; this page is the spine.

### 1. Agree URLs and credentials

- Customer provides: their webhook URL (HTTPS). Confirms TLS chain reachable.
- Operator generates: a 32-byte HMAC secret (cryptographically random). Stores in OCI Vault. Shares with the customer **out-of-band** (encrypted email, password manager share — not in a ticket comment).
- Operator confirms: the customer's TLS certificate is valid from the proxy's egress (ad-hoc `curl` from a non-prod proxy instance). If the customer uses a private CA, the CA bundle goes into a Vault secret too.

### 2. Network path

- If the customer's webhook is on the public internet: NAT Gateway is already in place. Operator confirms egress works.
- If the customer's webhook is private: provision a FastConnect or Site-to-Site VPN. Coordinate with the platform team; this can take days, plan accordingly.
- If the customer wants source-IP allowlisting: operator gives the customer the NAT Gateway public IP (or the FastConnect peering address). **This IP is shared across many services in the tenancy** — the customer must know that.

### 3. Configure the proxy

- Operator updates Vault secrets:
  - `webhook-url` → customer's URL.
  - `webhook-hmac-secret` → the agreed 32-byte secret.
- Operator runs `make deploy` to roll the proxy with the new config (per `05-makefile.md`).

### 4. Smoke test (operator-side)

- `make smoke` posts a synthetic CCR. Customer mock receiver (or real receiver in a debug mode) must see exactly one event with a valid HMAC.
- If HMAC validation fails: secrets out of sync. Re-share, do not ship the wrong secret over the wire.

### 5. Customer-side acceptance test

- Customer runs their integration's own end-to-end test against the smoke event.
- Customer confirms: schema parsed correctly, signature verified, dedupe by `X-Gy-Event-Id` works, event stored / forwarded as planned on their side.
- Both sides sign off in writing.

### 6. Production cutover

- If this is the first customer (and the proxy is being installed for the first time), follow `07-installation-guide.md` Step 4 + Step 5.
- If this is an additional customer (v2): scope of routing config + a parallel adapter — out of scope for v1.

### 7. Post-cutover monitoring

- Operator watches Dashboard B (mirror) for 24 h: drop rate, send latency, 2xx rate.
- Customer watches their own ingestion metrics for 24 h.
- If either side sees anomalies, escalate via the agreed channel. Do not silently absorb errors.

---

## Operational handshake

Document, once, and reference forever:

- **Communication channel** — shared email distro and/or chat channel between operator on-call and customer integration team. *Not* per-incident; permanent.
- **Customer's escalation path** — who the operator calls if the customer's webhook is down for hours and we can't reach the named contact.
- **Operator's escalation path** — who the customer calls if mirror traffic stops and the dashboards say all is well on our side (suggesting a network issue between us).
- **Secret-rotation calendar** — agreed cadence (e.g. every 90 days). Both sides put it on the calendar.
- **Contract-version migration window** — if Gy-split bumps `X-Gy-Version` (per `08-customer-webhook-contract.md`), how many weeks' notice the customer gets.
- **Data-incident drill** — at least once per year, both sides walk through "what if a customer received another customer's data?" (won't happen in v1 with single-customer; will matter in v2).

---

## Day-2 procedures

### Rotate the customer's HMAC secret
1. Operator generates a new 32-byte secret.
2. Operator stores it as a new version in Vault.
3. Operator shares with the customer out-of-band; customer prepares to accept either old or new for an overlap window.
4. Operator restarts the proxy (or it picks up on next periodic re-read, depending on implementation).
5. Customer drops the old secret after the overlap window.
6. Operator confirms `gy_mirror_hmac_failures_total == 0` for 24 h post-rotation.

### Change the customer's webhook URL
1. Customer agrees a maintenance window (events sent during the swap may drop — fire-and-forget).
2. Operator updates Vault `webhook-url`. Restart proxy.
3. Run `make smoke` against the new URL.
4. Watch Dashboard B for 1 h.

### Customer reports mirror traffic loss
1. Operator opens Dashboard B. Compares received vs send rates and drop reasons.
2. If drops are `send_error` / `timeout`: customer side. Operator shares dashboard screenshots; customer investigates.
3. If drops are `channel_full`: customer is too slow to keep up. Customer must scale or pre-buffer; operator's queue is bounded by design.
4. If received rate has fallen relative to forward rate: bug on operator side. Operator captures profile, opens a P2 ticket, fixes.

---

## Offboarding

Mirror-feed termination has three planes too: **technical**, **legal**, **historical**.

### Pre-offboarding checklist

- [ ] Customer notified, in writing, of the cutoff date and time.
- [ ] Final 24 h of Dashboard B captured as PDF for the operations record.
- [ ] Final list of HMAC secret versions and their active dates captured for compliance audit.
- [ ] Confirmation that customer no longer has a business need for the feed (so it is not re-enabled accidentally).

### Technical offboarding

1. Operator updates Vault `webhook-url` to a known black-hole value (or removes it and disables the adapter).
2. `make deploy` to roll the change. Mirror traffic stops.
3. Confirm `gy_mirror_send_total` for the customer drops to 0 for ≥ 5 min.
4. After a soak window (e.g. 30 days), purge the customer's HMAC secret from Vault.
5. If this was the last/only customer and the entire Gy-split system is being decommissioned, follow `06-uninstall.md` instead.

### Legal offboarding

- Customer confirms in writing that they have deleted any retained CCR data per the DPA.
- Operator's own logs and metrics retention is unchanged — they're operator data, not customer data.

### Historical record

The customer's onboarding record (legal sign-offs, secret rotation calendar, incident history) is kept in the operations archive per the operator's own retention policy. Do not delete; future audits or disputes may need it.

---

## Out of scope

- **Multiple simultaneous customers.** v1 is single-customer. Adding a second customer requires v2 routing — each gets its own adapter, its own Vault secret, its own filter. Same legal/technical/operational planes per customer.
- **Self-service onboarding portals.** Out of scope. v1 onboarding is operator-mediated.
- **Tiered SLOs per customer.** v1 has one SLO posture (`09-slo.md`); future tiers can sit on top of v2 routing.

## Cross-references

- The contract the customer's receiver implements: `08-customer-webhook-contract.md`.
- What we do and don't promise on availability: `09-slo.md`.
- The proxy that emits the events: `01-gy-split.md`.
- How the system is shut down entirely: `06-uninstall.md`.
