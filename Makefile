# ══════════════════════════════════════════════════════════════════
# Gy-split — developer automation (two deployment paths)
# ══════════════════════════════════════════════════════════════════
#
#   make deploy        →  Kubernetes (dev) — Helm chart in ./charts/gy-split
#   make deploy-oci    →  OCI prod         — Terraform stack in ./deploy/oci
#
# Both paths deploy the same gy-tee proxy image and share the same billing-
# critical variable validation (UPSTREAM_TARGET_URL ≠ WEBHOOK_URL). The OCI
# path is the original design (docs/01-gy-split.md, docs/05-makefile.md,
# docs/07-installation-guide.md): 2 Container Instances in distinct Fault
# Domains behind an internal NLB, secrets in OCI Vault. The K8s path is the
# dev/CI equivalent: Deployment (2 replicas, podAntiAffinity) + Service +
# K8s Secrets.
#
# Three variables are billing-critical and validated before every deploy
# (both paths):
#   UPSTREAM_TARGET_URL  →  Existing CMP Rater (forward/billing path)
#   WEBHOOK_URL          →  Customer monitoring endpoint (mirror, fire-and-forget)
#   WEBHOOK_HMAC_SECRET  →  HMAC signing secret (optional)
# Confusing UPSTREAM_TARGET_URL with WEBHOOK_URL breaks billing.
# See docs/07-installation-guide.md → "The four URLs" before changing.

CLUSTER     := gy-split-dev
NAMESPACE   := gy-split
CHART_DIR   := ./charts/gy-split
RELEASE     := gy-split
# REGISTRY: Docker Desktop = gy-split (local images, pullPolicy: Never)
#           k3d            = k3d-gy-split-registry.localhost:5111
#           Remote (OCIR)  = <region>.ocir.io/<tenancy>/gy-split
REGISTRY    ?= gy-split
TAG         ?= $(shell git rev-parse --short HEAD 2>/dev/null || echo dev)

# Required-for-deploy variables — validated by _check-deploy-vars
UPSTREAM_TARGET_URL ?=
WEBHOOK_URL         ?=
WEBHOOK_HMAC_SECRET ?=

# Tunables (defaults from docs/01-gy-split.md "Configuration & secrets")
FORWARD_TIMEOUT_MS     ?= 5000
OUTPUT_ADAPTER         ?= http_webhook
MIRROR_QUEUE_CAP       ?= 50000
MIRROR_WORKERS         ?= 16
MIRROR_SEND_TIMEOUT_MS ?= 2000

# Service exposure — ClusterIP for in-cluster, LoadBalancer for prod NLB,
# NodePort for dev/WSL access. Override: make deploy SERVICE_TYPE=LoadBalancer
SERVICE_TYPE ?= ClusterIP
NODE_PORT    ?= 30080

# ── OCI deploy path ───────────────────────────────────────────
# Terraform working directory and the digest-pinned OCIR image URI.
# IMAGE_URI is required by `deploy-oci` (per deploy/oci/variables.tf).
# Other OCI vars (compartment_ocid, vault_ocid, subnet OCIDs, etc.) live in
# deploy/oci/terraform.tfvars — copy from terraform.tfvars.example.
OCI_TF_DIR := deploy/oci
IMAGE_URI  ?=

# Marker files used by `make rollback` and `make rollback-oci`
LAST_GOOD_TAG_FILE       := .last-good-tag
LAST_GOOD_IMAGE_URI_FILE := .last-good-image-uri

.PHONY: help \
        cluster-up cluster-down cluster-status \
        build push build-push \
        test lint \
        package-chart dep-update create-namespace \
        secrets webhook-secret hmac-secret \
        plan deploy deploy-dry-run rollback \
        plan-oci deploy-oci undeploy-oci rollback-oci \
        smoke \
        port-forward port-forward-metrics logs status \
        undeploy uninstall clean \
        _check-deploy-vars _check-oci-vars

help:                           ## Show this help
	@grep -E '^[a-zA-Z_-]+:.*##' Makefile | \
	  awk 'BEGIN {FS=":.*## "}; {printf "  %-28s %s\n", $$1, $$2}'

# ── Cluster lifecycle (k3d for local dev) ─────────────────────
cluster-up:                     ## Create local k3d cluster (dev only)
	k3d cluster create $(CLUSTER) --servers 1 --agents 2

cluster-down:                   ## Destroy k3d cluster
	k3d cluster delete $(CLUSTER)

cluster-status:                 ## Show cluster nodes and pods
	kubectl get nodes && kubectl get pods -A

# ── Image build / push ────────────────────────────────────────
build:                          ## Build the Gy-tee proxy image (REGISTRY=gy-split TAG=<git-sha>)
	docker build -t $(REGISTRY)/gy-tee:$(TAG) ./container/

push:                           ## Push image to the registry (k3d / OCIR only)
	docker push $(REGISTRY)/gy-tee:$(TAG)

build-push: build push          ## Build and push in one step

# ── Tests / lint (per docs/02-regression-tests.md) ────────────
test:                           ## Run unit + integration tests
	cd container && go test ./...

lint:                           ## gofmt + go vet
	cd container && gofmt -l . && go vet ./...

# ── Helm chart ────────────────────────────────────────────────
package-chart:                  ## Package the gy-split chart
	helm package $(CHART_DIR) -d $(CHART_DIR)/

dep-update:                     ## Resolve chart dependencies (if any)
	helm dependency update $(CHART_DIR)

# ── Namespace + secrets ───────────────────────────────────────
create-namespace:               ## Ensure the gy-split namespace exists before secrets are applied
	kubectl create namespace $(NAMESPACE) --dry-run=client -o yaml | kubectl apply -f -

webhook-secret:                 ## Create/update gy-split-webhook secret from WEBHOOK_URL
	@test -n "$(WEBHOOK_URL)" || (echo "ERROR: WEBHOOK_URL is required" && exit 1)
	kubectl create secret generic gy-split-webhook \
	  --from-literal=url="$(WEBHOOK_URL)" \
	  -n $(NAMESPACE) --dry-run=client -o yaml | kubectl apply -f -

hmac-secret:                    ## Create/update gy-split-hmac secret from WEBHOOK_HMAC_SECRET (optional)
	@if [ -n "$(WEBHOOK_HMAC_SECRET)" ]; then \
	  kubectl create secret generic gy-split-hmac \
	    --from-literal=secret="$(WEBHOOK_HMAC_SECRET)" \
	    -n $(NAMESPACE) --dry-run=client -o yaml | kubectl apply -f -; \
	else \
	  echo "WEBHOOK_HMAC_SECRET not set — skipping HMAC secret (HMAC signing disabled)"; \
	fi

secrets: webhook-secret hmac-secret  ## Create both Gy-split secrets

# ── Required-variable validation (run before every deploy) ────
# Catches the two highest-risk operator mistakes from docs/07-installation-guide.md
# "Common mistakes": (a) WEBHOOK_URL pointed at the rater, (b) UPSTREAM_TARGET_URL
# pointed at our own listener (forward loop).
_check-deploy-vars:
	@test -n "$(UPSTREAM_TARGET_URL)" || \
	  (echo "ERROR: UPSTREAM_TARGET_URL is required (Existing CMP Rater URL — billing-critical)" && exit 1)
	@test -n "$(WEBHOOK_URL)" || \
	  (echo "ERROR: WEBHOOK_URL is required (customer monitoring endpoint — fire-and-forget)" && exit 1)
	@if [ "$(UPSTREAM_TARGET_URL)" = "$(WEBHOOK_URL)" ]; then \
	  echo "ERROR: UPSTREAM_TARGET_URL must NOT equal WEBHOOK_URL"; \
	  echo "       See docs/07-installation-guide.md → 'The four URLs'"; \
	  exit 1; \
	fi

# ── Deploy: Kubernetes (dev) ──────────────────────────────────
plan: _check-deploy-vars        ## [k8s] Render Helm templates without applying (validates chart)
	helm upgrade --install $(RELEASE) $(CHART_DIR) \
	  --namespace $(NAMESPACE) --create-namespace \
	  --set "image.repository=$(REGISTRY)/gy-tee" \
	  --set "image.tag=$(TAG)" \
	  --set "env.UPSTREAM_TARGET_URL=$(UPSTREAM_TARGET_URL)" \
	  --set "env.FORWARD_TIMEOUT_MS=$(FORWARD_TIMEOUT_MS)" \
	  --set "env.OUTPUT_ADAPTER=$(OUTPUT_ADAPTER)" \
	  --set "env.MIRROR_QUEUE_CAP=$(MIRROR_QUEUE_CAP)" \
	  --set "env.MIRROR_WORKERS=$(MIRROR_WORKERS)" \
	  --set "env.MIRROR_SEND_TIMEOUT_MS=$(MIRROR_SEND_TIMEOUT_MS)" \
	  --set "service.type=$(SERVICE_TYPE)" \
	  --set "service.nodePort=$(NODE_PORT)" \
	  --dry-run --debug 2>&1 | head -300

deploy-dry-run: plan            ## [k8s] Alias for plan

deploy: _check-deploy-vars create-namespace secrets package-chart  ## [k8s] Deploy to dev K8s: create namespace + secrets, apply Helm chart, wait for rollout
	helm upgrade --install $(RELEASE) $(CHART_DIR) \
	  --namespace $(NAMESPACE) --create-namespace \
	  --set "image.repository=$(REGISTRY)/gy-tee" \
	  --set "image.tag=$(TAG)" \
	  --set "env.UPSTREAM_TARGET_URL=$(UPSTREAM_TARGET_URL)" \
	  --set "env.FORWARD_TIMEOUT_MS=$(FORWARD_TIMEOUT_MS)" \
	  --set "env.OUTPUT_ADAPTER=$(OUTPUT_ADAPTER)" \
	  --set "env.MIRROR_QUEUE_CAP=$(MIRROR_QUEUE_CAP)" \
	  --set "env.MIRROR_WORKERS=$(MIRROR_WORKERS)" \
	  --set "env.MIRROR_SEND_TIMEOUT_MS=$(MIRROR_SEND_TIMEOUT_MS)" \
	  --set "webhookSecretName=gy-split-webhook" \
	  --set "hmacSecretName=gy-split-hmac" \
	  --set "service.type=$(SERVICE_TYPE)" \
	  --set "service.nodePort=$(NODE_PORT)" \
	  --timeout 10m
	kubectl rollout status deployment/$(RELEASE) -n $(NAMESPACE) --timeout=120s
	@echo "$(TAG)" > $(LAST_GOOD_TAG_FILE)
	@echo "Deploy complete. Image tag $(TAG) recorded as last-good in $(LAST_GOOD_TAG_FILE)."

rollback:                       ## [k8s] Re-deploy the previous image tag (read from $(LAST_GOOD_TAG_FILE))
	@test -f $(LAST_GOOD_TAG_FILE) || \
	  (echo "ERROR: $(LAST_GOOD_TAG_FILE) not found — no known-good tag to roll back to" && exit 1)
	$(MAKE) deploy TAG=$$(cat $(LAST_GOOD_TAG_FILE))

# ── Deploy: OCI (prod) ────────────────────────────────────────
# Per docs/01-gy-split.md and docs/05-makefile.md: 2 Container Instances in
# distinct Fault Domains behind an internal NLB, secrets in OCI Vault.
# Terraform stack lives in $(OCI_TF_DIR). Static OCI inputs (compartment OCID,
# subnet OCIDs, vault OCID, region, AD, fault domains) are sourced from
# $(OCI_TF_DIR)/terraform.tfvars (copy from terraform.tfvars.example).
# Dynamic inputs (image URI, URLs, HMAC secret) are passed via -var so they
# can be validated and rotated without editing the tfvars file.

_check-oci-vars: _check-deploy-vars
	@test -n "$(IMAGE_URI)" || \
	  (echo "ERROR: IMAGE_URI is required (digest-pinned OCIR URI of gy-tee image)" && exit 1)
	@test -f $(OCI_TF_DIR)/terraform.tfvars || \
	  (echo "ERROR: $(OCI_TF_DIR)/terraform.tfvars not found — copy from terraform.tfvars.example" && exit 1)

plan-oci: _check-oci-vars       ## [oci] terraform plan for the OCI stack (NLB + 2 Container Instances + Vault entries)
	cd $(OCI_TF_DIR) && terraform init -input=false && \
	  terraform plan \
	    -var "image_uri=$(IMAGE_URI)" \
	    -var "upstream_target_url=$(UPSTREAM_TARGET_URL)" \
	    -var "webhook_url_value=$(WEBHOOK_URL)" \
	    -var "webhook_hmac_secret_value=$(WEBHOOK_HMAC_SECRET)"

deploy-oci: _check-oci-vars     ## [oci] terraform apply for the OCI stack — image-only roll if NLB+CIs already exist
	cd $(OCI_TF_DIR) && terraform init -input=false && \
	  terraform apply \
	    -var "image_uri=$(IMAGE_URI)" \
	    -var "upstream_target_url=$(UPSTREAM_TARGET_URL)" \
	    -var "webhook_url_value=$(WEBHOOK_URL)" \
	    -var "webhook_hmac_secret_value=$(WEBHOOK_HMAC_SECRET)"
	@echo "$(IMAGE_URI)" > $(LAST_GOOD_IMAGE_URI_FILE)
	@echo "OCI deploy complete. Image URI recorded as last-good in $(LAST_GOOD_IMAGE_URI_FILE)."

undeploy-oci: _check-oci-vars   ## [oci] terraform destroy for the OCI stack; requires typed 'destroy' confirmation
	@echo "This will destroy the Gy-split stack in OCI (NLB + 2 Container Instances + Vault entries)."
	@echo "It will NOT touch the Existing CMP Rater, the shared VCN, or Vault parents."
	@echo "Pre-flight check: make sure the upstream sender's URL has been flipped"
	@echo "back to the Existing CMP Rater BEFORE continuing — see docs/06-uninstall.md."
	@read -p "Type 'destroy' to continue: " ans && [ "$$ans" = "destroy" ] || (echo "Aborted." && exit 1)
	cd $(OCI_TF_DIR) && terraform destroy \
	    -var "image_uri=$(IMAGE_URI)" \
	    -var "upstream_target_url=$(UPSTREAM_TARGET_URL)" \
	    -var "webhook_url_value=$(WEBHOOK_URL)" \
	    -var "webhook_hmac_secret_value=$(WEBHOOK_HMAC_SECRET)"

rollback-oci:                   ## [oci] Re-apply the previous image URI (read from $(LAST_GOOD_IMAGE_URI_FILE))
	@test -f $(LAST_GOOD_IMAGE_URI_FILE) || \
	  (echo "ERROR: $(LAST_GOOD_IMAGE_URI_FILE) not found — no known-good image URI to roll back to" && exit 1)
	$(MAKE) deploy-oci IMAGE_URI=$$(cat $(LAST_GOOD_IMAGE_URI_FILE))

# ── Smoke test (per docs/05-makefile.md `make smoke` spec) ────
smoke:                          ## Post one synthetic CCR through the listener; assert mirror saw a copy
	bash scripts/smoke.sh $(NAMESPACE) $(RELEASE)

# ── Port-forward / logs / status ──────────────────────────────
port-forward:                   ## Forward proxy listener (8080) to localhost:8080
	kubectl port-forward -n $(NAMESPACE) svc/$(RELEASE) 8080:8080

port-forward-metrics:           ## Forward Prometheus metrics endpoint to localhost:9090
	kubectl port-forward -n $(NAMESPACE) svc/$(RELEASE) 9090:9090

logs:                           ## Tail logs from both proxy replicas
	kubectl logs -n $(NAMESPACE) -l app.kubernetes.io/name=gy-split \
	  --all-containers --prefix --follow

status:                         ## Show pods, services, endpoints, and rollout health
	@echo "═══ Pods ════════════════════════════════════════════"
	kubectl get pods -n $(NAMESPACE) -o wide
	@echo "═══ Services ════════════════════════════════════════"
	kubectl get svc -n $(NAMESPACE)
	@echo "═══ Endpoints ═══════════════════════════════════════"
	kubectl get endpoints -n $(NAMESPACE)
	@echo "═══ Rollout ═════════════════════════════════════════"
	@kubectl rollout status deployment/$(RELEASE) -n $(NAMESPACE) --timeout=10s || true
	@echo "═══ Summary ═════════════════════════════════════════"
	@kubectl get pods -n $(NAMESPACE) --no-headers 2>/dev/null | \
	  awk '{ split($$2, r, "/"); if (r[1] != r[2]) { bad++; print "  NOT READY: " $$1 " (" $$2 ")" } } \
	       END { if (bad == 0) print "  All pods ready" }'

# ── Teardown (per docs/06-uninstall.md) ───────────────────────
# `undeploy` requires the operator to type `destroy` — no --force flag.
# CI must NEVER call this target.
undeploy:                       ## Uninstall Helm release (preserves namespace + secrets); requires typed 'destroy' confirmation
	@echo "This will uninstall the Gy-split release in namespace $(NAMESPACE)."
	@echo "It will NOT touch the Existing CMP Rater or shared cluster resources."
	@echo "Pre-flight check: make sure the upstream sender's URL has been flipped"
	@echo "back to the Existing CMP Rater BEFORE continuing — see docs/06-uninstall.md."
	@read -p "Type 'destroy' to continue: " ans && [ "$$ans" = "destroy" ] || (echo "Aborted." && exit 1)
	helm uninstall $(RELEASE) -n $(NAMESPACE) || true

uninstall: undeploy             ## Uninstall release + delete the gy-split secrets and namespace
	kubectl delete secret gy-split-webhook gy-split-hmac -n $(NAMESPACE) --ignore-not-found
	kubectl delete namespace $(NAMESPACE) --ignore-not-found

clean: uninstall cluster-down   ## Full K8s teardown: release + namespace + k3d cluster + local marker files (does NOT touch OCI)
	rm -f $(LAST_GOOD_TAG_FILE) $(LAST_GOOD_IMAGE_URI_FILE)
