# Security signals Rules tab (#2675)

**What changes.** The admin console's **Security › Security signals** item has
a new **Rules** tab at `/admin/app/security/signals/rules`. It reads the
existing `GET /api/v2/admin/security_signal_rules` and writes through the
existing `PUT /api/v2/admin/security_signal_rules/{rule_id}` and
`POST /api/v2/admin/security_signal_rules/{rule_id}/reset`, which keep their
gates (`security.signals.view` to read, `security.signals.manage` to change).
There is still no delete route.

Client contract 1.125 changes two documents, both additively:

- the console capability document (`GET /api/v2/admin/console`) adds the
  action `security_signals_manage`, held with `security.signals.manage`; the
  console shows the rule editor only to its holders;
- each rule of the rules routes gains two required fields: `group_key`, what
  the rule groups its counts by (a closed list: `user`, `source`, `author`,
  `account_or_client`, `deployment`, `actor`, `principal`, `run`, `detector`,
  `agent`), and `severity`, the default severity of the derived signal the
  rule writes, from the signal type registry.

**Who is affected.** Holders of `security.signals.manage` (`super_admin` and
`admin` by default) can now tune rules from the console; every change is
audited and a weakening change raises `platform.control_disabled`, as the
routes already did. Holders of `security.signals.view` alone (the Security
auditor) see the tab read-only. A client that validates the console document
or a rule against a closed list of fields or action ids must accept the new
ones.

**No action needed.** No migration, no new setting, no route change.
