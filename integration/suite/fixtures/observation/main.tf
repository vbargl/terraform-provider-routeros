data "routeros_device_mode" "current" {}

data "routeros_package" "routeros" {
  name = "routeros"
}

data "routeros_package" "missing" {
  name = "suite-missing"
}

data "routeros_dhcp_dynamic_leases" "all" {}

resource "terraform_data" "checks" {
  input = var.step
  lifecycle {
    postcondition {
      condition = (data.routeros_device_mode.current.mode != "" && data.routeros_package.routeros.installed &&
        data.routeros_package.routeros.version == "7.25.2" && !data.routeros_package.missing.installed &&
      data.routeros_dhcp_dynamic_leases.all.leases != null)
      error_message = "Unexpected observations."
    }
  }
}
