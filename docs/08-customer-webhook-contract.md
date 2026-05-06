# Plan 8 — Customer Webhook Contract

## Purpose

Define the contract between **Gy-split** (the producer of mirror events) and the **customer's webhook receiver** (the consumer). This is the document the customer's integration team reads first.

Two design constants drive everything below:
- The mirror is **fire-and-forget**. There are no retries, no replay, no durable buffer.
- The mirror is **read-only monitoring**. The customer has no influence on billing — their response body is never used.

If those two facts are not acceptable to the customer, the contract needs a different design (durable bus, retries, etc.) — out of scope for v1.

## Endpoint

The customer provides a single HTTPS URL. Gy-split POSTs each mirrored CCR-update to that URL.

- **Method**: `POST`
- **Scheme**: `https://` only. Plain HTTP is rejected at config time.
- **TLS**: customer's certificate must be valid and trusted by the OS root store the proxy ships with. Self-signed or private-CA certs require coordination (a custom CA bundle baked into the proxy image).
- **DNS**: must resolve from the proxy's VCN (public DNS is fine via the NAT Gateway; private DNS via FastConnect / VPN).
- **Path / query**: anything the customer wants. The proxy treats the URL as opaque.

## Request shape

### Body

The body is the **same JSON the upstream sent to the proxy**, byte-identical. Example shape (real fields visible in production):

```json
{
  "ccr-update": {
    "version": "1.0",
    "id": "7392",
    "imsi": "901800011737446",
    "sgsn": "199.255.4.221",
    "charging-id": "297779564",
    "used": 4441,
    "requested": 5375,
    "duration": 29149,
    "msisdn": "999012005337446",
    "mcc-mnc": "311480",
    "ebi": null,
    "apn": "flolive.net",
    "imei": null,
    "request-type": "continue",
    "request-number": 1733,
    "rating-group": 0,
    "session-id": "pgw03.epc.mnc080.mcc901.3gppnetwork.org1705565178;165204770",
    "ts": "2024-01-18T16:13:09.672Z"
  }
}
```

Fields are documented by whoever owns the upstream wire format (the PCEF / sender team); Gy-split does not transform, validate, or schema-check them. **The customer must tolerate**:
- `null` values on optional fields (`ebi`, `imei`, etc.).
- New fields added without notice (forward-compatibility).
- Field order varying.
- UTF-8 in any string field.
- Body size up to a configured maximum (default ≤ 64 KB; check with operator).

### Headers Gy-split sends

| Header | Value | Notes |
|---|---|---|
| `Content-Type` | `application/json` | Always. |
| `User-Agent` | `Gy-split/<version>` | Useful for the customer's logs. |
| `X-Gy-Event-Id` | The `id` field from the payload, parsed best-effort. | Use for dedup. Empty string if the proxy could not parse the body. |
| `X-Gy-Mirror-Ts` | ISO-8601 UTC timestamp of when the proxy received the upstream POST. | Distinct from `ts` inside the body (which is set by the upstream). |
| `X-Gy-Signature` | `sha256=<hex>` HMAC of the body (see below). | Sent only when HMAC is configured (recommended). |
| `X-Gy-Version` | Contract version, e.g. `1`. | Bump on breaking changes. |

The proxy never sets `Authorization` or cookies.

### HMAC verification (when enabled)

- Algorithm: HMAC-SHA-256.
- Input: the **raw request body bytes**, exactly as transmitted (no normalization, no re-serialization).
- Header: `X-Gy-Signature: sha256=<lowercase-hex>`.
- Secret: shared out-of-band (Gy-split stores it in OCI Vault; customer stores it in their secret manager). Rotated on a schedule agreed between operator and customer.

Pseudo-code for the customer's verifier (any language):

```
expected = "sha256=" + lowercase_hex(hmac_sha256(secret, request.body_bytes))
if not constant_time_equal(expected, request.headers["X-Gy-Signature"]):
    reject(401)
```

**Critical**: verify against the raw bytes, not a parsed-then-re-serialized JSON object — JSON normalization will silently break the signature.

## Response shape (what Gy-split expects)

| Status code | Gy-split behavior | Customer guidance |
|---|---|---|
| `2xx` (any) | Counted as success. Body ignored. | Return as fast as possible — ideally accept-and-process-async. |
| `3xx` | Counted as failure. **Not followed.** | Don't redirect; configure the canonical URL. |
| `4xx` | Counted as failure (`gy_mirror_send_total{status=~"4.."}`). **No retry. No backoff. No effect on subsequent events.** | A 401 here is *informational only* — events keep flowing. Use it during testing; in production it just generates noise. |
| `5xx` | Counted as failure. **No retry.** | Means events for that timeslice are lost. Not recoverable. |
| no response within 2 s | Counted as `timeout`. **Connection cut.** | Keep handler latency well below 2 s. |

**Gy-split does not interpret response bodies.** Returning `{"error":"..."}` does nothing more than a bare 4xx. Returning `{"please_pause":true}` does nothing — there is no rate-limiting protocol.

## Delivery semantics

- **At-most-once.** Possible duplicates only if a network blip causes the proxy to think the request failed when the customer actually received it (rare, but possible).
- **No ordering guarantees.** Two events for the same `session-id` may arrive out of order. Use the body's `ts` field for ordering, not arrival time.
- **No completeness guarantee.** Drops happen under back-pressure or when the customer is unhealthy. The proxy emits drop counters but does not notify the customer per-event.
- **No replay.** If the customer needs an event we already dropped, it is gone. There is no "resend" API.
- **Best-effort latency.** Typical proxy → customer latency: tens of milliseconds in-region, hundreds of milliseconds across the public internet. No SLA on this.

## Backpressure expectations

- Customer's webhook should accept and ack within **< 500 ms p99**. Above that, Gy-split's own queue starts filling and drops follow.
- If the customer must do heavy processing per event, they should **accept-and-enqueue-internally**, not process synchronously inside the HTTP handler.
- If the customer can't keep up at the agreed rate, that's a contract issue — operator and customer renegotiate or the customer scales their receiver.

## Handling problems

If the customer sees:
- **No events for an extended period**: check their own webhook is reachable from the operator's egress, then escalate to the operator. Operator looks at `gy_mirror_dropped_total` and `gy_mirror_send_total{status}` on Dashboard B.
- **HMAC verification failures**: check secret-rotation calendar; secrets may have rotated. Operator confirms via Vault.
- **A spike in `4xx`/`5xx` from their side**: customer's own logs first; operator can't diagnose customer-side issues.

The customer does **not** have direct access to operator dashboards. Communication channel (email distro / shared chat) agreed during onboarding (see `10-customer-onboarding.md`).

## Versioning of this contract

- The contract has a version (`X-Gy-Version` header).
- **Backwards-compatible** changes (new optional fields in the body, new optional response codes interpreted the same) bump no version.
- **Breaking** changes (header rename, signature algorithm change, payload structure change) bump the version. The new version runs in parallel with the old for an agreed migration window; the customer is notified at least N weeks ahead.

## Out of scope

- Per-customer payload transformations (filtering, redaction, schema mapping). v1 is identity-passthrough.
- A request/response API for the customer to query historical events. None exists; this is push-only.
- Rate-limiting protocol from customer back to Gy-split. None exists; back-pressure is handled by operator-side drops, not customer signals.

## Cross-references

- The proxy that produces these events: `01-gy-split.md`.
- What "no SLA on mirror" means in concrete numbers: `09-slo.md`.
- How a customer is brought online and offline: `10-customer-onboarding.md`.
