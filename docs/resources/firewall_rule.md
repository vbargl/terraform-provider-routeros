---
page_title: "routeros_firewall_rule (Resource)"
description: "Manage an IPv4 filter rule with explicit source and destination prefixes and an accept, drop or reject action. Use TCP or UDP to match a source or destination port. connection_state takes a comma-separated list of established, related, new, invalid and untracked; connection_nat_state takes srcnat, dstnat or both. Prefix either with ! to negate it. Set place_before to the ID of a rule that must appear later in the same menu. Several rules may share this anchor. Omit the attribute to leave ordering unmanaged. Rules default to disabled."
---

# routeros_firewall_rule (Resource)

Manage an IPv4 filter rule with explicit source and destination prefixes and an accept, drop or reject action. Use TCP or UDP to match a source or destination port. connection_state takes a comma-separated list of established, related, new, invalid and untracked; connection_nat_state takes srcnat, dstnat or both. Prefix either with ! to negate it. Set `place_before` to the ID of a rule that must appear later in the same menu. Several rules may share this anchor. Omit the attribute to leave ordering unmanaged. Rules default to disabled.

The resource uses RouterOS string representations.

| Attribute | Use |
| --- | --- |
| `chain` | Required |
| `action` | Required |
| `src_address` | Required |
| `dst_address` | Required |
| `protocol` | Optional |
| `src_port` | Optional |
| `dst_port` | Optional |
| `in_interface` | Optional |
| `out_interface` | Optional |
| `connection_state` | Optional |
| `connection_nat_state` | Optional |
| `comment` | Optional |
| `disabled` | Optional, defaults to `yes` |
| `place_before` | Optional |
| `id` | Computed |

## Import

```sh
terraform import routeros_firewall_rule.example '*A'
```
