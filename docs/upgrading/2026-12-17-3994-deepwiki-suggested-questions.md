# DeepWiki manifests carry each page's planner id and suggested questions (#3994 L5)

**What changed.** A generation writes these additions into the version-3
manifest. Every addition is optional for a reader:

- `pages[].page_id`: the planner's id of the page (`"{section}#{page}"`).
  The README has none.
- `pages[].suggested_questions`: up to three questions for the page. The
  engine writes them from what the planner asked the page to cover: the
  `retrieval_query` when it is already a question, the `content_focus`, and
  the first target symbol. No model call is made. A failed page has none.
- `plan_key`: the key of this version's planner structure,
  `{wiki_id}/versions/{wiki_version_id}/wiki_plan.json`. This is a new
  artifact, uploaded with the pages and removed with its version. It is null
  for a run that kept no plan. Regenerating one page reads it (see the
  `generate_page` note).

The reader's **Ask about this page** box (the chat panel, #4023) offers the
page's suggested questions in place of questions built from its H2 headings,
which remain the fallback for a page without them. One click opens the chat
about the page with the question.

**Existing wikis.** A wiki generated before this change has no questions and no
plan; its pages keep the heading-based questions. Generate the wiki again to get
them.

**Not changed.** The manifest stays `schema_version` 3. Readers of the earlier
entry shape are unaffected. No `api/v2.yaml` change. Mobile has no DeepWiki
screen. The desktop app wraps the web build.
