# Plan 5 — Makefile Target Specification

## Purpose

Specify every target the project's `Makefile` exposes, what it does, and what its safety properties are. The actual `Makefile` is delivered later at the repo root and must conform to this spec.

The Makefile is the single entry point for build, test, deploy, and undeploy. CI calls `make test`; the release pipeline calls `make deploy`; humans call `make undeploy`, `make logs`, and `make smoke`.

## Targets

| Target | What it does | Idempotent | Safety prompt |
|---|---|---|---|
| `make help` | Print every target with a one-line description. | yes | no |
| `make build` | Compile the proxy binary and build the container image. Tag with the git SHA (and `latest` on main). | yes | no |
| `make test` | Run the regression suite per `02-regression-tests.md`: unit + integration. | yes | no |
| `make lint` | `gofmt`, `golangci-lint run`, `terraform fmt -check`, dashboard JSON validation. | yes | no |
| `make push` | Push the image to OCIR using the logged-in `oci` CLI session. | yes | no |
| `make plan` | `terraform plan` for `deploy/oci/`. Prints what would change. | yes | no |
| `make deploy` | `terraform apply` (NLB, Container Instances, Vault entries) + roll the image to the new tag. | yes | no (apply itself prints a plan and asks once unless `-auto-approve` is set; we leave it interactive by default) |
| `make undeploy` | `terraform destroy` for the Gy-split-only stack. **Preserves shared resources.** See `06-uninstall.md`. | yes | **YES — typed-confirmation prompt** |
| `make logs` | Tail OCI Logging for both proxy instances (uses `oci` CLI). | n/a | no |
| `make smoke` | Post one synthetic CCR through the live proxy NLB and assert the rater received it (via mock or staging endpoint) and the mirror webhook saw a copy. | yes | no |
| `make rollback` | Re-deploy the previous image tag (read from a known-good marker file). | yes | no |
| `make clean` | Remove local build artifacts (`bin/`, `dist/`, image cache). Local only. | yes | no |

## Variables (top of Makefile)

```make
REGION                  ?= eu-frankfurt-1
COMPARTMENT_OCID        ?=                          # required
IMAGE_TAG               ?= $(shell git rev-parse --short HEAD)
IMAGE_REPO              ?= $(REGION).ocir.io/<tenancy>/gy-split
WEBHOOK_URL_VAULT_OCID  ?=                          # required for deploy
HMAC_SECRET_VAULT_OCID  ?=                          # required for deploy
UPSTREAM_TARGET_URL     ?=                          # required for deploy
LISTENER_DNS            ?=                          # required for deploy (the NLB FQDN exposed to PCEF)
```

- All `?=` so they can be overridden by env or `make VAR=value`.
- Required-for-deploy variables are validated by a phony `_check-deploy-vars` target that `make deploy` and `make plan` depend on. Missing values exit with a clear error.

## Idempotency

`make deploy` must be safe to run repeatedly. The Terraform stack reconciles to desired state; running it twice with the same `IMAGE_TAG` is a no-op. Running it with a new tag rolls the image without recreating the NLB or Container Instances (image-only update).

## Safety: typed confirmation on `make undeploy`

`make undeploy` MUST require an out-of-band confirmation:

```make
.PHONY: undeploy
undeploy: _check-deploy-vars
	@echo "This will destroy the Gy-split stack in $(REGION) / $(COMPARTMENT_OCID)."
	@echo "It will NOT touch the Existing CMP Rater, the shared VCN, or Vault parents."
	@read -p "Type 'destroy' to continue: " ans && [ "$$ans" = "destroy" ] || (echo "Aborted." && exit 1)
	cd deploy/oci && terraform destroy
```

No `--force`, no shortcut. The user must type the word `destroy`. CI must never call `make undeploy`.

## CI integration

- **Every PR**: CI runs `make lint` then `make test`. PR cannot merge if either fails.
- **Tag release**: pipeline runs `make build`, `make push`, then `make deploy` against staging, then runs `make smoke`. Production promotion is gated on the cutover guard from `02-regression-tests.md`.
- **Nightly**: pipeline runs the full regression including load and chaos tests (#2, #6, #9 from regression doc).

## Storage

- `Makefile` lives at the repo root.
- All targets declared `.PHONY` (none of them produce a file matching the target name).
- Tab-indented (real tabs, not spaces) — Make's hard requirement.
- Help text is parsed from `## ` comments next to each target so `make help` stays in sync automatically.

## Out of scope

- Multi-region deploy (one region per stack for v1).
- Kubernetes / OKE deploy (Container Instances are the chosen runtime).
- Auto-merging tags or auto-promoting to prod — explicitly manual gates per `02-regression-tests.md` cutover guard.
