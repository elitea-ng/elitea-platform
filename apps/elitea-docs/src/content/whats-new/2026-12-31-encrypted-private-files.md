---
date: 2026-12-31
---
## Private files can be encrypted, with a key for each project

An administrator can switch on encryption of private files (`ELITEA_OBJECT_ENCRYPTION`, off by default). New attachments, artifacts, wiki and graph files, code debug files and project backups are then encrypted before they reach the bucket, each project with its own key. Files written before stay readable. A key that is wrong or missing gives a clear error and never a damaged or empty file. Deleting a project now also removes the files of the project that no bucket names, such as pictures and run files.
