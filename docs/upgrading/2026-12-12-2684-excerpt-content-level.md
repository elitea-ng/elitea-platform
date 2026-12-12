# Security signal export: the excerpt content level (#2684)

**What changes.**

- A sink (`main.auditExport.sinks[].contentLevel` or an administrator sink)
  now accepts `excerpt`. Before, it was refused.
- At that level, under the platform ceiling `content_level_ceiling:
  excerpt`, a signal of a project whose excerpt switch is on carries
  `signal.evidence.excerpt`: at most 256 characters of the stored step
  content around the finding, masked. It is built when the batch is sent
  and is never stored in the ledger, the chain or the dead letters.
- A signal at that level with no excerpt carries a new
  `content_unavailable:` label: `reference_only`, `truncated`,
  `range_outside`, `not_text`, `unreadable` or `pseudonymous` (a
  pseudonymous sink never receives an excerpt).
- `libs/jsonschema/audit/v1/event.schema.json` gains the optional field
  `signal.evidence.excerpt` (`maxLength` 256, `x-personal`).

**Who is affected.** Nobody needs to act. The ceiling and every sink stay
at `metadata` until you raise them, and each project's switch is off until
its administrator turns it on. Raising a sink to `excerpt` raises
`platform.sink_changed`. Treat the excerpt as personal data at the
receiver.

**No migration.** The sink table already holds the level name.
