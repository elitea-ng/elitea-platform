---
date: 2026-12-12
---
## Masked excerpts on security signals

**The excerpt content level is available.** A sink at the `excerpt` content level now gets, next to the reference token, a masked excerpt of at most 256 characters of the content where the finding was made, centred on the finding. It needs three settings: the platform ceiling, the sink, and the project's own excerpt switch. Credentials, e-mail addresses and phone, card and IBAN numbers are masked, and a secret or personal data signal never carries an excerpt.

**Nothing is stored.** The excerpt is built when the signal is sent and is kept nowhere in Elitea: not in the signal ledger, its chain or the export dead letters. When there is no excerpt, a `content_unavailable:` label says why. See [Excerpt level](/console/enterprise-controls/data-protection#excerpt-level).
