---
date: 2026-12-07
---
## Deleting a user removes their email from the Audit Trail history

Deleting a user account now also removes the person's email address from older Audit Trail rows, including rows where the person was the target. The rows stay, naming the person by id, and **Verify integrity** still passes: it counts the erased rows separately, because their content can no longer be recomputed. An active legal hold on the person keeps the address until the hold is released. See [Erasure of a deleted person's e-mail](/console/enterprise-controls/audit-evidence-and-retention#erasure-of-a-deleted-persons-e-mail).
