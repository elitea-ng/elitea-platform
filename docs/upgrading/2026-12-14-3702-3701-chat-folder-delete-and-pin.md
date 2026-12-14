# API: chat folder delete unfiles its chats; a folder's pin is stored (#3702, #3701)

**What changed.** No migration and no contract change (the chat folder routes
under `/api/v2/elitea_core/folder/prompt_lib/{project_id}` are not in
`v2.yaml`).

- `DELETE …/folder/prompt_lib/{project_id}/{folder_id}` of a folder that holds
  conversations answers `204` and sets `folder_id` to null on every
  conversation filed under it, in the same transaction, as the legacy runtime
  did. It used to answer `500` and keep the folder. The conversations are not
  deleted and their `updated_at` is not changed. A folder id that is not a
  number now answers `404` instead of `500`. A delete that the database still
  refuses answers `409`.
- `PATCH …/folder/prompt_lib/{project_id}/{folder_id}` with `{"is_pinned": true|false}`
  stores the pin in the folder's `meta.is_pinned` and keeps the other `meta`
  keys. A non-boolean `is_pinned` answers `400`. Before, the key was ignored
  and the answer was `200`.
- Folder answers (the folder list, the grouped listing's `folders[]`, create
  and update) carry the folder's `meta` object.

**Action.** None. Pins set before this release were never stored and are not
restored.
