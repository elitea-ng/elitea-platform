---
date: 2026-12-14
---
## Credentials sealed on their own, and a live list that says when it is paused

**Plain-text provider keys move into the vault when the service starts.** AI provider credentials that an earlier release stored in plain text are now sealed into the project vault at start-up, so switching the gateway to refuse plain-text keys no longer breaks them. The Access posture shows a new check, **plaintext_provider_credentials**, that counts the ones left, per project and never with a value. See [Credentials in plain text](/deployment/configuration#credentials-in-plain-text).

**The Signals list says when live updates are paused.** If the server cannot publish new signals to the live feed, the list shows a short note and reads again every two minutes until the feed works again. See [Security signals](/console/enterprise-controls/security-signals).
