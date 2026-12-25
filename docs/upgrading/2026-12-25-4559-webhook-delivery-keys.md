# Delivery keys that last as long as the secret (#4559, ADR-0069)

**What changed.** The replay set of an inbound webhook can keep a delivery key for as long as the secret of the webhook is valid, not for 72 hours.
It does so for a webhook that is allowed to run tools without asking (the grant of a later change). No webhook has this now, so nothing is kept longer after this change alone.

**Who is affected.** Nobody on upgrade. A webhook that later gets such a grant keeps one small row for each signed delivery until its secret changes, so a very busy webhook uses more rows in the replay table. A rotation, a regeneration and a revoke end the rows.

**What to do.** Nothing. The database change is tenant migration 0279. It adds one column to `inbound_webhooks`, one column to `pipeline_trigger_deliveries`, and the tables of the grant, its counters and the project switch (all empty), and shared migration 0441 (two columns on the approval ledger). They run with the other migrations. The id columns take the type that the ids have in your database at that time, so it is safe before and after the switch to GUIDs.
