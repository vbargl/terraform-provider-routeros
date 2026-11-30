resource "routeros_wireguard_interface" "link" {
  name        = "wg-suite-ip"
  listen_port = "51821"
  mtu         = "1420"
}

resource "routeros_ip_address" "test" {
  address   = "10.97.0.1/24"
  interface = routeros_wireguard_interface.link.name
  comment   = ["created", "updated", "outside"][local.step]
}

resource "routeros_ip_route" "test" {
  dst_address = "10.96.0.0/24"
  gateway     = routeros_wireguard_interface.link.name
  distance    = ["1", "2", "3"][local.step]
  comment     = ["created", "updated", "outside"][local.step]
}

resource "routeros_ip_pool" "test" {
  name    = "suite-pool"
  ranges  = ["10.95.0.10-10.95.0.20", "10.95.0.10-10.95.0.30", "10.95.0.10-10.95.0.40"][local.step]
  comment = ["created", "updated", "outside"][local.step]
}
