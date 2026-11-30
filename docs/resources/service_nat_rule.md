---
page_title: "routeros_service_nat_rule (Resource)"
description: "Manage IPv4 port forwarding and a scoped source-NAT bypass."
---

# routeros_service_nat_rule (Resource)

Manage one IPv4 service on one ingress interface, destination host and TCP or UDP
port. Unlike `routeros_nat_rule`, this resource does not require a WireGuard
interface. It defaults to disabled. Reads project only the resource's public fields.

| Attribute | Use |
| --- | --- |
| `chain` | Required: `dstnat` or `srcnat` |
| `action` | Required: `dst-nat` for `dstnat`; `accept` for `srcnat` |
| `in_interface` | Required: one ingress interface |
| `dst_address` | Required: a single IPv4 host in `/32` notation |
| `protocol` | Required: `tcp` or `udp` |
| `dst_port` | Required: one port, 1–65535 |
| `to_addresses` | Required for `dst-nat`: one IPv4 address; omit for `accept` |
| `to_ports` | Optional translation port, 1–65535; omit for `accept` |
| `comment` | Optional |
| `disabled` | Optional, defaults to `yes` |
| `place_before` | Optional ID of a later rule in the NAT menu |
| `id` | Computed |

A `srcnat`/`accept` rule preserves the sender's source address when an existing
masquerade would otherwise hide it. Set `place_before` to that masquerade's ID and
make the destination-NAT rule depend on the bypass rule. Otherwise initial traffic
can still be masqueraded. Existing connections retain their NAT decisions until
they expire; this resource does not flush connection tracking.

The existing `routeros_nat_rule` retains its WireGuard-only address-translation
contract. Service NAT intentionally supports no port ranges, subnets, catch-all
destinations or generic masquerade configuration.

## Import

```sh
terraform import routeros_service_nat_rule.example '*A'
```
