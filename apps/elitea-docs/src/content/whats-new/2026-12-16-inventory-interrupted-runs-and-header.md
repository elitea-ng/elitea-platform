---
date: 2026-12-16
---
## Inventory: interrupted runs no longer block ingestion, and the workspace names its inventory

If an ingestion run was cut off, for example by an engine restart, its source used to stay **Ingesting…** forever. The Sources tab also said a run was active and turned off **Run ingestion**. Now such a source shows **Error** with an "Interrupted" message, and you can run ingestion again. The Inventory workspace also shows the toolkit's name and description above its tabs, with a one-line summary: sources, entities, relations and the last completed run. An empty inventory says what to do first. See [Inventory](/integrations/apps/inventory#the-inventory-workspace).
