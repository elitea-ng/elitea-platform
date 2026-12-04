# Audit export: the security signal taxonomy, version 1.0.0 (#2626, ADR-0058)

**What changes.**

- Elitea now holds the registry of security signal types in code, taxonomy
  version **1.0.0**: 44 types, each with its default severity table, the
  dispositions it can have, its coalescing window and whether it is a floor
  type.
- The registry is published as
  `libs/jsonschema/audit/v1/signal-taxonomy.json`, next to the
  `elitea.audit.v1` schema, and in the documentation under
  **Reference › Security signal types**.
- No signal is recorded or exported yet: the ledger, the ingest and the
  producers come with later releases. The audit export does not change.

**Who is affected.** SIEM teams that will write rules on the signal stream.

**What to do.** Nothing on upgrade. To prepare rules, read the listing: key
them on `signal.default_severity` (the registry value) rather than
`signal.severity`, and accept a `signal.type` you do not know, because new
types arrive with a higher taxonomy version.
