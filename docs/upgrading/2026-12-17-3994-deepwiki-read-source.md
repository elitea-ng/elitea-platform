# DeepWiki reads a cited file at the wiki's commit: `read_source` and the code peek (#3994 L1)

**What changed.** The DeepWiki engine serves a new tool, `read_source`. It
reads lines of one repository file at the commit a wiki was generated from,
when it is called, with the repository toolkit's credential, and stores
nothing. The repository is fetched **at that commit, by its id**, at depth 1,
into a scratch directory that is removed when the call ends. The branch head
is not used, so the lines match the wiki after the branch has moved.

- **Arguments:** `path` (a citation form such as `src/app.py:L12-L30` carries
  its range), `start_line`, `end_line`, `context_lines` (0 to 200), and
  `commit_hash`. Without `commit_hash`, the engine uses the commit its index
  records for the wiki.
- **Result:** a `message` object holds the numbered lines inside the
  untrusted-content envelope, which an agent reads. A `source_file` object holds
  the same lines as JSON, which the web reader's code peek reads.
- **Toolkits:** the descriptor (`legacy-v1`) declares `read_source` on `Wikis`
  and on `wikis_query`. For agents, it is a read-only tool of `wikis_query`.
  It keeps the repository credential expansion (it is not one of the
  credential-free index reads of #4069), so a governed run (enterprise
  credential profile, ADR-0039 A1.6) is refused it, and `generate_page`.
- **Reader:** a code citation chip opens a side panel instead of a new tab. The
  panel shows the cited range highlighted, the 20 lines around it on request,
  **Open on code host** and **Copy**. A modified click (`Ctrl` or `⌘`) still
  opens the code host.

**One reader, shared.** The file-reading rules are now in
`libs/rust/repo-ingest` (`read` module), and Inventory Ask (#3974) uses the
same module: path containment, no link (on the file or on any folder above it),
text only, and byte bounds. Inventory's behaviour is unchanged, except that a
path through a linked folder is now refused when it is read.

**Pinned clones.** `elitea-repo-ingest` can now fetch one commit by its full id
(`CloneTarget::at_commit`). The code host must serve a fetch by commit id. The
four supported hosts do this for any reachable commit. A commit that was
force-pushed away cannot be read, and the error says so.

**Operators.** Nothing to configure. The fetch uses the git allowlist, the
clone limits and the scratch path that a generation uses
(`ELITEA_DEEPWIKI_GIT_ALLOWLIST`, `ELITEA_DEEPWIKI_SCRATCH_PATH`, and the
`ELITEA_DEEPWIKI_MAX_*` limits). Each engine process keeps the checkout of a
pinned commit, per project, repository and commit, under
`{scratch}/peek-cache` for about 10 minutes. Peeks of the same commit, including
concurrent ones, share one fetch. The cache holds at most 2 GiB of checked-out
files, and the oldest checkouts go first. It is emptied when the engine starts,
and an expired checkout is removed. A branch-head read, used when no full commit
is known, is fetched for each call and removed afterwards.

**Not changed.** No `api/v2.yaml` change, no migration, no new internal HTTP.
Mobile has no DeepWiki screen. The desktop app wraps the web build.
