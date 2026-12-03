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
  name               = ""
  address            = "192.0.2.2"
  ttl                = local.step == 0 ? "5m" : "10m"
  regexp             = "^child[.]ordering[.]test$"
  refresh_parent_ids = [routeros_ip_dns_static.parent.id, routeros_ip_dns_static.outer_parent.id, routeros_ip_dns_static.disabled_parent.id]
  place_before       = routeros_ip_dns_static.parent.id
}
