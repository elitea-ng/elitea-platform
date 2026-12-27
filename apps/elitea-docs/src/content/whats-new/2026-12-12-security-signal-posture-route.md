---
date: 2026-12-12
---
## One list of what weakens security signals

**A posture route for the security console.** `GET /api/v2/admin/security_signals/posture` lists each condition under which the platform detects, records or alerts less than it should. Examples are inspection off, a paused or failing export sink, a sink with signals off, no external checkpoint receiver, missing trusted proxy CIDRs, a missing key, a shortened reconcile window, the request kinds the gateway does not inspect, and no dedicated security recipient. Each entry has a severity (`fail`, `warn` or `info`) and labels. A source that cannot be read leaves its entries out; the route never fails because of it. See [The security posture](/console/enterprise-controls/security-signals#the-security-posture).
