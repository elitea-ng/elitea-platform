---
date: 2026-12-23
---

## Confluence: pick the space of a call

Eight Confluence tools (delete page, get page id by title, get pages with label, list pages with label, search by title, search pages, site search and update page by title) now take an optional **space**. A toolkit that has a space keeps its calls in it, and a call that names another space is refused. A toolkit without a space uses the space the call names. **Delete page** by title and **Update page by title** used to search every space when the toolkit had none; they now need a space (from the toolkit or the call) and say so when they have none. The label tools now stay in that space too. See [Confluence toolkit](/integrations/toolkits/confluence_toolkit#choosing-the-space-of-a-call).
