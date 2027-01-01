---
date: 2026-12-31
---
## Private files can be encrypted, with a key for each project

An administrator can switch on encryption of private files (`ELITEA_OBJECT_ENCRYPTION`, off by default). New attachments, artifacts, wiki and graph files, code debug files and project backups are then encrypted before they reach the bucket, each project with its own key. Files written before stay readable. A key that is wrong or missing gives a clear error and never a damaged or empty file. Deleting a project now also removes the files of the project that no bucket names, such as pictures and run files. A private file is uploaded through Elitea, not straight to the bucket, while encryption is on; an app that asks for an upload in parts is told so and sends the whole file instead. Deleting a project destroys its key as the last step, after its files are removed, and a project under a legal hold is not deleted until the hold is released. The security posture page shows buckets that people made under names the platform now keeps for itself, and whether encryption is on.
