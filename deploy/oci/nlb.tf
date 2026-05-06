# Internal OCI Network Load Balancer fronting both Gy-tee replicas.
# Health checks /healthz on the proxy port; either replica alone can carry
# 100 ev/sec.

resource "oci_network_load_balancer_network_load_balancer" "gy_tee" {
  compartment_id = var.compartment_ocid
  display_name   = "gy-tee-nlb"
  subnet_id      = var.nlb_subnet_ocid
  is_private     = true
}

resource "oci_network_load_balancer_backend_set" "gy_tee" {
  network_load_balancer_id = oci_network_load_balancer_network_load_balancer.gy_tee.id
  name                     = "gy-tee-backends"
  policy                   = "FIVE_TUPLE"
  is_preserve_source       = false

  health_checker {
    protocol           = "HTTP"
    port               = 8080
    url_path           = "/healthz"
    return_code        = 200
    interval_in_millis = 10000
    timeout_in_millis  = 3000
    retries            = 3
  }
}

resource "oci_network_load_balancer_backend" "gy_tee" {
  count = length(oci_container_instances_container_instance.gy_tee)

  network_load_balancer_id = oci_network_load_balancer_network_load_balancer.gy_tee.id
  backend_set_name         = oci_network_load_balancer_backend_set.gy_tee.name
  ip_address               = oci_container_instances_container_instance.gy_tee[count.index].vnics[0].private_ip
  port                     = 8080
}

resource "oci_network_load_balancer_listener" "gy_tee" {
  network_load_balancer_id = oci_network_load_balancer_network_load_balancer.gy_tee.id
  name                     = "gy-tee-http"
  default_backend_set_name = oci_network_load_balancer_backend_set.gy_tee.name
  port                     = 80
  protocol                 = "TCP"
}

output "nlb_private_ip" {
  value = oci_network_load_balancer_network_load_balancer.gy_tee.ip_addresses[0].ip_address
}
