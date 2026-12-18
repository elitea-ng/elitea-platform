---
date: 2026-12-18
---
## GitHub App credentials work for cloud workspaces and other repositories

A GitHub toolkit whose credential is a GitHub App can now start a cloud workspace: the repository is copied with a short-lived token for that repository only. A tool call that names another repository now gets a token for the repository it names, and is refused with a clear message when the App is not installed there. So an App reaches exactly the repositories it is installed on. See [GitHub](/integrations/toolkits/github_toolkit#use-a-github-app-instead-of-a-personal-token).
