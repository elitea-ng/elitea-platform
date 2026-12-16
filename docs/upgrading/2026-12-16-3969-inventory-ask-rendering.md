# Inventory Ask renders Markdown and real citations; entity lists skip the edge set (#3969)

**What changed.** The web Inventory **Ask this inventory** panel now reads the
`citations` list that the engine's `investigate` tool returns. Each item is
either `{"entity_name": …}` or `{"source_toolkit": …, "file_path": …}`. Before,
the panel read an `entities` field that the engine never sends, so no citations
were shown. The answer is now rendered as Markdown with HTML turned off, and
each code block has a copy button.

The Entities list now sends `show_all_edges: false` on every `search_graph`
call, including the empty-query read that lists everything. Before, each list
read made the engine return every edge in the graph, which the list then
discarded. With the flag off, the engine returns only the edges that touch the
hits, and it adds each hit's neighbours to `results` as
`match_field: "connected"` rows. The list leaves those rows out, so it still
shows only entities that match the filters. On large graphs this makes list
reads smaller and faster.

An entity chip in Ask now resolves the cited name with `get_entity` before it
opens anything. A name the graph does not hold is shown as a disabled chip
marked "Not found in this graph".

The Inventory fixture runners (`ELITEA_INVENTORY_RUNNER=fixture` in the
subapp host, and the engine's fixture mode) now answer `investigate` with the
same `citations` shape, in place of the old `entities` list.

**Who is affected.** API clients that call `search_graph` are not affected:
the engine's default is unchanged, and only the web client now sends the flag.
A client that read `entities` from a fixture `investigate` answer must read
`citations` instead. The real engine never sent `entities`.

**What to do.** Nothing. There is no configuration, migration, descriptor or
`v2.yaml` change.
