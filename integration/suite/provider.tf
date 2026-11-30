# Shared by every fixture. The runner sets these variables and the credentials.
terraform {
  required_version = ">= 1.11"
  required_providers {
    routeros = { source = "vbargl/routeros" }
  }
}

variable "address" { type = string }
variable "ca_cert_file" { type = string }

# The account for users and groups, which need the policy right.
variable "policy_username" {
  type    = string
  default = null
}

variable "policy_password" {
  type      = string
  default   = null
  sensitive = true
  ephemeral = true
}

# create, update or drift. drift changes managed values through a second state.
variable "step" { type = string }

provider "routeros" {
  address      = var.address
  ca_cert_file = var.ca_cert_file
}

provider "routeros" {
  alias            = "key"
  address          = var.address
  ca_cert_file     = var.ca_cert_file
  ephemeral_access = true
}

provider "routeros" {
  alias        = "policy"
  address      = var.address
  ca_cert_file = var.ca_cert_file
  username     = var.policy_username
  password     = var.policy_password
}

locals {
  step = { create = 0, update = 1, drift = 2 }[var.step]
}
