---
date: 2026-12-25
order: 31
---

## The upgrade reads the settings before it stops the platform

A public project setting that is no project, two names of it that disagree, or database roles that contradict their URLs now stop the upgrade to GUIDs at the first probe, before maintenance mode, the stop of the servers and the copy of the databases. Before, the job found them inside the maintenance window and returned the platform by itself, so the window was open for nothing. The page "What the GUID upgrade does" lists the checks that run before the window and the ones that need the copy.
