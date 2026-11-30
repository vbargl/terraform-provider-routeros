resource "routeros_wireguard_interface" "vpn" {
  name        = "wg-suite-rules"
  listen_port = "51822"
  mtu         = "1420"
}

resource "routeros_nat_rule" "dst" {
  chain        = "dstnat"
  action       = "dst-nat"
  in_interface = routeros_wireguard_interface.vpn.name
  src_address  = "172.23.0.0/16"
  dst_address  = "172.23.0.2/32"
  protocol     = "tcp"
  dst_port     = ["443", "443,8443", "80"][local.step]
  to_addresses = "172.27.27.9"
  disabled     = "no"
  comment      = "suite:dst"
}

resource "routeros_nat_rule" "src" {
  chain         = "srcnat"
  action        = "src-nat"
  out_interface = routeros_wireguard_interface.vpn.name
  src_address   = "172.23.0.0/16"
  dst_address   = "172.27.27.9/32"
  protocol      = "tcp"
  dst_port      = "443"
  to_addresses  = "172.27.27.2"
  to_ports      = ["", "443", "8443"][local.step]
  disabled      = "no"
  comment       = "suite:src"
}

resource "routeros_firewall_rule" "deny" {
  chain       = "forward"
  action      = "drop"
  src_address = "172.23.0.0/16"
  dst_address = "0.0.0.0/0"
  disabled    = "yes"
  comment     = "suite:deny"
}

resource "routeros_firewall_rule" "https" {
  chain                = "forward"
  action               = "accept"
  in_interface         = routeros_wireguard_interface.vpn.name
  src_address          = "172.23.0.0/16"
  dst_address          = "172.27.27.9/32"
  protocol             = "tcp"
  dst_port             = "443"
  connection_nat_state = ["dstnat", "dstnat", "!dstnat"][local.step]
  connection_state     = ["new", "new,established", "invalid"][local.step]
  place_before         = routeros_firewall_rule.deny.id
  disabled             = "no"
  comment              = "suite:https"
}
