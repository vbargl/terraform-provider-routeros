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

data "routeros_ip_dns_static_record" "parent" {
  id          = routeros_ip_dns_static.parent.id
  can_refresh = true
}

data "routeros_ip_dns_static_record" "outer_parent" {
  name        = routeros_ip_dns_static.outer_parent.name
  can_refresh = true
}

data "routeros_ip_dns_static_record" "disabled_parent" {
  id          = routeros_ip_dns_static.disabled_parent.id
  can_refresh = true
}

data "routeros_ip_dns_static_record" "observe_only" {
  id = routeros_ip_dns_static.parent.id
}

resource "routeros_ip_dns_static" "child" {
  lifecycle {
    precondition {
      condition     = data.routeros_ip_dns_static_record.observe_only.can_refresh == false && length(data.routeros_ip_dns_static_record.observe_only.refresh_parent_ids) == 0
      error_message = "An observed parent must not grant refresh permission by default."
    }
  }
  refresh_parent_ids = local.step == 0 ? null : setunion(
    data.routeros_ip_dns_static_record.parent.refresh_parent_ids,
    data.routeros_ip_dns_static_record.outer_parent.refresh_parent_ids,
    data.routeros_ip_dns_static_record.disabled_parent.refresh_parent_ids,
  )
  name         = ""
  address      = "192.0.2.2"
  regexp       = "^child[.]ordering[.]test$"
  place_before = local.step == 0 ? null : data.routeros_ip_dns_static_record.parent.id
}
