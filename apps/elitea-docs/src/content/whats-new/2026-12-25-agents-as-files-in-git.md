---
date: 2026-12-25
---
## Agents and pipelines as files in Git

The `elitea` command line can now keep agents and pipelines as files. `elitea agents export` writes one file per agent or pipeline, `validate` and `diff` check the files against the deployment without writing anything, and `apply` writes them back as drafts. Releasing a draft stays a person's decision. A pipeline can sign in with a personal access token in `ELITEA_API_KEY`. See [Agents and pipelines in Git](/how-tos/agents-pipelines/agents-in-git).
