---
page_title: "routeros_service_nat_rule (Resource)"
description: "Manage scoped IPv4 port forwarding."
---

# routeros_service_nat_rule (Resource)

Manage one IPv4 service on one ingress interface, destination host and TCP or UDP
port. Unlike `routeros_nat_rule`, this resource does not require a WireGuard
interface. It defaults to disabled. Reads project only the resource's public fields.

| Attribute | Use |
| --- | --- |
| `chain` | Required: `dstnat` |
| `action` | Required: `dst-nat` |
| `in_interface` | Required: one ingress interface |
| `dst_address` | Required: a single IPv4 host in `/32` notation |
| `protocol` | Required: `tcp` or `udp` |
| `dst_port` | Required: one port, 1–65535 |
| `to_addresses` | One IPv4 translation target; required for destination NAT |
| `to_ports` | Optional translation port, 1–65535 |
| `comment` | Optional |
| `disabled` | Optional, defaults to `yes` |
| `place_before` | Optional ID of a later rule in the NAT menu |
| `id` | Computed |

Check existing source-NAT rules before forwarding a service: a masquerade can hide
the sender's address from the target. Existing connections retain their NAT
decisions until they expire; this resource does not flush connection tracking.

The existing `routeros_nat_rule` retains its WireGuard-only address-translation
contract. Service NAT intentionally supports no port ranges, subnets, catch-all
destinations or generic masquerade configuration.

## Import

```sh
terraform import routeros_service_nat_rule.example '*A'
```
