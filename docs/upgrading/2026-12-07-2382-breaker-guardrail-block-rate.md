# Circuit breaker: the guardrail block rate rule (#2382, ADR-0058)

**What changes.**

- The agent circuit breaker has a fifth rule, `guardrail_block_rate`: more
  than P % of an agent's latest ended runs (the error-rate window) had at
  least one guardrail verdict with the outcome `blocked`.
- **Configuration › Circuit Breaker** has a new field per risk tier,
  `<tier>_guardrail_block_rate_percent` (0 = off, or 1 to 99). The default is
  0 on every tier, so nothing trips after the upgrade.
- The rule counts toward the storm limit. A suspension of this rule is never
  resumed by the breaker itself.
- The suspension's `breaker` field and the audit reasons carry
  `blocked_runs` for this rule. No migration.

**Who is affected.** Installs that turn the rule on.

**What to do.**

- Nothing is required. To use the rule, set a percentage for the tiers you
  want in **Admin › Configuration › Circuit Breaker**.
- If a dashboard or alert lists breaker rules by name, add
  `guardrail_block_rate`.
- Details: `apps/elitea-docs/src/content/docs/admin/enterprise-controls/runtime-safety.mdx`.
