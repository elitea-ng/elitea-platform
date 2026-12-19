---
date: 2026-12-18
---
## GitHub file listings work on large repositories

**Get files from directory** now reads only the folder you name, so a small folder lists in a repository of any size. Before, it read the whole repository's file tree first, and on a large repository (about 28,000 files) every folder failed with "invalid input". A folder that does not exist now says so.

**List files in main branch** and **List files in bot branch** read GitHub's answer as it arrives, so a large tree is no longer a failure in itself. When a branch has more than 10,000 files, they say how many it has and suggest listing a folder or using **Search code**, instead of reporting invalid input. See [Listing files in a large repository](/integrations/toolkits/github_toolkit#listing-files-in-a-large-repository).
