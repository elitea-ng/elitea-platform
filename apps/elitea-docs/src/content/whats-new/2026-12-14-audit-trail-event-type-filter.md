---
date: 2026-12-14
---
## The Audit Trail type filter comes from the platform, legacy types included

**Filter the Audit Trail by any type it holds.** The **Type** filter of **Audit Trail** now lists the event types the platform answers for the tab, so it always matches what the platform writes. On the User tab it also lists the types an earlier release stored (`socketio`, `rpc`, `llm`), marked **(legacy)**, so their rows can be found on their own. A script that asks the trail for a type it does not have now gets an error that says so, not an empty list. See [Audit trail](/console/audit-trail#review-activity).
