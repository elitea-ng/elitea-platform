---
date: 2026-12-27
---

## The upgrade job accepts an upgrade that also switches off DeepWiki, Inventory, the worker or PgBouncer

The check before the upgrade took these parts for Deployments of another chart when the same upgrade switched them off, and refused to start. They are now stopped like every other part of the platform. In 9.0.1, scale such a part to 0 before the upgrade, or switch it off in a later step.
