---
date: 2026-12-25
---
## Agents and pipelines as files in Git

The `elitea` command line can now keep agents and pipelines as files. `elitea agents export` writes one file per agent or pipeline, `validate` and `diff` check the files against the deployment without writing anything, and `apply` writes them back as drafts. An apply never publishes, never changes a published version, an existing toolkit, the risk tier, the owner or a tag, and never carries a credential. It refuses a version that a webhook, a schedule or a trigger that is not revoked runs (also through an agent that attaches it), unless you allow it for an agent at the low risk tier. Plans never show a variable value or text that looks like a credential, and an apply needs the same permissions as the editor for each write. Releasing a draft stays a person's decision. A pipeline can sign in with a personal access token in `ELITEA_API_KEY`. See [Agents and pipelines in Git](/how-tos/agents-pipelines/agents-in-git). The routes behind it are `agent_file_plan` and `agent_file_apply`; see [Agent file format](/reference/agent-file-format).
