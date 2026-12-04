---
date: 2026-12-04
---
## A deleted project's security signals are deleted with it

When you delete a project, its security signals no longer wait for the full signal retention. On its next pass the signal retention routine deletes the project's whole signal partition, including its newest signals, with its coalescing windows, rule counters, reviews and notice references. Other projects and the platform partition are never touched. A legal hold wins: a project hold keeps the whole partition, an agent or user hold keeps the epochs it pins, and what was held goes after the release. A project created again with the same id is not touched. See [Epochs and retention of the ledger](/admin/enterprise-controls/audit-evidence-and-retention#epochs-and-retention-of-the-ledger).
