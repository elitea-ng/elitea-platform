# Azure DevOps toolkit: pull requests with more than 100 changed files (#4536)

**What changed.** The `list_pull_request_files` tool of the Azure DevOps repositories toolkit now reads every page of a pull request's changes, up to 5,000 files. Before, it asked for the changes without a page size, so Azure DevOps answered with the first 100 and the tool did not say that files were missing. A pull request of up to 100 files, called with only `pull_request_id`, answers the same list of `{path, diff}` as before. A larger pull request, or a call with the new optional arguments `paths_only`, `max_files`, `offset`, `name_filter` or `change_types`, answers an object with `total_files`, `total_is_lower_bound`, `matching_files`, `returned`, `next_offset`, `notes` and `files`.

**Who is affected.** Authors of agents and pipelines that call this tool on pull requests with more than 100 files, and whose prompts or pipeline steps parse its answer as a list. The tool now makes more requests to Azure DevOps for such pull requests (one request per 2,000 changes).

**What to do.** Nothing for pull requests of up to 100 files. If a step parses the answer for large pull requests, accept the object form and read `files`. No migration, setting or client update is needed.
