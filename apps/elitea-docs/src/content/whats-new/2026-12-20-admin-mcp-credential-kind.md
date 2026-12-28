---
date: 2026-12-20
order: 1
---

## A credential kind for agent clients of administration

Elitea's server now knows the credential an agent client will use to administer a deployment on a person's behalf: it carries the person's standing permissions, cut to the areas they granted, and never a break-glass elevation or a permission only a global administrator holds. It is refused on every critical action, and the actions that assign roles, edit the role matrix, bind groups or change identity trust are marked console-only. The sign-in itself comes in a later release, so there is nothing to turn on yet; the [admin guide](/console/authentication#console-mcp-sessions) describes the rules.
