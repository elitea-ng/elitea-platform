---
date: 2026-12-26
---
## Webhook grants are allowed by default, and a project still turns them on

The platform setting **Webhook Grants** in the approvals section of the agent policies now starts as `allowed`. A project still has its own switch, and it is off until a project administrator turns it on, so a new installation makes no grant until a project does. An administrator who wants no grants at all sets the platform setting to `forbidden`, which refuses every grant and ends the ones that exist.

An installation that saved a value for the setting keeps it. A run that waited for an approval beyond the limit of its webhook now ends with the reason `too_many_waiting`, where it ended with `approval_required_unattended` before.

See [Run without asking](/how-tos/credentials-toolkits/run-without-asking).
