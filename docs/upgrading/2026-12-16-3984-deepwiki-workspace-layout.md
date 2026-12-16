# DeepWiki workspace layout and page links (#3983, #3984)

**What changed.** The DeepWiki screen (`/deepwiki` and `/deepwiki/<toolkit>`)
has a new layout: a page header with the wiki's repository, branch, commit,
generation time and page count; a **Version** picker that lists every
generation of the wiki (it selects the manifest: commit, time and page list;
page text is the latest generation's until versioned page keys land in
issue 3985); a page tree with section and page titles; and a reader
with previous and next links. Toolkit settings open in a side drawer from the
header's **⋮** menu, as do **Copy link** and **Delete wiki**. Delete removes
every object under the wiki id, so every version, and its dialog now says so.

The open page is now in the URL: `?page=<id>`, where the id is the page's
path under `wiki_pages/` without `.md` (for example
`?page=architecture/router`), and a heading slug may follow as `#<slug>`.
Links without `page` open the first page as before.

Page and section titles come from the generation's structure file
(`<wiki_id>/analysis/wiki_structure_<timestamp>.json`) when it is in the
artifact bucket, and from the file names otherwise. Commit-pinned source links
are built from the manifest's `repository`, `provider_type` and `commit_hash`;
a manifest without a commit gets no source links.

**Not changed.** No API, contract, configuration or migration change. The
engine's manifest and artifacts are read as before; nothing new is written.
Mobile has no DeepWiki screen. The desktop app shows the same layout as the
web app.

**Operators.** Nothing to do. End-to-end and visual tests that clicked the
old header buttons for settings or delete now open the **⋮** menu first
(`wiki-header-menu`), and the generation panel opens from **Generate**
(`wiki-generate-toggle`) once a wiki exists.
