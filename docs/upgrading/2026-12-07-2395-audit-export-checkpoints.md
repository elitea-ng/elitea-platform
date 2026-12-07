# Audit export: signed hourly chain checkpoints (#2663, E4.8 #2395, ADR-0058)

**What changes.**

- Shared migration 0337 adds `elitea_runtime.audit_export_checkpoints`: what
  each sink's last checkpoint of a chain partition vouched for (no key, no
  signature, no event content).
- Once an hour each operator sink of the audit export receives a
  `chain.checkpoint` event for every `admin_audit`, `run_step` and
  `security_signal` chain partition that changed since its last checkpoint:
  the last `delivery_seq` and chain head the sink was sent, signed with the
  security signal signing key (`ELITEA_SECURITY_SIGNALS_SIGNING_KEY_FILE`).
  A checkpoint takes the sink's next `delivery_seq` and is never removed by a
  sink filter. Expect about one event per changed partition per sink per
  hour: one for `admin_audit`, one for `run_step`, one per active signal
  partition (an estimate, not a measurement).
- The JSON schema `elitea.audit.v1` now accepts `chain.checkpoint` on the
  sources `admin_audit`, `run_step`, `security_signal` and `security_audit`,
  with `epoch`, `head_hash`, `length` and `delivery_seq_high` optional. A
  receiver that validated checkpoints against the old rule (source
  `security_signal` only) should update its copy of the schema.
- New operator command: `elitea-main checkpoint-public-keys` prints the
  public key file a receiver verifies checkpoints with. Give it to your SIEM
  team, again after each key rotation.
- New receiver script: `tools/audit-export-verify/verify.mjs` (Node 20+).

**Without the signing key** no checkpoint is sent, export goes on, and one
`platform.signal_dropped` signal per episode says so.

**What to do.** Nothing is required. To use the checkpoints, publish the
output of `checkpoint-public-keys` to your receivers. No setting, chart value
or permission changes.
