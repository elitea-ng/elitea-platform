---
date: 2026-12-30
---
## The upgrade opens the platform with Argo CD and KEDA

An upgrade with Argo CD now starts the servers inside the sync, in the order of the waves: elitea-main and the servers of its wave first, then the worker. Each start step waits until its Deployments carry the new image, lifts the KEDA pause and waits for ready, so a sync no longer waits for a paused ScaledObject. The open step refuses to start a Deployment of the old version and names it.

The estimate that the upgrade prints is now a range that counts the time for each project and the wait for open runs. The upgrade logs its progress every minute during the migrations and the conversion. The upgrade pods have their own `upgrade.nodeSelector`, `upgrade.tolerations` and `upgrade.priorityClassName`.
