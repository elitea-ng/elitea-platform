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
the older ones: their manifests first, then their `versions/{id}/` objects.
The version just written is never deleted. A prune that fails is logged by the
host (`pruning older wiki versions failed`) and does not fail the generation;
the next generation retries it. If an upload is incomplete, no older version
is deleted.

**Existing wikis keep working.** A version-2 manifest still lists the
unversioned `{wiki_id}/wiki_pages/...` keys, and every reader (the wiki
browser, page edits, pages attached to a chat question, `delete_wiki`) accepts
both forms. All version-2 manifests of a wiki share those unversioned pages,
which hold the text of the last generation before this change. A version-2
manifest counts as a version for retention, so it is pruned once five newer
versions exist. Pruning removes only the manifest. The unversioned pages stay
until the wiki is deleted.

**Generation progress.** The engine sends page counts on the invocation's
existing event stream. Each event is a progress line holding
`{"event": "page_progress", "data": {"pages_total", "pages_done",
"pages_failed", "page_title"}}`, the same form as `todo_update`. The web app
shows "x of y pages". Other clients see one more progress line per page.

**Operators.** No configuration, migration or API contract change. Bucket
tooling that reads pages from `{wiki_id}/wiki_pages/` must read the page keys
from the manifest instead. A wiki's storage now grows with up to five copies
of its pages.
