---
date: 2026-12-06
---
## Security signal permissions and the Security auditor's signal reads

Six new administration permissions govern the security signal ledger: reading signals across the platform or in one project, triaging them, editing rules and routes, managing export sinks, and resolving a pseudonym. Global and platform administrators hold the first five; the built-in Security auditor now also reads signals and run evidence. Nobody holds `security.signals.reidentify` by default: a global administrator gives it to a custom role when the deployment needs it. The entitlement export reports the new permissions as five new capabilities. See [Security signal permissions](/console/users-and-roles#security-signal-permissions).
