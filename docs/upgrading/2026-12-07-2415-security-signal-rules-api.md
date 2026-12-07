# Security signal detection rules: overrides and the rules API (#2415, ADR-0058)

**What changes.**

- Shared migration 0348 creates `elitea_runtime.security_signal_rules`, one
  optional override row per detection rule. It starts empty: every rule keeps
  its defaults.
- Three new admin routes (client contract 1.96):
  `GET /api/v2/admin/security_signal_rules` (`security.signals.view`),
  `PUT /api/v2/admin/security_signal_rules/{rule_id}` and
  `POST /api/v2/admin/security_signal_rules/{rule_id}/reset`
  (`security.signals.manage`, refused under a break-glass elevation). There is
  no delete route.
- Each change writes a `config.changed` security audit event
  (`config.security_signal_rules.updated` or `.reset`). Turning a rule off,
  raising its threshold or minimum confidence, shortening its window or
  raising its baseline multiple raises `platform.control_disabled` with
  `change:rule_disabled`, `change:rule_threshold_raised` or
  `change:rule_confidence_raised`.
- Each replica re-reads the overrides at most every 15 seconds.
- An account delete clears the deleted person as the author of an override
  (`updated_by`), in the delete's transaction.

**Who is affected.** Every install. Detection is unchanged until an
administrator stores an override.

**What to do.**

- Nothing is required. The migration runs with the others.
- If a SIEM rule matches `platform.control_disabled`, the three rule kinds
  can now appear.
- Details: `apps/elitea-docs/src/content/docs/admin/enterprise-controls/security-signals.mdx`.
