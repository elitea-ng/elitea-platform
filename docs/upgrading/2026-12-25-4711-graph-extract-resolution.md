# Entity resolution in graph-extract (#4711)

- **What changed.** `libs/rust/graph-extract` can now merge the entities that many chunks name: first by normalised name
  and type, then by embedding similarity above a threshold. A merged entity keeps the chunks and documents it was read
  from. Nothing calls it yet, so no index, API or stored data changes.
- **What to do.** Nothing. No migration, no setting.
