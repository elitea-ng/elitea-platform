# Audit export: pseudonymous identity mode per sink (#2336, ADR-0058)

**What changes.**

- Shared migration 0326 adds two columns to
  `elitea_runtime.audit_export_sinks`: `identity_mode` (`identified` or
  `pseudonymous`, default `identified`) and `pseudonym_key_id` (nullable, a
  key id). Every existing sink, the OTLP and webhook environment sinks
  included, reads `identified`, so what your receivers get is unchanged. No
  row is rewritten.
- Every sink now reads its record's identity mode for each batch (cached
  for a few seconds). A `pseudonymous` sink receives, for every source on it
  (security audit, admin audit, run steps and signals), a per-sink pseudonym
  in place of each person, no email, no audit target name, and its own
  keyed form of each signal digest. Which fields change is listed under "Pseudonymous identity mode"
  in `apps/elitea-docs/src/content/docs/reference/audit-event-schema.mdx`.
- The export path creates a person's subject surrogate the first time a
  pseudonymous sink needs it (only for an account that still exists).

**Who is affected.** Nobody until a sink is switched to `pseudonymous`.
Choosing the mode in the console, defaults per sink origin, the deployment
default and key rotation come with #2634.

**What to do.**

- Nothing for an upgrade.
- To try the mode on an environment sink before #2634, mount a pseudonym
  key file for the sink (`<ELITEA_SECURITY_SIGNALS_SINK_KEYS_DIR>/<sink>.json`,
  the sink listed in `ELITEA_SECURITY_SIGNALS_SINK_NAMES`; see the key
  bootstrap notes), then set `identity_mode = 'pseudonymous'` on the sink's
  row. A pseudonymous sink without its key sends nothing and its export
  lags (the `EliteaAuditExportLag` alert fires); it never falls back to
  identified.
- A receiver of a pseudonymous sink cannot recompute the hashes of the
  security audit, admin audit and run step chains (they cover the user id):
  check `delivery_seq`, the signed checkpoints and the verify route instead.
