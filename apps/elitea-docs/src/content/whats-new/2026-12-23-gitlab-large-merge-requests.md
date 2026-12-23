---
date: 2026-12-23
---

## GitLab: agents are told when the changes of a merge request are incomplete

**Get PR changes** in the GitLab toolkits now says when GitLab left files or diff text out of its answer. It then reads the files page by page, up to 1,000, and puts a note before them with the number of files, what is missing and the `offset` for the next part. New optional arguments help with large merge requests: `paths_only`, `max_files`, `offset`, `name_filter` and `change_types`. A merge request that GitLab sends whole reads as before. See [GitLab toolkit](/integrations/toolkits/gitlab_toolkit#large-merge-requests).
