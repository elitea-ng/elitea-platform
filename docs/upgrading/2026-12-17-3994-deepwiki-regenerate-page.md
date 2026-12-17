# DeepWiki regenerates one page of the newest version: `generate_page` (#3994 L7)

**What changed.** A new engine tool, `generate_page`, writes one page of a
wiki's newest version again. This is for a page that failed or that a reader
judges stale. The reader shows it as **Regenerate this page**, and its progress
shows in the generation card.

1. **The host** (`elitea-subapp-host`, `run/pageregen.go`) checks three things.
   The page key must name the toolkit's own wiki. The version must be the
   wiki's newest (an older version is refused). The page must be listed in that
   version's manifest. The host then reads the version's `plan_key`, its
   `commit_hash` and the repository overview, and hands them to the engine.
2. **The engine** runs in the worker child, as a generation does. It fetches the
   repository at the version's commit, runs Phase 1 (parse) and reads the
   index's cluster columns. It then drafts the page with the generation's
   prompt and model.
3. **The index.** The page's heading sections replace the page's live sections
   in one transaction. The transaction holds the wiki's publish lock, the lock
   that a publish and a deletion take, and it runs only while the index still
   holds that version. The new section vectors are written into the wiki's
   active vector generation. A failure here is reported in band. The page still
   lands, and its sections are searched by keyword until the next generation.
4. **The upload.** The page is written under its own key. Then, holding the
   wiki's manifest key for the fleet, the host reads the manifest again,
   updates only that page's entry and writes it back. The entry changes are:
   `status`, `suggested_questions`, its `error` removed, and the page removed
   from `failed_pages`. The key is a session advisory lock in the host's
   invocation database. A single replica without that database uses an
   in-process lock. Two page regenerations of one wiki therefore never overwrite
   each other's entry.

**Slots.** `generate_page` takes a generation slot while it runs. It clones,
parses and calls the model. `GET /deepwiki/slots` counts it.

**Deletion.** Deleting a wiki (or its project) stops that wiki's running page
regenerations before anything is deleted, as it stops its generations.

**Limits.**

- A version generated before this release keeps no plan, so its pages cannot be
  regenerated. A wiki generated from an artifact folder cannot regenerate one
  page. For both, the reader shows the control disabled, with the reason.
  Generate the wiki again.
- The page's retrieval context is rebuilt from Phase 1 and the version's
  cluster columns. The Phase 2 edges are not recomputed for one page.

**Migration.** None. The rows are migration `0011`'s `wiki_sections`. (#4066's
section re-index takes `0012`. This change needs no migration, so it does not
claim `0013`.)

**Not changed.** No `api/v2.yaml` change and no new internal HTTP. Mobile has no
DeepWiki screen. The desktop app wraps the web build.
