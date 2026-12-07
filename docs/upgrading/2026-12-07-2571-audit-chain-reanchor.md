# Audit export: re-anchoring a broken chain (#2571, ADR-0058)

**What changed.**

- Shared migration 0352 adds `elitea_runtime.audit_chain_links` (one signed
  link per re-anchor: stream, partition, epoch, the break, the acknowledged
  position, the reason, the acknowledging person's surrogate, the key id and
  the Ed25519 signature). It adds the acknowledged position and the link id
  to `elitea_runtime.audit_export_chain_state`, and `last_link_id` to
  `elitea_runtime.audit_export_cursors`. Additive; no rewrite.
- Two administration routes, both behind `security.signals.manage`:
  `GET /api/v2/admin/audit_export/chain_state` and
  `POST /api/v2/admin/audit_export/chain_reanchor`. The re-anchor is refused
  to an elevation. The client contract does not change.
- A re-anchor sends each export receiver a signed `chain.link` event for the
  partition (new `event_type`, signed with the checkpoint key, never
  filtered), and raises `platform.control_disabled` with the new kind
  `chain_reanchored`. Events after the acknowledged position are no longer
  marked with `chain.status`.

**Who is affected.** Receivers of the audit export: accept the new
`chain.link` event type (a receiver that ignores unknown event types keeps
working). `tools/audit-export-verify/verify.mjs` verifies links with the
same public key file.

**What to do.** Nothing. Without the checkpoint signing key, re-anchors are
refused.
