# Plan 6 — Uninstall / Decommission Procedure

## Purpose

Document what `make undeploy` removes, what it intentionally leaves behind, the manual fallback if Make/Terraform won't run, and how to verify clean state. **The Existing CMP Rater must be untouched at every step.**

## Pre-uninstall checklist

Do not start until every line is checked.

- [ ] The upstream sender's URL has been **flipped back** to the Existing CMP Rater's direct URL (whatever the listener URL was replacing). The Gy-split NLB is no longer receiving production CCRs.
- [ ] DNS / load-balancer / sender config change has propagated. Confirm by watching the proxy's `gy_forward_requests_total` metric drop to zero for at least 5 min.
- [ ] The customer has been notified that the mirror feed is ending (or has already ended), with a written confirmation logged.
- [ ] Final 24 h of dashboards captured as PDF and stored in the operations record (Dashboard A and B from `03-grafana-dashboards.md`).
- [ ] Postmortem ticket open if the uninstall is being done in response to an incident.
- [ ] Approver: change-management ticket signed off by the responsible team.

## What `make undeploy` removes

Owned by Gy-split, safe to destroy:

- 2 OCI Container Instances (the proxy replicas).
- The internal NLB and its health-check definitions.
- The Vault **secrets** owned by Gy-split (`webhook-url`, `webhook-hmac-secret`). Soft-delete by default; hard delete (purge) is a separate explicit step.
- The Prometheus alert rules file `gy-split.yml` and its `rule_files` reference.
- The Grafana dashboards tagged `gy-split` (forward + mirror).
- OCI Monitoring custom-metric definitions specific to Gy-split (these auto-expire when no metrics arrive, but they're explicitly deleted to be clean).
- OCIR image **tags** older than 30 days (configurable). The repository itself is preserved.

## What `make undeploy` does NOT remove

Out-of-scope or shared with other systems:

- The **Existing CMP Rater**. Out of scope, untouched throughout the project's lifetime.
- The shared VCN / subnets. Owned by the platform team.
- The Vault **parent / KMS keys**. Only the secrets nested under them are removed.
- The OCIR repository itself. Deleting it would prevent rolling back to a prior image.
- Logs and metrics history. Retained per OCI defaults for forensics; do not delete.
- The IAM policies that granted Gy-split access. Reused if a future deploy is needed; cleanup is a separate manual task.

## Step-by-step manual procedure

In case Make / Terraform will not run, here is the same destroy in `oci` CLI form. Run in this order.

1. Confirm zero traffic at the NLB:
   ```
   oci nlb network-load-balancer get --network-load-balancer-id <NLB_OCID> \
     --query 'data."backend-sets".gy_split_pool."backends"[*].health'
   ```
   All backends should show traffic flatlined in their last 5 min of metrics.

2. Drain the NLB by setting both backends offline, wait 30 s for in-flight to settle:
   ```
   oci nlb backend update --is-drain true ...
   ```

3. Stop and delete each Container Instance:
   ```
   oci compute container-instance terminate --container-instance-id <CI_A_OCID>
   oci compute container-instance terminate --container-instance-id <CI_B_OCID>
   ```

4. Delete the NLB:
   ```
   oci nlb network-load-balancer delete --network-load-balancer-id <NLB_OCID>
   ```

5. Soft-delete the Vault secrets (30-day recovery window):
   ```
   oci vault secret schedule-secret-deletion --secret-id <WEBHOOK_URL_SECRET_OCID>
   oci vault secret schedule-secret-deletion --secret-id <HMAC_SECRET_OCID>
   ```

6. Remove Prometheus alert rules: edit your Prometheus config to drop the `gy-split.yml` entry from `rule_files`, then `kill -HUP` the Prometheus process.

7. Delete the Grafana dashboards via the Grafana API (or UI):
   ```
   curl -X DELETE -H "Authorization: Bearer <token>" \
     https://<grafana>/api/dashboards/uid/gy-split-forward
   curl -X DELETE -H "Authorization: Bearer <token>" \
     https://<grafana>/api/dashboards/uid/gy-split-mirror
   ```

8. Optionally clean up old OCIR tags (skip if you want full image history):
   ```
   oci artifacts container image delete --image-id <IMAGE_OCID>
   ```

9. Update DNS / sender config records to reflect that the listener FQDN no longer exists. (Or leave the DNS record pointing at nothing if you might reinstall later.)

## Verification after uninstall

- `oci compute container-instance list --compartment-id <id> --display-name 'gy-split-*'` → empty.
- `oci nlb network-load-balancer list --compartment-id <id> --display-name 'gy-split-*'` → empty.
- Existing CMP Rater traffic is reaching it directly. Confirm via its own metrics: latency and rate look the same as before Gy-split was introduced.
- Customer's webhook receives **0 events for ≥ 5 min**. Confirm with the customer or via the mock receiver if testing.
- The Existing CMP Rater team confirms no anomaly in their billing pipeline since the cutover-back.

## Rollback (if uninstall was a mistake)

Within 30 days (the Vault soft-delete window):

1. `oci vault secret cancel-secret-deletion --secret-id ...` for both secrets.
2. `make deploy IMAGE_TAG=<previous-tag-from-OCIR>` to recreate the stack.
3. Flip the upstream sender's URL back to the listener.
4. Run `make smoke`.

Past 30 days the secrets are gone and must be regenerated and re-shared with the customer out of band.

## Out of scope

- Decommissioning the customer-side webhook receiver. That's the customer's task and timeline.
- Tearing down shared platform resources (VCN, KMS, OCIR repo, IAM). Those need a separate compartment-level cleanup ticket.
- Data deletion from logs / metrics. OCI's retention defaults apply; forensics may require keeping these.
