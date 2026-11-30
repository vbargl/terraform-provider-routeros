resource "routeros_wireguard_interface" "test" {
  name        = "wg-suite"
  listen_port = "51820"
  mtu         = ["1420", "1420", "1380"][local.step]
  disabled    = "yes"
  comment     = ["created", "updated", "outside"][local.step]
}

resource "routeros_wireguard_peer" "test" {
  interface            = routeros_wireguard_interface.test.name
  public_key           = "qWHeeARdArpu7TD5XwN5MyiQQUXYMwuR7hxdBLoC8Wk="
  allowed_address      = ["10.98.0.2/32", "10.98.0.2/32,10.98.1.0/24", "10.98.0.3/32"][local.step]
  endpoint_address     = "192.0.2.10"
  endpoint_port        = "51820"
  persistent_keepalive = ["25s", "30s", "40s"][local.step]
  disabled             = "yes"
  comment              = ["created", "updated", "outside"][local.step]
}

# Opens the key through the dedicated account. Its value must never reach state.
ephemeral "routeros_wireguard_private_key" "test" {
  provider     = routeros.key
  interface_id = routeros_wireguard_interface.test.id
}
