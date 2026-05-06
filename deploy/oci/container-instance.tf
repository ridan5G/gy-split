# Two OCI Container Instances running the Gy-tee proxy, in different Fault
# Domains for redundancy. Sized per docs/01-gy-split.md "Sizing": 0.5 vCPU /
# 512 MB each is generous for 100 ev/sec.

resource "oci_container_instances_container_instance" "gy_tee" {
  count = 2

  compartment_id      = var.compartment_ocid
  display_name        = "gy-tee-${count.index + 1}"
  availability_domain = var.availability_domain
  fault_domain        = var.fault_domains[count.index]
  shape               = "CI.Standard.E4.Flex"

  shape_config {
    ocpus         = 0.5
    memory_in_gbs = 0.5
  }

  vnics {
    subnet_id             = var.proxy_subnet_ocid
    is_public_ip_assigned = false
    display_name          = "gy-tee-${count.index + 1}-vnic"
  }

  containers {
    display_name = "gy-tee"
    image_url    = var.image_uri

    environment_variables = {
      LISTEN_ADDR            = ":8080"
      UPSTREAM_TARGET_URL    = var.upstream_target_url
      FORWARD_TIMEOUT_MS     = "5000"
      OUTPUT_ADAPTER         = "http_webhook"
      WEBHOOK_URL            = var.webhook_url_value
      WEBHOOK_HMAC_SECRET    = var.webhook_hmac_secret_value
      MIRROR_QUEUE_CAP       = "50000"
      MIRROR_WORKERS         = "16"
      MIRROR_SEND_TIMEOUT_MS = "2000"
    }
  }

  state = "ACTIVE"
}

output "container_instance_ocids" {
  value = [for ci in oci_container_instances_container_instance.gy_tee : ci.id]
}

output "container_instance_private_ips" {
  value = [for ci in oci_container_instances_container_instance.gy_tee : ci.vnics[0].private_ip]
}
