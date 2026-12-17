# Inventory: post-extraction steps scale with the graph (#3980)

**What changed.** The Inventory engine's steps after the model extraction
now take time in step with the graph's size:

- **Community detection.** The betweenness centrality that ranks a
  community's key entities (a fifth of the centroid score) was exact
  Brandes over the whole graph, `O(V·E log V)` with an `O(V²)` floor: it
  dominated the post-extraction time (over an hour on a 54k-entity graph).
  It is now exact in every connected component of up to 256 entities and
  estimated from 256 sources in a larger one (the Brandes and Pich
  estimator, scaled to the exact value). The sources are the vertices with
  the lowest stable hash (FNV-1a) of their entity id, so a run that adds
  entities keeps most of them. Community statistics are
  computed in one pass over the edges instead of one pass per community.
- **Community labels.** A community whose label and summary prompts are the
  ones an earlier run asked, byte for byte, with the same model, keeps that
  run's label and summary without a model call. The answers are kept in the graph metadata
  under `community_label_answers` (one entry per labelled community).
- **Relation matching.** The fuzzy match of a model's relation end against
  every entity name no longer splits each name again per reference.
- **Step timings.** The live progress (`progress`) carries `phase_seconds`,
  the seconds of each step so far; `run_ingestion` reports them too (a
  **Steps** line, and `phase_seconds` in JSON output). The quality pass is
  its own step, `quality`.

- **Document extraction density** (owner-approved). Prose documents
  (`.md`, `.mdx`, `.markdown`, `.rst`, `.txt`, `.adoc`, `.org`, and the PDF,
  Office and e-mail formats read out as text) are cut into chunks of up to
  4,000 characters instead of 1,000, and each chunk is numbered whole in the
  prompt (no 200-line cut). Code and structured files (JSON, YAML, SQL, HTML,
  CSV, …) keep 1,000-character chunks and the unchanged prompt. A prose chunk's entity prompt
  adds rules (`extract::PROSE_ENTITY_RULES`): at most 10 significant
  entities per chunk, no headings, section titles or generic terms. The
  facts pass is unchanged. On the demo set (55 ADRs, ~41k characters each)
  this is ~11 chunks per document instead of ~42, so about a quarter of the
  extraction calls, and far fewer entities per document. Estimates and the
  20,000-chunk confirmation threshold count the new, larger chunks.

**What may differ.** Communities, labels, summaries and statistics are the
same as before on a graph whose connected parts are all 256 entities or
smaller. On a larger connected part, a community's centroids (and their
`score`) can differ from the exact computation, and so can its heuristic
label, which names the top centroids; the communities themselves (Leiden
membership) and the modularity do not change. A re-run of the same graph
gives the same result.

**Not changed.** No API, contract, configuration or migration change. A
failed or stopped run still leaves the previous graph as it was: nothing is
committed until the run completes.

**Checkpoints are invalidated, on purpose.** `extract::PROMPT_VERSION` is
now `2` (and `EXTRACTION_SHA256` moved with the chunking and the prompt).
Extraction checkpoints written under version 1 (#3907) are not reused: a
run stopped before the upgrade, when resumed, reads its files again from
the start (code files too: a checkpoint is keyed by the version, not the
file kind).

**Existing graphs are not re-extracted by themselves.** A normal run reads
only new and changed files (by content hash), so documents already in a
graph keep their dense entities until they change. To apply the new
extraction to a source's documents, run it with `full_rebuild` (one
full-cost run per source).

**Operators.** Nothing to configure. The first run after the upgrade
labels every community once (no answers are stored yet); later runs reuse
the labels of unchanged communities. Schedule a full rebuild of
document-heavy sources when you want their entity counts to drop.
