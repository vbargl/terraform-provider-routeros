# Mirrors console's network/vpn-ingress scripts and the legacy VPN retirement.

resource "routeros_wireguard_interface" "console" {
  name        = "wg-suite-console"
  listen_port = "51840"
  mtu         = "1420"
}

# Operator rules that the scripts anchor to. They exist before console's rules.
# Disabled: an enabled input drop without a match would cut off API-SSL.
resource "routeros_ip_firewall_filter" "input_drop" {
  chain    = "input"
  action   = "drop"
  disabled = "yes"
  comment  = "suite:input-drop"
}

resource "routeros_ip_firewall_filter" "deny_unapproved" {
  chain    = "forward"
  action   = "drop"
  disabled = "yes"
  comment  = "suite:deny-unapproved"
}

# The scripts' `find where` anchors, from the lookup instead of SSH.
data "routeros_ip_firewall_filter" "all" {
  depends_on = [routeros_ip_firewall_filter.input_drop, routeros_ip_firewall_filter.deny_unapproved]
}

locals {
  anchor = { for name in ["suite:input-drop", "suite:deny-unapproved"] : name =>
    one([for rule in data.routeros_ip_firewall_filter.all.items : rule.id if lookup(rule, "comment", "") == name])
  }
  router = "172.23.0.2"
  target = "172.23.0.133"
}

resource "routeros_firewall_rule" "dns" {
  for_each     = toset(["udp", "tcp"])
  chain        = "input"
  action       = "accept"
  in_interface = routeros_wireguard_interface.console.name
  src_address  = "172.23.0.0/16"
  dst_address  = "${local.router}/32"
  protocol     = each.key
  dst_port     = "53"
  place_before = local.anchor["suite:input-drop"]
  disabled     = "no"
  comment      = "suite:kanzo-dns-${each.key}"
}

resource "routeros_nat_rule" "dst" {
  chain        = "dstnat"
  action       = "dst-nat"
  in_interface = routeros_wireguard_interface.console.name
  src_address  = "172.23.0.0/16"
  dst_address  = "${local.router}/32"
  protocol     = "tcp"
  dst_port     = "443"
  to_addresses = local.target
  disabled     = "no"
  comment      = "suite:kanzo-wg-dst"
}

resource "routeros_firewall_rule" "https" {
  chain        = "forward"
  action       = "accept"
  in_interface = routeros_wireguard_interface.console.name
  src_address  = "172.23.0.0/16"
  dst_address  = "${local.target}/32"
  protocol     = "tcp"
  dst_port     = "443"
  place_before = local.anchor["suite:deny-unapproved"]
  disabled     = "no"
  comment      = ["suite:kanzo-https", "suite:kanzo-https", "outside"][local.step]
}

# connection-nat-state=dstnat on the src-nat rule, as RouterOS 7.25 allows it:
# mark the translated connections and match the mark.
resource "routeros_ip_firewall_mangle" "kanzo" {
  chain               = "prerouting"
  action              = "mark-connection"
  in_interface        = routeros_wireguard_interface.console.name
  src_address         = "172.23.0.0/16"
  dst_address         = "${local.router}/32"
  protocol            = "tcp"
  dst_port            = "443"
  connection_state    = "new"
  new_connection_mark = "suite-kanzo"
  passthrough         = "yes"
  disabled            = "no"
}

resource "routeros_nat_rule" "src" {
  chain           = "srcnat"
  action          = "src-nat"
  out_interface   = routeros_wireguard_interface.console.name
  src_address     = "172.23.0.0/16"
  dst_address     = "${local.target}/32"
  protocol        = "tcp"
  dst_port        = "443"
  connection_mark = routeros_ip_firewall_mangle.kanzo.new_connection_mark
  to_addresses    = local.router
  disabled        = "no"
  comment         = "suite:kanzo-wg-src"
}

resource "routeros_ip_dns_static" "record" {
  for_each = toset(["kanzo", "secrets"])
  name     = "${each.key}.suite.test"
  type     = "A"
  address  = local.router
  ttl      = ["5m", "5m", "1h"][local.step]
  comment  = "suite:${each.key}-dns"
}

# Retirement: a fasttrack rule that excluded the legacy interface loses the
# exclusion. Destroying the legacy interface then retires the old tunnel.
resource "routeros_wireguard_interface" "legacy" {
  name        = "wg-suite-legacy"
  listen_port = "51841"
  mtu         = "1420"
  disabled    = "yes"
}

resource "routeros_ip_firewall_filter" "fasttrack" {
  chain            = "forward"
  action           = "fasttrack-connection"
  connection_state = "established,related"
  in_interface     = ["!${routeros_wireguard_interface.legacy.name}", "", "!${routeros_wireguard_interface.legacy.name}"][local.step]
  disabled         = "yes"
  comment          = "suite:fasttrack"
}
