---
page_title: "routeros_ip_dns_static_record (Data Source)"
description: "Observe one static DNS record and optionally export explicit matcher-refresh permission."
---

# routeros_ip_dns_static_record (Data Source)

Observe one existing static `/ip/dns/static` record without managing it. Configure exactly one selector: `id` or an exact `name`. Missing records, dynamic-only matches and ambiguous names are errors; use `id` when names are duplicated or the parent uses a regexp.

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

| Attribute | Use |
| --- | --- |
| `id` | Optional selector, otherwise computed. RouterOS object ID. |
| `name` | Optional selector, otherwise computed. Exact static record name; empty for regexp-only records. |
| `can_refresh` | Optional boolean, false when omitted. Declares permission only; never causes a write by this data source. |
| `properties` | Computed map of readable, non-secret RouterOS properties. Values omitted by RouterOS at their defaults may be absent. |
| `refresh_parent_ids` | Computed set containing the selected ID only when `can_refresh = true`; otherwise empty. |

Reads during plan, refresh and apply never call `set`, `move` or cache flush. An actual parent refresh occurs only when a consuming `routeros_ip_dns_static` resource explicitly includes the exported set in `refresh_parent_ids` and performs an ordered create/update. `can_refresh = true` alone does not grant global permission or schedule a router mutation.

Use an anchored-regexp child and authorize every relevant overlapping parent. For several data sources, combine the exported sets using `setunion`. Disabled parents can be observed but the consuming resource skips their refresh. No provider-wide allowlist exists.
