---
date: 2026-12-25
order: 30
---

## A new installation that is stopped half way carries on

When the first start of a new installation is stopped after its migrations and before the end of its conversion (a node drain, a killed pod, a repeated deploy), the next start finishes the installation. Before, it took the half-made database for an older installation and began the upgrade with a maintenance window. The job now marks an empty database before the first migration, so the two cases are told apart. A database of an older release is never taken for a new one.
