---
date: 2026-12-01
---
## Sign in with a sealed credential when single sign-on is down

The sealed break-glass credentials that operators issue ahead of an outage can now be used. Open `/auth/break-glass`, paste the credential (or its selector and both halves), give a reason, and the admin console opens with a short administration session.

- The page works while the identity provider is down. It calls no identity provider, mail server or message bus, and it renders with scripts blocked.
- A credential works once. The session holds an elevation at the level the operator chose at issue, for 60 minutes by default, and ends with it.
- Every administrator is notified, and every use is reviewed within 24 hours like any other elevation. Each use is in the security audit, and so is each refused attempt that the attempt limit let through. Attempts refused by the source range or the attempt limit are only in the server log.
- An identity provider that is down, or stored with a broken setting, no longer stops the platform from starting, so the way in stays open while it is repaired.

See the [break-glass runbook](/deployment/break-glass-runbook#sign-in-with-a-sealed-credential).
