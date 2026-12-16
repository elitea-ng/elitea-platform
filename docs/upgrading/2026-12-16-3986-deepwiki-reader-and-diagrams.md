# DeepWiki reader: source chips, table of contents, diagram zoom (#3986, #3987)

**What changed.** The DeepWiki reader renders a page from its document model
instead of passing the raw text to the Markdown renderer:

- Code citations the engine writes (`` `Sym` (L45-L120) in `<code_source: path>` ``,
  `<code_source: path:L45-L120>`, `<document_source: …>`, and a code block whose
  first line is `# From: <code_source: …>`) render as chips. Before, they showed
  as raw text or were removed by the HTML sanitiser. A chip links to the file
  on the code host at the manifest's `commit_hash`, with the cited lines, for
  `provider_type` `github`, `gitlab`, `bitbucket` and `ado_repos`. A manifest
  without a commit, or with another provider, gets chips without links.
- Under the page title, **Relevant source files (N)** lists the distinct files
  the page cites.
- Headings carry ids (the slugs deep links already used, `?page=<id>#<slug>`),
  and each heading has a copy-link button. An **On this page** list of the H2
  and H3 headings sits beside the page from 1200 px and in a menu below that.
  It is built from heading tokens, so `#` lines inside fenced code and the
  `(Lx-Ly)` ranges and source markers of a heading never appear in it.
- Mermaid diagrams sit in a viewport with zoom (25%–400%), fit, pan and a
  fullscreen dialog; Ctrl/⌘ + wheel zooms. The diagram quick fix is unchanged.
- The edit action takes the `e` key, shows **Edited** and the time after a save, and
  a page the generation failed to write (an empty object, or a v3 manifest
  entry with `status: failed`) says so, with the entry's `error` when present.

**Not changed.** No API, contract, configuration or migration change. The
engine's output is read as before; line ranges in headings are stripped in
the reader whether or not the engine still writes them. `shared/ui/Markdown`
callers that do not pass the new `headingAnchors` prop render as before. No
new web dependency. Mobile has no DeepWiki screen; the desktop app shows the
same reader as the web app.

**Operators.** Nothing to do. For working code links, the wiki manifest needs
`repository`, `provider_type` and `commit_hash`, which the engine writes. The
end-to-end seed (`apps/elitea-web/scripts/e2e-stack.sh`) adds a commit and a
third page, `architecture/components`, to the read-only wiki.
