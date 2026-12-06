# Guardrails: baseline rows on a fresh install, inspection posture (#2353, ADR-0058)

**What changes.**

- Shared migration 0318 inserts three flag-only guardrail entries
  (`baseline-secrets-input`, `baseline-secrets-output`,
  `baseline-prompt-injection`) into `gateway.governance_config`, **only on a
  fresh install**: no person other than the untouched bootstrap account, and
  no guardrail entry. On every other database it does nothing.
- elitea-main logs the security signal posture at start-up (warn): content
  inspection disabled, no prompt-attack detector of medium confidence, the
  rule evaluator's client-keyed rules off, and every missing or invalid
  security signal key.
- While no enabled guardrail entry holds a detector, elitea-main raises
  `platform.inspection_disabled` (severity `medium`) once per UTC day. Every
  replica checks every 5 minutes; the replicas store one signal per day.

**Who is affected.** Upgraded installs get no baseline rows. An upgraded
install with no guardrail entry will see one `platform.inspection_disabled`
signal per day and the posture warning in the log.

**What to do.**

- To turn content inspection on for an upgraded install, create guardrail
  entries (the **Credentials / Personal data** preset, or the entries listed
  in the content controls page under "Baseline guardrail rows").
- If inspection off is your decision, route the daily signal where you want
  it; its severity cannot be lowered (it is a floor type).
- To remove the baseline rows from a new install, disable or delete the
  three entries in **Admin › LLM Governance** like any other entry. Each
  change raises `platform.control_disabled`, and with no detector left the
  daily `platform.inspection_disabled` starts.
- To activate the prompt-attack rules and alerts, add a classifier adapter in
  the `prompt_injection` slot of an input entry.
