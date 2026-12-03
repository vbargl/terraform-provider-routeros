# CHR acceptance suite

`run.nu` boots a disposable CHR in QEMU, prepares it and puts every fixture through the same checks. Each fixture is a directory under `fixtures/` with a `main.tf` that picks its values from `local.step`: 0 when created, 1 after the update and 2 for the out-of-band change.

For each fixture the suite:

1. creates the resources and requires a plan without changes,
2. applies the update and requires a plan without changes,
3. applies the drift values through a second copy of the state, requires the plan to detect the change, reconciles it and requires a clean plan,
4. removes every `routeros_` resource from state, imports it by ID, applies the import plan and requires a clean plan,
5. destroys the resources and checks that no credential or key field reached the state.

An optional `suite.nuon` sets `secrets` (write-only values that must never reach state), `packages` (extra RouterOS packages, for example `container`, which also enables container device mode), `skip_drift` and `import_changes`. `import_changes` lists attributes that an import plan may change. They are values that RouterOS spells differently from the configuration, such as durations, reordered lists and directories with a leading slash. Updating them sends nothing to the router.

The CHR runs with user-mode networking. Only loopback ports are forwarded: the plain API, used only by the bootstrap, and API-SSL. The bootstrap sets a random admin password, creates a CA and a certificate for `localhost` and adds the accounts `tf` (`api,read,write`), `tfkey` (`api,read,sensitive`) and `tfpolicy` (`api,read,write,policy`). Fixtures reach `tfpolicy` through the `routeros.policy` provider alias, for users and groups. The passwords and the CA stay in a temporary directory with mode 0700, which the suite removes at the end. The pinned CHR image and package archive are cached in `integration/suite/.cache`.

Run it from the repository root on a host with KVM and Nix:

```nu
NIXPKGS_ALLOW_UNFREE=1 nix shell --impure nixpkgs#terraform nixpkgs#qemu nixpkgs#unzip -c nu --no-config-file integration/suite/run.nu
```

Pass fixture names to run only those. `--keep` leaves the CHR and the work directory in place for debugging; stop it with the PID in `qemu.pid` and remove the directory afterwards.

Add a menu to `schema/resources.json` only together with a fixture that passes here.

## DNS ordering regressions

Run `run.nu dns-ordering dns-ordering-data dns-ordering-create` to test the explicit parent-refresh permission modes. The first fixture uses `refresh_parent_ids` referencing managed parents; the second observes parents with `routeros_ip_dns_static_record` data sources and consumes their permission sets only when `can_refresh = true`; the third creates the child before its parent from the start and updates its TTL without changing order.

Each fixture has two overlapping enabled parents, an anchored-regexp child, a disabled parent and a sentinel. Real UDP DNS queries verify the parent answer before ordering, the child answer after an order-only update (or anchored create), the parent answer after external order drift, and the child answer after reconciliation. DNS drift is forced by a separate lab API writer that moves only the child and reasserts its matcher; merely changing to a different anchor already later in the list would not force a move. Clean plans, import and destroy are required as for other fixtures. The disabled parent remains disabled.

All three fixtures passed on fresh disposable CHR **7.25.1 and 7.25.2**. The suite remains pinned to 7.25.2; the 7.25.1 run used only the alternate CHR filename/version/checksum recorded in [the investigation](dns-ordering-findings.md). Both VMs and their temporary credentials were removed. No production router was changed.

The data-source fixture verifies that observation alone leaves the original parent DNS answer unchanged before the child is ordered. Unit tests cover the false/omitted `can_refresh` output, read-only behavior even when true, selectors, duplicate names and dynamic records.

Parent refresh remains **off by default**, with no provider-wide allowlist. The unapproved child-only workaround is not disguised as a repair: placement and cache flush alone still do not guarantee precedence over a match-subdomain parent. A plain-name child is not a substitute for the anchored regexp in these tests. See [the provider documentation](../../docs/index.md#explicit-dns-parent-refresh) for the opt-in boundary and examples.
