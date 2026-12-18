# GitHub toolkit: draft pull requests, an always-draft setting, and CI feedback reads (issues 3870, 3871)

**What changed.**

- `create_pull_request` takes an optional `draft` boolean. With `true` the pull request is opened as a
  draft. Without it the request GitHub receives is unchanged.
- A new GitHub toolkit setting, `always_draft_pull_requests` (default off), makes every pull request the
  toolkit opens a draft, whatever the call asks for. With it on, `create_pull_request` opens a draft even
  when `draft: false` is passed, and its answer says that the setting made it one. The setting also covers
  the cloud workspace's `open_pull_request` when it opens through a bound GitHub toolkit, and that answer says
  so too. Saving a GitHub toolkit whose setting is present but not a boolean is refused with a field error
  (`toolkit.always_draft_invalid`). A stored value that is not a boolean (written before this check, or
  outside the API) never invalidates the toolkit: the Worker treats anything but `false` as on, so it fails
  safe to drafts, and indexing and Inventory keep working. If the repository does not offer draft pull
  requests (a private repository on some plans), GitHub refuses each one, and the answer names the setting to
  turn off.
- Four new read-only tools (category `read`): `get_check_runs_for_ref`, `get_combined_status_for_ref`,
  `list_pull_request_reviews` and `list_pull_request_review_comments`. Each reads one page of up to 100
  entries. They are not SDK tools; the catalogue lists them, and the `draft` argument, from the Rust
  worker's own document.
- The toolkit editor shows the new setting on the GitHub form, and the new tools and the `draft` argument in
  the tool picker and the test pane.

**Who is affected.** Operators who run the GitHub toolkit with a GitHub App. The new read tools call the
Checks and Commit statuses APIs. An App installation that lacks **Checks: read** or **Commit statuses: read**
gets a permission error from those two tools; the other tools are not affected. Saved toolkits and agents
keep working: the setting is off unless someone turns it on, and no tool changed its name or required
arguments. A GitHub toolkit saved with no tools selected means every tool the Worker serves, so after the
upgrade its agents are offered the four new read tools too.

**What to do.** If agents should read CI results through a GitHub App, grant the App **Checks: read** and
**Commit statuses: read**, then accept the new permissions on each installation (GitHub asks the
installation's owner to approve the change). **Pull requests: read** is already part of the documented App
permissions. Roll the Worker together with Main as usual.
