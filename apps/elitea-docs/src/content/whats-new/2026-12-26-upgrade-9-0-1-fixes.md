---
date: 2026-12-26
---

## Version 9.0.1: files can be deleted after the upgrade, and the upgrade job stops exactly the platform

Upgrade directly to 9.0.1. Deleting a stored file no longer fails after the upgrade to GUIDs in a project whose GUID begins with a digit, and the server ignores `STORAGE_GUID_COPIES` on a converted database (remove the setting after the upgrade). The upgrade job finds the sandbox supervisor and stops it, so it no longer returns to the old version after five minutes. The new value `upgrade.exempt` keeps Deployments of another chart with the same release name running, and the job refuses before it stops anything when a writer pod belongs to nothing that it stops, or when a Deployment of a foreign chart with replicas would be stopped. The page "Upgrade to 9.0.0" lists the workarounds for 9.0.0.
