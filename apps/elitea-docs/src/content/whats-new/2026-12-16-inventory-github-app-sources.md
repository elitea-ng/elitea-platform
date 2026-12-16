---
date: 2026-12-16
---
## Inventory can ingest a repository through a GitHub App

A GitHub source toolkit whose credential is a GitHub App can now be ingested by Inventory. Before, the run was refused and asked for a token. Each clone uses a short-lived token that can read only the source repository. The App needs only Contents (read) and Metadata (read). If the App is not installed on the repository, or lacks the permission, the error says which. See [Inventory](/integrations/apps/inventory#github-app-sources).
