# Inventory: post-extraction steps scale with the graph (#3980)

**What changed.** The Inventory engine's steps after the model extraction
now take time in step with the graph's size:

- **Community detection.** The betweenness centrality that ranks a
  community's key entities (a fifth of the centroid score) was exact
  Brandes over the whole graph, `O(V·E log V)` with an `O(V²)` floor: it
  dominated the post-extraction time (over an hour on a 54k-entity graph).
  It is now exact in every connected component of up to 256 entities and
  estimated from 256 evenly spread sources in a larger one (the Brandes and
  Pich estimator, scaled to the exact value). Community statistics are
  computed in one pass over the edges instead of one pass per community.
- **Community labels.** A community whose label and summary prompts are the
  ones an earlier run asked, byte for byte, keeps that run's label and
  summary without a model call. The answers are kept in the graph metadata
  under `community_label_answers` (one entry per labelled community).
- **Relation matching.** The fuzzy match of a model's relation end against
  every entity name no longer splits each name again per reference.
- **Step timings.** The live progress (`progress`) carries `phase_seconds`,
  the seconds of each step so far; `run_ingestion` reports them too (a
  **Steps** line, and `phase_seconds` in JSON output). The quality pass is
  its own step, `quality`.

**What may differ.** Communities, labels, summaries and statistics are the
same as before on a graph whose connected parts are all 256 entities or
smaller. On a larger connected part, a community's centroids (and their
`score`) can differ from the exact computation, and so can its heuristic
label, which names the top centroids; the communities themselves (Leiden
membership) and the modularity do not change. A re-run of the same graph
gives the same result.

**Not changed.** No API, contract, configuration or migration change. A
failed or stopped run still leaves the previous graph as it was: nothing is
committed until the run completes. The extraction prompts and
`PROMPT_VERSION` are unchanged, so extraction checkpoints stay valid.

**Operators.** Nothing to do. The first run after the upgrade labels every
community once (no answers are stored yet); later runs reuse the labels of
unchanged communities.
