---
date: 2026-12-04
---
## Deleting an account erases the person's security signals

Deleting an account from the admin **Users** page now erases the person's security signals in the same step: their surrogate mapping is deleted, so their signals resolve to nobody, and their clear client addresses are cleared (once signal reviews ship, the triage notes on their signals are cleared too and their reviewer id becomes their surrogate). The signal chain still verifies. If the erasure fails, the account is not deleted. A legal hold on the person wins: the mapping is kept, pending erasure, and serves only that hold, and the person's addresses stay with the held signals until the release; the next retention pass after the last release finishes the erasure. Deactivating an account through SCIM or removing a person from a project erases nothing. See [Erasure of a deleted person's signals](/console/enterprise-controls/audit-evidence-and-retention#erasure-of-a-deleted-persons-signals).
