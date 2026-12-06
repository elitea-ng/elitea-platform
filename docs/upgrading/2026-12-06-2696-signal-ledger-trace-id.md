# Security signals: the ledger stores the request's trace id (#2696, ADR-0058 E8.24)

**What changes.**

- Shared migration 0323 adds the nullable column
  `elitea_runtime.security_signals.trace_id` (a W3C trace id, 32 lower-case
  hexadecimal digits). It has no default and existing rows are not
  backfilled, and its form CHECK is added `NOT VALID` (every existing row
  is NULL), so the migration neither rewrites nor scans the ledger and
  holds its lock only briefly. It is skipped when the ledger table does
  not exist. No index is added.
- elitea-main fills the column, and `correlation.trace_id` of the signal,
  with the trace id the producer named or, when it named none, the trace
  of the request's OpenTelemetry span. A signal raised with no valid span
  stores NULL; no trace id is ever made up.
- The column is a copy outside the hash chain (the chain covers the id
  through `correlation.trace_id`). The append-only trigger does not cover
  it, and changing or clearing it never breaks chain verification.

**Who is affected.** Every install with the security signal ledger. Rows
written before the upgrade have no trace id. A deployment without tracing
(no OTLP endpoint) stores NULL, except where a producer names a trace id
itself.

**What to do.** Nothing. Run the migrations before rolling out elitea-main,
as for every release: a replica of this release writes the column and
fails its signal writes on a database that does not have it yet.
