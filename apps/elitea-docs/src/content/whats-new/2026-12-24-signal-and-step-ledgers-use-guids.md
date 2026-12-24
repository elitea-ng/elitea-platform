---
date: 2026-12-24
---

## Security signals and run steps record GUIDs

The security signal ledger and the run step ledger now write the project and the agent as GUIDs. The old rows are not changed and still verify. The upgrade closes each old signal chain with a record that holds its last hash, and the chain of the project's GUID starts from that hash. A verification or an evidence export over both reads old and new rows in one pass. Signals for the platform use the all-zero GUID as their chain name.

Signals that name an agent by an old number have no GUID for it. The agent filters, the top agents list and the agent legal holds find new rows only. The SIEM export of signals uses schema version 2: every id is GUID text.

Nothing needs to be done by the operator. Deleting a project removes its old signal chain too.
