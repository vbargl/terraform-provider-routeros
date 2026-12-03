---
page_title: "RouterOS Provider"
description: "Manage RouterOS 7 over certificate-verified API-SSL."
---

# RouterOS Provider

```hcl
terraform {
  required_version = ">= 1.11"
  required_providers {
    routeros = {
      source = "vbargl/routeros"
    }
  }
}

provider "routeros" {
  address      = "router.example.net:8729"
  ca_cert_file = "/etc/ssl/local/router-ca.pem"
}
```

Set the credentials with `username` and `password`, or with `ROUTEROS_USERNAME` and `ROUTEROS_PASSWORD` in the provider process environment; an argument takes precedence over its variable. Pass `password` from an ephemeral variable so it stays out of saved plan files (provider configuration never enters state):

```hcl
variable "router_password" {
  type      = string
  sensitive = true
  ephemeral = true
}

provider "routeros" {
  address      = "router.example.net:8729"
  ca_cert_file = "/etc/ssl/local/router-ca.pem"
  username     = "automation"
  password     = var.router_password
}
```

With `ephemeral_access = true` the fallback variables are `ROUTEROS_EPHEMERAL_USERNAME` and `ROUTEROS_EPHEMERAL_PASSWORD`. Use an API-SSL certificate with a SAN matching the configured address. `ca_cert_file` adds a PEM CA to system trust. Restrict API-SSL and the automation account to the management network.

## Adoption and recovery

Import static objects by their RouterOS API ID (for example, `*A`), quoted to prevent shell globbing. Obtain IDs through an API `print` projecting `.id` and a nonsecret identifying field. Verify the object and device before importing. Reproduce its observed settings in HCL, including a rule successor if you want Terraform to enforce its position, and inspect the plan before applying. Older state from other providers may contain private keys and should be treated as secret material. Re-import into fresh state and handle any prior copies as a separate recovery operation.

If a write is interrupted, refresh, inspect the object on the router and adopt it if creation succeeded before retrying. If creation returns an ID and the verification read fails, the provider retains the binding and emits a warning. The warning identifies that `public_key` is null until a successful refresh. A dependent consumer in the same apply may receive null, so require a non-null key before deploying dependent peer configuration. Run a refresh-only apply to recover the public key. If an earlier failed creation left an existing interface tainted, verify the router ID and public key and use `terraform untaint` before applying again. If a rule update succeeded but moving it failed, inspect and retry against the refreshed position. Losing configuration, device backups or an interface can require creating a new identity and coordinating its public key with peers.

RouterOS values are strings, including numeric settings and `yes` / `no` flags. Use the canonical values from a filtered read when adopting existing resources. Retain an independent management path during firewall changes.

## Explicit DNS parent refresh

On tested RouterOS 7.25.1 and 7.25.2, moving a static DNS record can leave the resolver's matcher order stale even after cache flush. Parent refresh is **off by default** and has no provider-wide permission setting.

For an observed, unmanaged parent, select one record and explicitly grant refresh permission:

```hcl
data "routeros_ip_dns_static_record" "parent" {
  name        = "barglici.net"
  can_refresh = true
}

resource "routeros_ip_dns_static" "child" {
  regexp             = "^kanzo[.]barglici[.]net$"
  address            = "192.0.2.2"
  place_before       = data.routeros_ip_dns_static_record.parent.id
  refresh_parent_ids = data.routeros_ip_dns_static_record.parent.refresh_parent_ids
}
```

The data source never manages or writes the record, including during plan/refresh. `can_refresh` defaults to false and exports an empty permission set unless explicitly true. It has no effect unless the child consumes that output. Select by `id` instead of `name` for regexp parents or ambiguous names. Current readable values are available in `properties`.

For parents explicitly managed in Terraform, use resource references directly:

```hcl
resource "routeros_ip_dns_static" "parent" {
  name            = "barglici.net"
  address         = "192.0.2.1"
  match_subdomain = "yes"
}

resource "routeros_ip_dns_static" "child" {
  regexp             = "^kanzo[.]barglici[.]net$"
  address            = "192.0.2.2"
  place_before       = routeros_ip_dns_static.parent.id
  refresh_parent_ids = [routeros_ip_dns_static.parent.id]
}
```

`refresh_parent_ids` is explicit write permission for those IDs, not automatic ownership detection. All IDs must identify static records in the same DNS menu. References establish parent-before-child dependencies without a reverse dependency or cycle. Omitted permissions never authorize writing other records, even if they happen to be managed elsewhere in the configuration. For multiple observed parents, combine their permission sets with `setunion`.

After an anchored create or update, the resource reasserts its own current name or regexp, then the authorized enabled parents that follow it, in router list order, before flushing the cache. Parent IDs, positions, other properties and disabled flags are unchanged; disabled and dynamic parents are not refreshed. Rebuilding a broad parent matcher can affect answers for its other matching queries even though its stored configuration is unchanged.

Authorize every overlapping parent that needs to be refreshed. Permission does not extend to other matching records. Use an anchored-regexp child for this case: plain-name precedence over a match-subdomain parent is not guaranteed. Order drift repair and changes to `refresh_parent_ids` trigger the repair; clean reapply does not rewrite parent matchers. If matcher refresh fails, the operation returns an error and records `place_before` as unsatisfied so that refresh/reapply retries rather than trusting visible API order. See the [disposable CHR findings](../integration/suite/dns-ordering-findings.md) for the investigated failure and scope.
