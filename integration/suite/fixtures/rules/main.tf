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

# Marks connections that the dst-nat rule translates, for the src-nat rule.
resource "routeros_ip_firewall_mangle" "ingress" {
  chain               = "prerouting"
  action              = "mark-connection"
  in_interface        = routeros_wireguard_interface.vpn.name
  dst_address         = "172.23.0.2/32"
  protocol            = "tcp"
  dst_port            = "443"
  connection_state    = "new"
  new_connection_mark = "suite-ingress"
  passthrough         = "yes"
  disabled            = "no"
  comment             = ["created", "updated", "outside"][local.step]
}

resource "routeros_nat_rule" "src" {
  chain           = "srcnat"
  action          = "src-nat"
  out_interface   = routeros_wireguard_interface.vpn.name
  src_address     = "172.23.0.0/16"
  dst_address     = "172.27.27.9/32"
  protocol        = "tcp"
  dst_port        = "443"
  to_addresses    = "172.27.27.2"
  to_ports        = ["", "443", "8443"][local.step]
  connection_mark = routeros_ip_firewall_mangle.ingress.new_connection_mark
  disabled        = "no"
  comment         = "suite:src"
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

# A public service forward that needs no VPN interface.
resource "routeros_service_nat_rule" "smtp" {
  chain        = "dstnat"
  action       = "dst-nat"
  in_interface = "ether1"
  dst_address  = "192.0.2.10/32"
  protocol     = ["tcp", "tcp", "udp"][local.step]
  dst_port     = "25"
  to_addresses = "172.27.27.20"
  to_ports     = ["", "2525", "25"][local.step]
  place_before = routeros_nat_rule.dst.id
  disabled     = "no"
  comment      = "suite:smtp"
}
