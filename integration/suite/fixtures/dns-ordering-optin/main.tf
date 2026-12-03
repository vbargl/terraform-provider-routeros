# Domain allowlist permission is independent of which resources own parents.
provider "routeros" {
  alias                             = "dns_refresh"
  address                           = var.address
  ca_cert_file                      = var.ca_cert_file
  dns_static_refresh_parent_domains = ["ordering.test", "test"]
}

resource "routeros_ip_dns" "settings" {
  allow_remote_requests = "yes"
}

resource "routeros_ip_dns_static" "sentinel" {
  name       = "sentinel.ordering.test"
  address    = "192.0.2.4"
  depends_on = [routeros_ip_dns_static.disabled_parent]
}

resource "routeros_ip_dns_static" "parent" {
  name            = "ordering.test"
  address         = "192.0.2.1"
  match_subdomain = "yes"
}

resource "routeros_ip_dns_static" "outer_parent" {
  name            = "test"
  address         = "192.0.2.5"
  match_subdomain = "yes"
  depends_on      = [routeros_ip_dns_static.parent]
}

resource "routeros_ip_dns_static" "disabled_parent" {
  name            = "ordering.test"
  address         = "192.0.2.6"
  match_subdomain = "yes"
  disabled        = "yes"
  depends_on      = [routeros_ip_dns_static.outer_parent]
}

resource "routeros_ip_dns_static" "child" {
  provider     = routeros.dns_refresh
  name         = ""
  address      = "192.0.2.2"
  regexp       = "^child[.]ordering[.]test$"
  place_before = local.step == 0 ? null : routeros_ip_dns_static.parent.id
}
