# DNS ordering: API position is not resolver convergence

## Scope

These are disposable x86 CHR observations, not production RB5009 tests. No production router was changed. The initial investigation required child-only writes. The user subsequently approved explicit opt-in parent refresh; the implemented permission boundary is described below. Without that opt-in, the provider still writes only its own DNS static object.

Tested images from the official MikroTik HTTPS download service:

- CHR 7.25.2: `chr-7.25.2.img.zip`, SHA-256 `b0df0acb3f2070fb94d9e30bd8a8566bb622034786bb4f759f837cf2aa05bacb` (suite default).
- CHR 7.25.1: `chr-7.25.1.img.zip`, SHA-256 `c78e8e24ca78d7f13496140e600702df07fe5c57d1a5d6d025654c8476ed2ed2` (same firmware version as the reported production router).

The 7.25.1 check used the same runner and fixture, substituting only the CHR version, image filename and checksum. No extra packages were installed.

## Reproduction

Run `integration/suite/run.nu dns-ordering` as described in the suite README. The parent is `name=ordering.test address=192.0.2.1 match-subdomain=yes`; the child is `regexp=^child[.]ordering[.]test$ address=192.0.2.2`. The update changes only the child's `place_before` to the parent's ID. The API row dump confirms child before parent, and the Terraform plan is clean.

Queries use a Go resolver with a custom UDP dialer directly to the CHR's loopback-only QEMU port forward, not the host resolver. Both A and AAAA lookups may be issued by `LookupHost`; the assertion checks the returned IPv4 address. The anchored regexp uses `[.]` to avoid CLI/HCL escape ambiguity. Disabling the parent in the disposable lab yields the child address, confirming that the pattern and query path work.

## Observed results

On fresh CHR 7.25.1 and 7.25.2, the update still returns **192.0.2.1** after the provider's move and cache flush. Additional child-only operations followed by cache flush did not repair the answer:

- Set the child's current name and regexp to their existing values.
- Disable the child, then restore its original enabled state.
- Remove and recreate the child with `place-before` in the add command.

On 7.25.2, changing the child to another equivalent anchored regexp or to a name with `match-subdomain=yes` also failed. The latter is not a suitable workaround anyway: it expands the intended match scope. RouterOS rejects simultaneous nonempty name and regexp.

On 7.25.1, `set place-before=...` is rejected as an unknown parameter, and `/ip/dns/cache/all/flush` does not exist. Re-setting the child's A type and address also left the parent answer unchanged.

A cold restart of the already ordered 7.25.2 lab repaired the anchored-regexp child, but not the plain-name child. Both child-alone baselines pass.

## Numeric destination comparison

Fresh CHR 7.25.1 and 7.25.2 were each tested with the child initially last, after the parent and sentinel. Before any provider order update, the probe sent:

```text
/ip/dns/static/move =numbers=*3 =destination=0
/ip/dns/cache/flush
```

In both versions, API row order changed from `parent (*1), sentinel (*2), child (*3)` to `child (*3), parent (*1), sentinel (*2)`. This was a real move, not the previously rejected move-before-self operation. A direct UDP query still returned the parent's **192.0.2.1**, not the child's **192.0.2.2**.

The probe then moved only the child back behind the parent, verified the parent answer, and moved the child before the parent using `destination=*1`. API row order was again correct but the DNS answer was still the parent. Thus the numeric destination did not repair the resolver on either firmware version.

A separate diagnostic with numeric `numbers=1` did not select the child at the current printed index 1: the before/after ID dump showed the sentinel moving instead. This is not counted as a child-ordering test, and is another reason not to substitute printed numeric selections for object IDs. The probe logged failed DNS assertions explicitly; its normal process exit was diagnostic completion, not a passing DNS regression. Both disposable VMs and their temporary credentials were removed.

## Effective lab operation and subsequent explicit opt-in

On 7.25.2, setting the parent's name to the **same current value**, then flushing the cache, repaired the anchored-regexp child answer without disabling any record. A probe that reasserted the existing name or regexp of enabled records from the moved child to the end of the list, in API order, also passed forward/backward ordering queries with multiple overlapping matchers and a disabled record. Disabled records were skipped.

This suggests resolver matcher registration order differs from API row order, but it does not establish RouterOS internals or guarantee behavior on other configurations. An automatic whole-suffix refresh was initially rejected because it writes outside the child resource's ownership. Child recreation alone is not a solution.

The later approved implementation is narrower than that prototype: the provider reasserts the child's own matcher and only explicitly authorized enabled static parents that follow it. Authorization is exclusively by `refresh_parent_ids` on the child: direct references to managed parent resources, or the permission-set output of observed `routeros_ip_dns_static_record` data sources with `can_refresh = true`. The provider-wide allowlist prototype was removed at the user's request. Data source reads, including plan/refresh reads, never write. Parents before the child, unauthorized records, disabled records and dynamic records are not refreshed. Current name/regexp values are reasserted in API order; no disabled flags or other properties are written.

## External evidence and release gate

The [current official DNS manual](https://manual.mikrotik.com/docs/network-management/dns/#more-record-types-and-regular-expressions) says list order does not decide the answer when static entries overlap, specifically mentioning `match-subdomain=yes`. The [community reproduction](https://forum.mikrotik.com/t/order-of-static-dns-entries-with-subdomains/179541) reports the same child/parent refresh asymmetry; this is supporting context, not a substitute for the live checks above.

The original child-only desired-answer assertion remains a known failure mode; there is no verified child-only workaround. The explicit opt-in implementation now passes real DNS assertions on fresh CHR 7.25.1 and 7.25.2 in all three fixtures (`dns-ordering`, `dns-ordering-data`, `dns-ordering-create`). These cover managed-parent IDs, observed-parent permission, anchored creation, ordinary field update, order-only update, forced external order drift, repair, clean reapply, import and destroy, with two enabled overlapping parents and a disabled parent. No restart or parent disable/enable is used.

Unit tests additionally enforce the default no-parent-write policy, precise permission scope and API-order refresh (including regexp parents), rejection of invalid/missing/dynamic/self IDs, configuration validation, and retry after a failed matcher refresh despite already-correct visible row order. On refresh failure, state leaves `place_before` unsatisfied so that the next refresh/apply retries.

This is a tested opt-in correction for the documented configurations, not a general RouterOS DNS precedence guarantee. Every relevant overlapping parent must be explicitly authorized, and the child must use an anchored regexp. An unconsumed data source permission does not schedule any router mutation; omitted or false `can_refresh` exports no parent IDs. Publication still requires PR checks and explicit merge approval; no production router has been changed.
