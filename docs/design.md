# Design for device-owned WireGuard identities

Console needs public identities, peers, addressing, routes, DHCP reservations and observations, and explicitly scoped NAT and filter rules. A rotation can have two interfaces and peers with overlapping allowed routes across those interfaces. Each generation is an independent Terraform object. Console controls handshake verification, route preference, cutover and retirement.

## Provider and transport

The approved direction is a dedicated provider, using RouterOS API-SSL with hostname and CA verification. The existing terraform-routeros provider has broad coverage and could be modified upstream, but v1.99.1 models the interface's private key in state and uses shared CRUD helpers. Generic REST has a smaller integration cost, but Console's prior CHR tests observed secret-bearing mutation and import responses. Keeping interface bootstrap outside Terraform would preserve local identity at the cost of changing the lifecycle and complicating adoption. Reconsider upstream reuse when it offers verified request filtering and secret-free lifecycle and migration behavior.

The provider sends only fixed menu and field allowlists. It uses `add`, `set` and `remove` without requesting a returned object, then reads a projected row. No ordinary WireGuard command requests or writes private or preshared keys. An explicit ephemeral resource has a separate projection and connection configuration. Its result stays in operation memory and is restricted to Terraform ephemeral consumers.

The managed account needs `api,read,write`. The key-reading account needs `api,read,sensitive` and has no write access. These RouterOS policies apply broadly across menus. Account address restrictions and isolated management networking are part of deployment. Keep the key-reading account disabled or its credentials unavailable when unused.

References: [RouterOS API](https://help.mikrotik.com/docs/spaces/ROS/pages/47579160/API), [RouterOS user policies](https://help.mikrotik.com/docs/spaces/ROS/pages/8978504/User), [upstream WireGuard schema](https://github.com/terraform-routeros/terraform-provider-routeros/blob/v1.99.1/routeros/resource_interface_wireguard.go).

## Initial scope and tradeoffs

- Manage IPv4 interfaces and routes, WireGuard, DHCP servers and pools, DHCP network options and static leases. Dynamic leases use a read-only data source.
- Manage RouterOS containers: veth interfaces and their bridge ports, env and mount lists, containers and the container configuration singleton. An env or mount list resource exclusively owns every RouterOS entry with its list name. It converges entries individually and reports entries added on the router as drift, keyed by env name or mount destination so duplicates cannot be configured. A bridge port manages only `bridge`, `interface`, `edge`, `comment` and `disabled`; dynamic ports are rejected. Container settings other than `comment`, `start_on_boot` and the desired run state require replacement. List changes do not restart or replace a container. The registry password is a write-only attribute and is never read back. `envlists` and `mountlists` are lists of names because RouterOS 7.25 parses them as comma-separated multi-value fields. RouterOS 7.25 returns `root-dir` with a leading slash, so a path with or without one leading slash is the same value. Field names follow RouterOS 7.25.1 and were confirmed with read-only `/console/inspect` queries. CHR qualification of the container lifecycle is pending.
- Observe device mode and individual packages with read-only data sources so configurations can assert prerequisites such as container mode. Device mode needs physical confirmation and packages need a reboot, so the provider does not change either.
- Manage IPv4 VPN-scoped source and destination NAT and explicit IPv4 filter rules. The NAT scope interface must be a WireGuard or ZeroTier interface. New rules default to disabled. Omit `place_before` to leave ordering unmanaged. To enforce relative order, reference a rule that must appear later in the same menu. Several rules can share an anchor. To constrain order among them, chain references to later rules. An imported rule starts with unmanaged ordering. Writes to an ordered menu are serialized per endpoint and menu within a plugin process. Coordinate changes through one state and avoid external writers during an apply.
- Bifrost owns the ash-twin alias. Its existing default gateway, individual VPN addresses, ACLs and failover remain deployment decisions.
- Further menus get generated resources once they are verified. See [Generated resources](#generated-resources).
- RouterOS 7.24.6 is the first qualification target. Passing mocked or wire-level tests does not qualify a RouterOS version. Publish a compatibility claim only after the isolated CHR suite passes, including ordering and normalization checks for any newly advertised resources.

## Generated resources

Hand-written resources keep their strict validation. Other menus get resources from the RouterOS command tree, which `/console/inspect` describes. [tikoci/restraml](https://github.com/tikoci/restraml) publishes that tree for each RouterOS version as `deep-inspect.json`, from CHR images with all extra packages. `schema/fetch.nu` downloads the pinned arm64 and x86 dumps, checks their SHA-256 and extracts `schema/routeros-<version>.json`. `go generate ./internal/provider` turns the menus listed in `schema/resources.json` into `internal/provider/generated_menus.go` and their pages in `docs/resources/`. To move to a new RouterOS version, update the version and checksums in `schema/fetch.nu`, run both steps, review the schema diff and test every listed menu again.

Each allowlist entry names a menu and a pattern. A pattern is behavior shared by many menus. The generator rejects an entry whose menu does not fit its pattern.

- `list` manages one object by ID through `add`, `set` and `remove`.
- `ordered-list` is a list whose position is managed with `place_before`. The menu needs `move`.
- `settings` manages the single settings object of a menu. Destroying the resource leaves the router settings unchanged.

A resource is named after its menu path, for example `/ip/dns/static` becomes `routeros_ip_dns_static`, unless the entry sets `name`. A list resource manages properties that `add` or `set` accepts and `print` can return. A settings resource manages every `set` property. Every attribute is an optional string. Configured attributes are managed. Omitted attributes take the router value and are left alone. Settings that carry passwords, keys or other secrets are never sent, read or stored. RouterOS leaves some properties at their default out of `print`. Such a property keeps the value that state recorded. Yes/no properties are stored as `yes` or `no`. Dynamic objects are rejected.

Add a menu to the allowlist only with a fixture that passes the [CHR acceptance suite](../integration/suite/README.md) on the schema version. Every listed menu and every hand-written resource passes it on CHR 7.25.2. The planned patterns cover groups of entries owned by one resource, such as env lists and address lists, and objects with a run state, such as containers. Hand-written resources move to a pattern when it keeps their name, schema and behavior.
