resource "routeros_ip_dns_static" "a" {
  name    = "kanzo.suite.test"
  type    = "A"
  address = "172.23.0.2"
  ttl     = ["5m", "1h", "10m"][local.step]
  comment = "suite:dns"
}

resource "routeros_ip_dns_static" "cname" {
  name    = "alias.suite.test"
  type    = "CNAME"
  cname   = routeros_ip_dns_static.a.name
  comment = ["created", "updated", "outside"][local.step]
}

resource "routeros_ip_dns" "settings" {
  allow_remote_requests = "yes"
  servers               = "192.0.2.53"
  cache_max_ttl         = ["1d", "2d", "3d"][local.step]
}

resource "routeros_system_identity" "name" {
  name = ["suite", "suite-2", "outside"][local.step]
}

resource "routeros_ip_firewall_filter" "anchor" {
  chain   = "forward"
  action  = "drop"
  comment = ["anchor", "anchor-2", "outside"][local.step]
}

resource "routeros_ip_firewall_filter" "established" {
  chain                = "forward"
  action               = "accept"
  connection_state     = "established,related"
  connection_nat_state = ["!dstnat", "!dstnat", "dstnat"][local.step]
  place_before         = routeros_ip_firewall_filter.anchor.id
}
