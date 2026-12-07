# Rejected approvals and run cap stops become security signals (#2377, ADR-0058)

**What changes.**

- A person who rejects a tool call now also writes a `tool.approval_rejected`
  signal (`low`), derived from the approval's security audit event in the
  same transaction. It names the person who rejected (a surrogate), the
  approval path, the trigger origin, the guardrail type, the tool and toolkit
  names and the argument digest; never the arguments, the answer or the
  comment. A rejection from a desktop local turn has `origin: client`.
- Every run stopped at a cap now writes one `resource.cap_reached` signal
  (`low`) with the labels `cap:` and `stop:` (`worker`, `wall_cap`,
  `spend_cap`), in the transaction that records the stop. The wall cap's
  cancel and the spend-cap routine's pass now each run in one transaction
  with their signals (they were single statements before).
- Taxonomy 1.11.0 (with #2378 and #2379).

**What to check.** SIEM rules on `tool.approval_rejected` or
`resource.cap_reached` start to receive events. A signal that cannot be
stored (for example while the deployment key is missing) is counted and
dropped; the approval and the cap stop are never refused because of it. No
setting, migration or chart value changes.

**Rollback.** Roll back the elitea-main image; stored signals stay in the
ledger.
