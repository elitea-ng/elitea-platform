# Azure DevOps search needs `almsearch.dev.azure.com` on the egress allowlist (issue 2282)

**What changed.** The Azure DevOps toolkits have two new read tools, `search_code` (`ado_repos`) and
`search_work_items_by_text` (`ado_boards`). Azure DevOps serves search from its own address,
`almsearch.dev.azure.com`, not from `dev.azure.com`. The platform does not add this address to any
allowlist.

**Who is affected.** A deployment that limits the outbound addresses of the Worker and uses Azure DevOps
organizations on `dev.azure.com`. Nothing else changes: the other Azure DevOps tools keep working.

**What to do.** To use the two tools, add `almsearch.dev.azure.com` to the Worker egress allowlist (Agent
rules > Worker Egress, or the project's worker egress entries). Without it, the tools fail with an error that
names this address and says nothing was sent. Azure DevOps Server organizations need no entry. Roll the
Worker together with Main as usual.
