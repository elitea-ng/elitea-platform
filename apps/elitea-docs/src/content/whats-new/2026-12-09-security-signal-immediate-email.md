---
date: 2026-12-09
---
## Security signal routes send an immediate e-mail

A notification route that lists the `email` channel, the default route among them, now sends each recipient one e-mail per signal next to the bell notification. The e-mail carries the severity, type, category, confidence, project name, time and, for security reviewers, a link to the signal; it never names a person. It shares the bell's hourly cap, is retried when the mail server refuses it, and is recorded as suppressed when the deployment has no outbound e-mail. See [Immediate e-mail](/console/enterprise-controls/security-signals#immediate-e-mail).
