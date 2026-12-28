# Inventory provider descriptor revisions

Four revisions live here. All are kept, and they answer different questions.
The host serves `legacy-v5`.

## `legacy-v0` — what the legacy plugin declared

Recorded from `legacy/plugins/inventory_plugin/methods/descriptor.py`. It is the
record of what the legacy plugin actually advertised, and it is what a **parity**
question is asked against: "did the port drop anything the legacy product
declared?" is only answerable against this file.

It is not what the host serves. Nothing should be added to it.

## `legacy-v1` — four undeclared tools declared (ADR-0023 H4c stage I3)

`legacy-v0` **plus four tools**, and nothing else. The host served it until
`legacy-v2`.

| tool | who calls it |
|---|---|
| `get_entity_neighbors` | the graph view's "expand connections" context menu (1–3 hops) |
| `get_entities_by_ids` | the chat view's highlighting of the entities a response drew on |
| `get_ingestion_status` | the sources view's run-in-flight indicator |
| `smart_normalize_types` | the LLM type normaliser, re-run on an existing graph |

### Why they were added

All four are **implemented** in the legacy plugin (`methods/invoke.py` has a
`_tool_*` handler for each), **routed** by it (`_handle_inventory_tool`'s
dispatch dict names all four), and **called** by the legacy UI — and none was
ever declared in its descriptor.

That worked on the legacy platform because the UI called the plugin's own HTTP
routes directly, bypassing the descriptor entirely. Under ADR-0022/0023 the
facade admits a tool only if the descriptor advertises it, so an undeclared tool
is an unreachable one. Porting the provider without declaring them would have
been a port that silently dropped three features of the product — and dropped
them in a way no test could see, because nothing that exists today calls them
through the descriptor.

`legacy-v0` records the omission; `legacy-v1` corrects it.

### What did NOT change

Everything else: both toolkit configs byte for byte, the `inventory_search`
family untouched, every existing tool's `args_schema`, description and
`sync_invocation_supported` unchanged, and no tool removed. A conformance case
(`legacy-v1 adds four tools to legacy-v0 and changes nothing else`) diffs the
two revisions and fails on any other difference — a 37 KB document edited by a
generator cannot be reviewed for what it did *not* change.

The five tools `legacy-v0` declares and the legacy router **never** carried —
`get_type_stats`, `link_toolkits_to_tools`, `connect_orphan_nodes`,
`validate_relationships`, and `query_graph` on the `inventory` family — are
still declared in `legacy-v1` and `legacy-v2`, and the runner refuses them by name
(`internal/apps/inventory/run`.`DeferredTools`). Removing them from the
descriptor would tell a caller the tool does not exist; what is true is that it
is declared and has never been implemented on any platform.

### Regenerating

`legacy-v1` was generated from `legacy-v0` by
`services/elitea-inventory/tools/build_descriptor_v1.py`, deleted with the
Python service (`services/elitea-inventory-engine/tests/fixtures/PROVENANCE.md`
names the commit). It is frozen now.

`legacy-v2` is generated from `legacy-v1`, and `legacy-v3` from `legacy-v2`, `legacy-v4` from `legacy-v3`, and `legacy-v5` from `legacy-v4`.
The v4 generator writes both its fixture and the host's embedded copy; the v2
and v3 generators write their fixtures only:

```
python conformance/provider/tools/build_inventory_descriptor_v2.py          # rewrite v2
python conformance/provider/tools/build_inventory_descriptor_v3.py          # rewrite the v3 fixture
python conformance/provider/tools/build_inventory_descriptor_v3.py --check  # verify it
python conformance/provider/tools/build_inventory_descriptor_v4.py          # rewrite v4 and the host copy
python conformance/provider/tools/build_inventory_descriptor_v4.py --check  # verify both
```

`conformance/provider/tests/test_inventory_descriptor_revision.py` and
`test_inventory_descriptor_v3_revision.py` and `test_inventory_descriptor_v4_revision.py` run the checks.

> **Note when checking a fixture change locally:** `go test` caches a package
> result across edits to these JSON files, so a fixture-only change can re-run
> against a cached PASS. Use `go test -count=1` when the only thing you changed
> is a fixture.

## `legacy-v2` — graph transfer tools

`legacy-v1` plus two tools on the `inventory` family, and one corrected
description. The host served it until `legacy-v3`;
`internal/spi/conformance_inventory_test.go` diffs v1 against v2 and fails on
any other change.

| tool | what it does |
|---|---|
| `import_graph` | reads `artifact_name` (default `graph.json`) from the toolkit's bucket — the Python engine's graph — and imports it into the native graph store; `replace_ingestion_state` mirrors the CLI flag |
| `export_graph` | writes the stored graph to the toolkit's bucket as `graph.json` |

They are the native engine's `import-graph` / `export-graph` commands as tools,
so a toolkit owner migrates a graph without cluster access. The host reads the
import document (it holds the bucket transport) and writes it into the
host-owned `graph_document` parameter; a caller's value is replaced. The
document is bounded at 32 MiB; a larger graph uses the CLI.

`smart_normalize_types` claimed it "runs automatically after a successful
ingestion". No engine did. Its v2 description says so.

## `legacy-v3` — the source file reads (#4008)

`legacy-v2` plus three tools on the `inventory_search` family, right after
`investigate`, and nothing else. The Go host's embedded
`internal/apps/inventory/descriptor.json` is a byte-for-byte copy, pinned by
`internal/spi/conformance_inventory_test.go`, which also diffs v2 against v3.

| tool | what it does |
|---|---|
| `read_file` | a source file's lines, numbered (`path`, optional `source`, `line_start`, `line_end`) |
| `search_code` | the lines containing a text in the sources' files (`query`, optional `source`, `path_glob`, `max_results`) |
| `get_entity_content` | the lines an entity is cited at (`entity_name`); a byte copy of the `inventory` family's tool |

They were tools inside Ask (`investigate`, #3974) only. The `inventory`
family's `get_entity_content` keeps its graph-only answer (the location). elitea-main's facade
expands the Inventory toolkit's sources into `expanded_sources` for these three
tools as for `investigate` (a caller's copy never crosses) and mints no
bearer; the engine reads the files with each source's own credential, within
Ask's limits and the document ACL, and stores nothing.

## `legacy-v4` — the index status

`legacy-v3` plus one tool on the `inventory_search` family, right after
`get_entity_content`, and nothing else.
`internal/spi/conformance_inventory_test.go` diffs v3 against v4.

| tool | what it does |
|---|---|
| `get_index_status` | the commit, branch and time each source was last indexed at; no arguments |

It reads the stored status only: no model call, no source read, no
credential. A run under the enterprise credential profile may call it.

## `legacy-v5` — ids are GUIDs (what the host serves)

`legacy-v4` with the type `UUID` instead of `Integer` for the fields that name
a saved toolkit: `toolkit_id` (three tools of the `inventory` family) and
`inventory_toolkit` (the configuration of `inventory_search`). Nothing else
changes. The Go host's embedded `internal/apps/inventory/descriptor.json` is a
byte-for-byte copy, pinned by `internal/spi/conformance_inventory_test.go`.
