data "routeros_device_mode" "current" {}

resource "routeros_interface_bridge" "containers" {
  name    = "suite-containers"
  comment = ["created", "updated", "outside"][local.step]
}

resource "routeros_ip_address" "bridge" {
  address   = "172.31.99.1/24"
  interface = routeros_interface_bridge.containers.name
}

resource "routeros_interface_veth" "app" {
  name    = "suite-veth"
  address = "172.31.99.2/24"
  gateway = "172.31.99.1"
  comment = ["created", "updated", "outside"][local.step]
}

resource "routeros_interface_bridge_port" "app" {
  bridge    = routeros_interface_bridge.containers.name
  interface = routeros_interface_veth.app.name
  edge      = ["auto", "yes", "no"][local.step]
}

resource "routeros_container_config" "this" {
  registry_url = "https://registry-1.docker.io"
  tmpdir       = ["suite-tmp", "suite-tmp", "outside-tmp"][local.step]
}

resource "routeros_container_env_list" "app" {
  name = "suite-env"
  env = {
    GREETING = "hello"
    ROUND    = ["1", "2", "3"][local.step]
  }
}

resource "routeros_container_mount_list" "app" {
  name = "suite-mounts"
  mount = {
    "/data" = { src = "/suite-data", mode = ["rw", "rw", "ro"][local.step] }
  }
}

resource "routeros_container" "app" {
  name          = "suite-app"
  remote_image  = "library/busybox:1.37"
  interface     = routeros_interface_veth.app.name
  root_dir      = "suite/app"
  cmd           = "sleep 86400"
  envlists      = [routeros_container_env_list.app.name]
  mountlists    = [routeros_container_mount_list.app.name]
  start_on_boot = ["no", "yes", "yes"][local.step]
  running       = ["yes", "yes", "no"][local.step]
  comment       = ["created", "updated", "outside"][local.step]

  depends_on = [routeros_container_config.this, routeros_interface_bridge_port.app]

  lifecycle {
    precondition {
      condition     = data.routeros_device_mode.current.container
      error_message = "Container mode is not enabled."
    }
  }
}
