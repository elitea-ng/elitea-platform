---
date: 2026-12-15
---
## GitHub App credentials work for GitHub tools and cloud push

A `github` credential made of a GitHub App id and private key now works for every GitHub tool, for indexing, and for pushing a cloud workspace's changes to a new branch. Before, it passed Test connection and then every real request was refused. The platform mints a short-lived token limited to the toolkit's repository, and Test connection also checks that the App is installed on it. See [GitHub](/integrations/toolkits/github_toolkit#use-a-github-app-instead-of-a-personal-token).
