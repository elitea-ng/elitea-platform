---
date: 2026-12-03
---
## Break-glass raises security signals

Break-glass access now shows up in the security signal ledger (taxonomy version 1.2.0), so a SIEM sees it next to the other signals. Four types join the taxonomy. `access.break_glass_activated` (`critical`) is raised for every elevation that starts, sealed sign-ins included. `access.break_glass_refused` (`high`) covers refused sealed sign-ins (one row per client per minute) and denied requests (per requester). `access.break_glass_review_overdue` (`high`) is raised daily while a review is overdue, and once at `critical` when nobody is left to review. `access.admin_local_signin` (`high`) is raised once a day for an administrator who signs in with Form beside single sign-on. Requesting approval off raises `platform.control_disabled` at `critical`, at the request. The three `access.break_glass_*` types are floor types. A signal never blocks the step it records. Signals are stored once the deployment key of a later release is in place. See [Security signal types](/reference/security-signal-types#break-glass-types).
