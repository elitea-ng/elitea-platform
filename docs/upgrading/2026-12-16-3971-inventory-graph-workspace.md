# Inventory graph canvas, paged Entities tab and Ask model choice (#3971, #3972, #4001)

**What changed.** The Inventory workspace (`/inventory/<toolkit>`) has four
tabs: **Graph**, **Entities**, **Sources** and **Statistics**. It opens on
**Graph** when the graph holds entities and on **Sources** when it is empty;
a `tab` in the URL wins.

- **Graph** is a canvas (Cytoscape.js with the fcose layout): nodes shaped by
  type and coloured by layer, expanded hop by hop. The four layers with the
  most entities (from `get_stats`) take four theme colours: the first four
  distinct of the brand's primary, signal, success, warning and danger roles,
  so a rebranded build colours them with its own palette (checked for
  contrast in light and dark for the default brand); further layers are
  drawn hollow as "other layers".
  It reads `get_subgraph` and `get_entities_by_ids`, at most 500 nodes by
  default and 2,000 at most. Beside it, an inspector with **Details**,
  **Filters** and **Nodes**; the Nodes list is the canvas's text alternative
  and keyboard path.
- **Entities** is the paged list that the Graph tab used to be: offset paging
  with the engine's totals, sort by name, type or edges, and facet counts.
- The view is in the URL: `tab`, `q`, `type`, `layer`, `source`, `sort`,
  `page`, `size`, `entity`, `seed`, `depth` and `limit`. Links without them
  open as before, except that the default tab is now **Graph** on a non-empty
  graph.
- **Ask** has a model picker: **Default** (the toolkit's model, sending no
  `llm_model`) or any model in the project's catalogue (sent as `llm_model`).
  Each question carries the conversation so far as `history` (the last 10
  messages). The panel docks beside the workspace on a wide screen.
- Ask no longer polls after its panel is closed mid-run (#4001).
- The Entities list applies a type and a layer together: with both set it
  reads `search_graph` (empty query, both filters) instead of a listing tool
  that filters by one facet only.
- Table paginations keep their previous and next arrows in one row: the
  theme's `MuiTablePagination` actions slot is now a flex row (the arrows
  stacked because the theme's icon buttons are block level). This also
  affects the analytics tables' pagination.

**Bundle.** Two new runtime dependencies, both MIT: `cytoscape` 3.35.1 and
`cytoscape-fcose` 2.2.0 (with its dependencies `cose-base` and
`layout-base`). They load only when the Graph tab first draws, in their own
chunks (about 140 KB and 33 KB gzip); the initial bundle does not change.

**Not changed.** No API, contract, configuration or migration change. The
engine tools, `investigate`'s `history` and `llm_model` arguments and the
"Model not available" refusal are those already released. Mobile has no
Inventory screen. The desktop app shows the same workspace as the web app.

**Operators.** Nothing to do. End-to-end tests that read the entity list on
the **Graph** tab now open **Entities** (`?tab=entities`); a row's id is in
`data-row-key` (it was `data-entity-id`). Visual baselines of the Inventory
screens change.
