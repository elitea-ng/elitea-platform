---
date: 2026-12-29
---
## The upgrade to GUIDs checks a database with many projects and runs in seconds

On a deployment with about 1,000 projects and tens of thousands of runs, step A1 of the upgrade stopped after ten minutes with the text "context deadline exceeded" and refused the upgrade, before anything was changed. The check of the numbers that name no object read the project of every run again for every row; it now reads it once, and the whole check takes seconds. A check of the running database that runs out of time or loses its connection is no longer a refusal: it is shown as **not proven**, with its name and its time, and asked again on the copy. Each check has its own time, so a slow one cannot take the time of the secrets and vaults checks.
