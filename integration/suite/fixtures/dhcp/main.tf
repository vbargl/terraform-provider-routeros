resource "routeros_ip_pool" "test" {
  name   = "suite-dhcp"
  ranges = "10.94.0.100-10.94.0.200"
}

# Disabled, so it never answers on the lab network.
resource "routeros_dhcp_server" "test" {
  name         = "suite-dhcp"
  interface    = "ether1"
  address_pool = routeros_ip_pool.test.name
  lease_time   = ["30m", "1h", "2h"][local.step]
  disabled     = "yes"
}

resource "routeros_dhcp_network" "test" {
  address    = "10.94.0.0/24"
  gateway    = "10.94.0.1"
  dns_server = ["10.94.0.1", "10.94.0.1,10.94.0.2", "10.94.0.3"][local.step]
  domain     = "suite.test"
}

resource "routeros_dhcp_lease" "test" {
  address     = ["10.94.0.50", "10.94.0.51", "10.94.0.52"][local.step]
  mac_address = "02:00:00:00:00:51"
  server      = routeros_dhcp_server.test.name
  comment     = "suite"
}
