# Inputs shared by all Gy-split OCI resources. See docs/01-gy-split.md and
# docs/05-makefile.md for which of these the Makefile validates as required.

variable "compartment_ocid" {
  description = "Compartment that owns the Gy-split stack (proxy CIs, NLB, Vault entries)."
  type        = string
}

variable "region" {
  description = "OCI region, e.g. eu-frankfurt-1."
  type        = string
}

variable "availability_domain" {
  description = "AD in which both proxy Container Instances run."
  type        = string
}

variable "fault_domains" {
  description = "Distinct Fault Domains for the two proxy replicas."
  type        = list(string)
  default     = ["FAULT-DOMAIN-1", "FAULT-DOMAIN-2"]
}

variable "proxy_subnet_ocid" {
  description = "Private subnet for the Container Instance VNICs."
  type        = string
}

variable "nlb_subnet_ocid" {
  description = "Private subnet for the internal Network Load Balancer."
  type        = string
}

variable "image_uri" {
  description = "OCIR URI of the gy-tee image, pinned by digest."
  type        = string
}

variable "upstream_target_url" {
  description = "Existing CMP Rater endpoint the proxy forwards to."
  type        = string
}

variable "webhook_url_value" {
  description = "Customer webhook HTTPS URL. Stored in Vault and injected into the container env."
  type        = string
  sensitive   = true
}

variable "webhook_hmac_secret_value" {
  description = "HMAC-SHA256 secret for X-Gy-Signature. Empty disables signing."
  type        = string
  sensitive   = true
  default     = ""
}

variable "vault_ocid" {
  description = "OCID of the OCI Vault that holds the webhook URL and HMAC secret."
  type        = string
}

variable "vault_key_ocid" {
  description = "OCID of the master encryption key inside the Vault."
  type        = string
}
