resource "routeros_ip_dns" "settings" {
  allow_remote_requests = "yes"
}

resource "routeros_ip_dns_static" "sentinel" {
  name       = "sentinel.ordering.test"
  address    = "192.0.2.4"
  depends_on = [routeros_ip_dns_static.parent]
}

resource "routeros_ip_dns_static" "parent" {
  name            = "ordering.test"
  address         = "192.0.2.1"
  match_subdomain = "yes"
}

resource "routeros_ip_dns_static" "child" {
  name         = ""
  address      = "192.0.2.2"
  regexp       = "^child[.]ordering[.]test$"
  place_before = local.step == 1 ? routeros_ip_dns_static.parent.id : (local.step == 2 ? routeros_ip_dns_static.sentinel.id : null)
}
