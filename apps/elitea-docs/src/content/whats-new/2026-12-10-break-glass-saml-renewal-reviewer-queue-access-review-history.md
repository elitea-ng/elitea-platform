---
date: 2026-12-10
---
## Break-glass on SAML, reviewer queues and access review exports in Access history

**Break-glass works on SAML deployments.** When you start an approved elevation and your sign-in is too old, signing in again with SAML now renews the browser session that made the request, as OIDC and Form sign-in already did. Before, the SAML sign-in started a new session, and the start was refused there. See [Break-glass: Starting and ending](/console/break-glass#starting-and-ending).

**A reviewer role sees its review queue.** A role that holds `access.breakglass.review` but no permission to read the list of elevations now sees **Waiting for your review** on the Break-glass page and the **Elevations awaiting your review** queue on Home. The list of every elevation still needs `access.roles.view` or one of the broader permissions it narrows. See [Break-glass: In the console](/console/break-glass#in-the-console).

**Access review exports in Access history.** Each run of the access review export now appears in **Security › Access history** as an **Access review export** entry. It shows who ran the export and when, the format, each set with its row count, and the period. The **Kind** filter has the new kind. See [Access history](/console/audit-trail#access-history).
