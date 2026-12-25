# New shared Rust crate graph-extract (#2865)

- **What changed.** `libs/rust/graph-extract` is a new library for extracting a graph from text: the JSON repair and the
  ask-until-it-parses loop that the Inventory engine had, now shared, and new code that reads entities, relations and
  claims from a chunk. The Inventory engine takes its JSON repair and ask loop
  from the crate. Its prompts, its answers and its stored graphs do not change.
- **What to do.** Nothing. No migration, no setting, no new service.
