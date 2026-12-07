# Audit export: `delivery_seq` and checkpoints on the security audit stream (#3331, ADR-0058)

**What changed.** Every `security_audit` event a receiver is sent now carries
that receiver's `delivery_seq`, in the same gap-free sequence as the
`admin_audit` and `run_step` events. Each sink keeps a position per tenant
project of the stream in `elitea_runtime.audit_export_cursors` (stream
`security_audit`), so a healthy receiver is no longer sent a row again when
another receiver was down. The hourly checkpoint pass now sends signed
`chain.checkpoint` events for the `security_audit` partitions too.

**Who is affected.** Receivers of the audit export. A receiver that looked
for gaps only among `admin_audit` and `run_step` events will now see
`security_audit` values in the same sequence; the values are still gap-free
per receiver. No migration (positions are created on first use), no setting,
no route changes.

**Rolling upgrade.** While a replica of the previous release still runs the
security audit relay, it can send `security_audit` events without
`delivery_seq`. Replace the old replicas promptly (a normal rolling deploy
does). Positions start at the first row each receiver is sent after the
upgrade.

**What to do.** Nothing. `tools/audit-export-verify/verify.mjs` now checks
`security_audit` ranges and tails.
