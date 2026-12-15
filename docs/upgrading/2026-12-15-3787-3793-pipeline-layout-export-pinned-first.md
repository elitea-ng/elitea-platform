# Pipeline layout in export and import, pinned items first in the list (#3787, #3793)

**What changed.**

- The agents and pipelines list (`GET /elitea_core/applications/prompt_lib/{project_id}`) puts the
  calling user's pinned entities first, before the requested sort. Other members' pins do not
  affect the caller. The response shape is unchanged; clients that re-sorted or relied on the
  plain sort order will see pinned items at the head of each page.
- The export (`GET /elitea_core/export_import/prompt_lib/{project_id}/{id}`, JSON and `format=md`)
  now writes `pipeline_settings` on a version that has a layout. A version with an empty layout
  has no such key, as before.
- Import and fork store `pipeline_settings` from the file (an object; other types are reported as
  an import error for that version). Before, both wrote `{}`.

**What operators do.** Nothing. There is no migration and no setting.
