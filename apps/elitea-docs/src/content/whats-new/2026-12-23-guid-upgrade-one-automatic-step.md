---
date: 2026-12-23
---

## One automatic upgrade moves a deployment to GUIDs

An existing deployment now moves from numeric ids to GUIDs with the normal upgrade of its platform: `helm upgrade`, an Argo CD sync or `compose up -d`. There is no preparation release, no snapshot to take and no file to name. The job converts a copy of the database and swaps the names when every check passed. If a check fails before the swap, the old servers start again by themselves. The platform is down during the window, and the job prints an estimate before it stops anything. A fresh install is not affected. See [What the GUID upgrade does and how to read its log](/deployment/guid-upgrade) for the rights, the disk, the `--timeout` and the exit codes, and read the upgrade note for what outside systems must change.
