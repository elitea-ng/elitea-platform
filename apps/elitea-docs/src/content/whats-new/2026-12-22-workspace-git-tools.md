---
date: 2026-12-22
---

## Cloud workspace turns always have the git tools

A cloud workspace turn now always sees the unpacked repository: `git_status`, `git_diff` and `git_log` are offered in every turn, and the turn's undo points are git commits. Before, a turn could start without the repository and fall back to file copies, so these tools were sometimes missing. Stored workspaces are unaffected.
