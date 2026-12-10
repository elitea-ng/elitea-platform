# access.cross_tenant: one ledger row per foreign item (#3446, ADR-0058)

**What changed.**

- `access.cross_tenant` now has the label `entity:` in its dedup key
  (taxonomy version 1.18.0; `dedup_labels` in
  `libs/jsonschema/audit/v1/signal-taxonomy.json`). When one caller reaches
  several different foreign conversations or chat attachments of one project
  inside the 60-second coalescing window, each item is now its own ledger
  row and its own exported signal, naming its own entity. Until now they
  were one row naming the first item, and the others were only counted on
  it.
- A repeat of the **same** item inside the window still folds into that
  item's row and is counted there. A refusal that names no entity (a project
  route of a project the caller is not a member of, a project selector or a
  project-bound token naming another project) keeps its dedup key: still one
  row per caller and project per window.
- During a rolling deploy, replicas on 1.17.0 and 1.18.0 compute different
  dedup keys for the same item, so for about one window the same item can be
  written twice, once by each version. A SIEM rule keyed on the dedup key may
  see that duplicate once.
- Every exported signal now carries `signal.taxonomy_version` `1.18.0`. No
  type was added or renamed, and no severity changed.

**Who is affected.** Every install that exports security signals to a SIEM
or reads the signal ledger. A caller probing many foreign items of one
project produces up to one `access.cross_tenant` per distinct item per
minute instead of one per minute. A repeated item is checked at most once a
minute per caller on each replica, so a client that repeats one stale id does not
add rows. The detection rules already counted every item, so
`derived.authz_probe` fires as before.

**What to do.** Nothing is required. A SIEM rule that counted
`access.cross_tenant` events to estimate how many items a caller reached can
now count the distinct `entity:` labels, or the events themselves. A
receiver that pins `signal.taxonomy_version` should accept `1.18.0`.

**Migration.** None.
