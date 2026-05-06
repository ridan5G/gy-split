# OCI Vault entries for the customer webhook URL and HMAC secret.
#
# Both are referenced by OCID in deployment automation; the resolved values
# are injected into the Container Instance environment at start-up so the
# proxy never has to talk to Vault directly.

resource "oci_vault_secret" "webhook_url" {
  compartment_id = var.compartment_ocid
  vault_id       = var.vault_ocid
  key_id         = var.vault_key_ocid
  secret_name    = "gy-split-webhook-url"
  description    = "Customer webhook URL — read by Gy-tee at deploy time."

  secret_content {
    content_type = "BASE64"
    content      = base64encode(var.webhook_url_value)
  }
}

resource "oci_vault_secret" "webhook_hmac" {
  count = var.webhook_hmac_secret_value == "" ? 0 : 1

  compartment_id = var.compartment_ocid
  vault_id       = var.vault_ocid
  key_id         = var.vault_key_ocid
  secret_name    = "gy-split-webhook-hmac"
  description    = "HMAC-SHA256 secret for X-Gy-Signature."

  secret_content {
    content_type = "BASE64"
    content      = base64encode(var.webhook_hmac_secret_value)
  }
}

output "webhook_url_secret_ocid" {
  value = oci_vault_secret.webhook_url.id
}

output "webhook_hmac_secret_ocid" {
  value = length(oci_vault_secret.webhook_hmac) > 0 ? oci_vault_secret.webhook_hmac[0].id : ""
}
