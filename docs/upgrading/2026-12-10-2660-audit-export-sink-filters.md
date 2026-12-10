# Audit export: per-sink filters, start at head and audited backfill (#2660, ADR-0058 E4.1b)

**What changed.**

- Shared migration `0375_audit_export_sink_filters.sql` adds these columns to
  `elitea_runtime.audit_export_sinks`: `filter_sources`, `min_severity`,
  `filter_categories`, `filter_projects`, `filter_types` and
  `content_level`. It is additive and idempotent.
- The relay applies each sink's filter, read at every pass, before it stamps
  `delivery_seq`. A dropped event takes no number, so each receiver's
  sequence stays gap-free.
- Floor types, `chain.checkpoint` and `chain.link` pass every filter.
- An entry of `main.auditExport.sinks[]` may state `filter` (`sources`,
  `minSeverity`, `categories`, `projects`, `types`) and `contentLevel`. Only
  `metadata` is served. An entry without `filter` keeps its record's filter.
- The defaults for a new sink:
  - `minSeverity` is `low`, so it receives no `info` signal;
  - `resource.rate_limited` and `sandbox.resource_kill` reach it only when
    `types` names them.
- A new sink of any origin starts at the head. The `beginning` start applies
  to operator sinks only.
- A backfill moves a sink's positions back to a start no older than
  `main.auditExport.backfillMaxAge` (new, `720h` by default, rendered as
  `ELITEA_AUDIT_EXPORT_BACKFILL_MAX_AGE`, `1h` to `8760h`). It needs a reason,
  writes a security audit event and raises `platform.sink_changed`
  (`change:backfill_requested`). `delivery_seq` is never reset. The security
  audit stream is not backfilled.
- A changed entry of the operator sinks file raises `platform.sink_changed`
  at the next start, naming the sink:
  `key:ELITEA_AUDIT_EXPORT_SINKS_FILE#sink:<name>`.

**Who is affected.** Every deployment with audit export on. Sinks that exist
at upgrade keep exactly what they received: the migration sets them to
`min_severity` `info` with both opt-in types named. Only sinks created after
the upgrade get the defaults. No position or counter is touched.

**What to do.** Nothing is required. To receive fewer events on an existing
operator sink, state a `filter` on its entry. To give an existing operator
sink the new defaults, state `filter: {minSeverity: low}`. A narrowed
filter raises `platform.control_disabled` (`change:sink_filter_narrowed`)
once the sink administration API (E4.3a) applies it. A narrowing through
Helm is named by the boot digest.
