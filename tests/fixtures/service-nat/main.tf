variable "address" {
  type = string
}

resource "routeros_service_nat_rule" "preserve_source" {
  chain        = "srcnat"
  action       = "accept"
  in_interface = "ether1"
  dst_address  = "192.168.1.20/32"
  protocol     = "tcp"
  dst_port     = "25"
  place_before = "*C"
}

resource "routeros_service_nat_rule" "smtp" {
  chain        = "dstnat"
  action       = "dst-nat"
  in_interface = "ether1"
  dst_address  = "192.0.2.10/32"
  protocol     = "tcp"
  dst_port     = "25"
  to_addresses = "192.168.1.20"
  to_ports     = "25"
  depends_on   = [routeros_service_nat_rule.preserve_source]
}
