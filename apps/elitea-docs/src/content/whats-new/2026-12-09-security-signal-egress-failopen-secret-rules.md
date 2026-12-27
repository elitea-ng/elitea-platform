---
date: 2026-12-09
---
## Three detection rules for outbound hosts, guardrail failures and credentials in output

elitea-main now writes a `high` signal when one run is refused on 10 or more distinct outbound hosts within an hour (`derived.egress_probe`), when one guardrail detector fails open in 5 distinct minutes (`derived.guardrail_fail_open`), and when a validated credential appears in the output of 3 or more runs of one agent within an hour (`derived.secret_exposure`). Each can be switched off or retuned like the other rules. See [Audit evidence and retention](/console/enterprise-controls/audit-evidence-and-retention) and the [security signals runbook](/deployment/security-signals-runbook).
