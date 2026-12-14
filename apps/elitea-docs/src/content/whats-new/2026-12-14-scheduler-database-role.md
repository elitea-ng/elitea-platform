---
date: 2026-12-14
---
## A database role for the scheduler, and an audit retention window only the owner can change

elitea-scheduler can now connect with a PostgreSQL role of its own, and only that role may run the audit retention sweep. The saved retention window of the admin audit trail can be changed only through the database owner connection, so the app role can neither run the sweep nor shorten how long the audit trail is kept. Deleting a user account now removes the account before it clears the person's e-mail address from the audit trail, and the database refuses to clear the address of an account that still exists. Set `postgresql.schedulerExistingSecret` in the chart to turn the scheduler's role on. See [Deploy from scratch: The scheduler's role](/deployment/from-scratch#the-schedulers-role).
