# DeepWiki keeps each version's pages, and the newest five versions (#3985)

**What changed.** Each wiki generation now writes its pages under its own
version, so an older version opens the pages it was generated with:

| Object | Before | Now |
|---|---|---|
| Manifest | `{wiki_id}/wiki_manifest_{wiki_version_id}.json` | unchanged |
| Pages, README included | `{wiki_id}/wiki_pages/{section}/{page}.md`, overwritten by every run | `{wiki_id}/versions/{wiki_version_id}/wiki_pages/{section}/{page}.md` |
| Structure | `{wiki_id}/analysis/wiki_structure_{timestamp}.json` | unchanged |

The manifest is `schema_version` 3. It keeps every version-2 field. Each
`pages[]` entry is now an object instead of a key string: `key` (the full
object key), `kind` (`index` for the README, `page` otherwise), `title`,
`section` (folder slug), `section_title`, `order`, `status` (`ok` or
`failed`), `error` (failed pages only) and `key_files`. Two keys follow the
version-2 keys: `sections` (slug, title, order) and `failed_pages`
(`page_id`, `title`, `key`, `status`, `error`).

**Retention.** After the sub-application host uploads a new version and every
object of it lands, it keeps the five newest versions of that wiki and deletes
the older ones: their manifests first, then their `versions/{id}/` objects,
in delete batches of at most 1000 keys (the artifact route's limit; a large
`delete_wiki` is batched the same way). The version just written is never
deleted. A prune that fails is logged by the
host (`pruning older wiki versions failed`) and does not fail the generation;
the next generation retries it. If an upload is incomplete, no older version
is deleted.

**Existing wikis keep working.** A version-2 manifest still lists the
unversioned `{wiki_id}/wiki_pages/...` keys, and every reader (the wiki
browser, page edits, pages attached to a chat question, `delete_wiki`) accepts
both forms. All version-2 manifests of a wiki share those unversioned pages,
which hold the text of the last generation before this change. A version-2
manifest is kept until the wiki holds five version-3 versions; the next
generation after that removes the version-2 manifests. A wiki's history is
therefore not cut to five on its first generation after the upgrade. Pruning
removes only the manifest. The unversioned pages stay until the wiki is
deleted. Because those pages are shared, saving an edit to a version-2 version
changes the text every version-2 version shows, as before this change; an edit
to a version-3 version writes under its own `versions/{id}/` folder and changes
no other version.

**Listing.** The web app follows the artifact listing's `next_cursor` to the
end. Five versions per wiki pass the route's 1000-key page easily, and a
listing cut at the first page hid wikis and left objects behind on delete.
Failed pages are not offered as context for a chat question, and the picker
labels pages with their manifest titles.

**Generation progress.** The engine sends page counts on the invocation's
existing event stream. Each event is a progress line holding
`{"event": "page_progress", "data": {"pages_total", "pages_done",
"pages_failed", "page_title"}}`, the same form as `todo_update`. The web app
shows "x of y pages". Other clients see one more progress line per page.

**Operators.** No configuration, migration or API contract change. Bucket
tooling that reads pages from `{wiki_id}/wiki_pages/` must read the page keys
from the manifest instead. A wiki's storage now grows with up to five copies
of its pages.
