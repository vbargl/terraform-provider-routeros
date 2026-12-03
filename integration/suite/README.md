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

## DNS ordering regression

The `dns-ordering` fixture starts with a `match-subdomain=yes` parent ahead of an anchored-regexp child. A real UDP DNS query must return the parent address. The update changes only `place_before`; the next query must return the child address. External-state drift moves the child behind the parent, and reconciliation restores the child answer. Each stage also requires a clean Terraform plan, followed by import and destroy checks.

The fixture deliberately uses an anchored regexp. On fresh CHR 7.25.2, both exact-name and anchored-regexp children still returned the parent after an order-only move and cache flush, despite a clean plan and confirmed API row order. The anchored-regexp child alone resolves correctly. Refreshing only the child's current name/regexp or disabling and restoring it did not repair the answer; a cold restart did for the regexp child. The plain-name child still returned the parent after cold restart. Re-enabling the parent also repaired the answer in a diagnostic lab run, but this is not a proposed production workaround.

**Known failing live regression:** the child-answer assertion after the first move currently fails on fresh CHR 7.25.1 and 7.25.2. Do not treat successful unit tests or an ordered API row dump as proof of DNS convergence. The fixture retains the desired assertion to expose this blocker. CHR 7.25.1 also reproduces the failure; no RB5009 production behavior has been validated here. See [the investigation and ownership boundary](dns-ordering-findings.md).
