---
date: 2026-12-14
---
## Audit export: no gap after a sink comes back

**Turning project sinks back on loses nothing.** A project export sink that was not served while project sinks were turned off, and an administrator sink that was not served while the operator switch was off, now receive the security audit events they missed when they are served again: in chain order, once, before the newer events, with no gap in `delivery_seq`. A sink that is catching up never holds back the other sinks. See [Security audit catch-up](/console/audit-trail#security-audit-catch-up).
