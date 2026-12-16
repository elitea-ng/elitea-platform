#!/usr/bin/env python3
"""Derive Inventory descriptor revision legacy-v2 from legacy-v1.

TWO TOOLS AND ONE DESCRIPTION. The `inventory` family gains:

    import_graph   move a toolkit's graph.json (the Python engine's graph,
                   kept in the toolkit's artifact bucket) into the native
                   engine's graph store
    export_graph   write the stored graph back to that bucket as graph.json

Both were operator CLI commands of the Rust engine (`import-graph`,
`export-graph`, issue #1129). The owner decision is that a toolkit owner
reaches them without kubectl, and the host admits a tool only when the
descriptor advertises it, so they are declared here.

`smart_normalize_types` keeps its arguments; its description claimed that
it "runs automatically after a successful ingestion", which no engine has
ever done. The new text says what is true.

Generated rather than hand-edited, so the diff against legacy-v1 is exactly
these changes, plus one optional toolkit parameter, `reasoning_effort`, and
two optional `run_ingestion` arguments (#3889):

    estimate_only  answer the estimate of the run (files, bytes, chunks,
                   model calls) and run nothing
    confirm        run although the estimate is above the deployment's
                   confirmation threshold

#3970 adds, still within legacy-v2 (tool arguments are a passthrough, so no
client contract changes), the reads a multi-turn Ask and a graph canvas need:

    get_subgraph   a bounded neighbourhood: seeds or a query, at most three
                   hops, at most max_nodes nodes (hard cap 2,000)
    investigate    history (the earlier turns) and llm_model (the model to
                   answer with, checked against the project's catalogue)
    search_graph,  offset and sort, for paging
    list_entities_by_{type,layer,source}
    get_entities_by_ids   max_nodes

The host's conformance test diffs the two revisions and fails on any other
difference.

    python tools/build_inventory_descriptor_v2.py            rewrite v2 and the served copy
    python tools/build_inventory_descriptor_v2.py --check    verify both are current
"""

from __future__ import annotations

import argparse
import collections
import json
import sys
from pathlib import Path

REPO_ROOT = Path(__file__).resolve().parents[3]
FIXTURES = REPO_ROOT / "conformance" / "provider" / "fixtures" / "inventory" / "descriptor"
V1 = FIXTURES / "legacy-v1" / "provider_descriptor.json"
V2 = FIXTURES / "legacy-v2" / "provider_descriptor.json"

#: The host serves this document: a byte copy, pinned by the host's
#: conformance test (internal/spi/conformance_inventory_test.go).
SERVED = (
    REPO_ROOT
    / "services"
    / "elitea-subapp-host"
    / "internal"
    / "apps"
    / "inventory"
    / "descriptor.json"
)

SMART_NORMALIZE_DESCRIPTION = (
    "Use the configured LLM to map uncommon entity types onto the canonical set, "
    "on the graph as it is stored now. No engine runs it after an ingestion; "
    "run it when the graph has stray types."
)


def _od(pairs):
    return collections.OrderedDict(pairs)


def _arg(type_, required, description, default=...):
    pairs = [("type", type_), ("required", required), ("description", description)]
    if default is not ...:
        pairs.append(("default", default))
    return _od(pairs)


def _tool(name, description, args):
    return _od(
        [
            ("name", name),
            ("description", description),
            ("args_schema", _od(args)),
            ("tool_result_type", "String"),
            ("sync_invocation_supported", True),
            ("async_invocation_supported", True),
        ]
    )


NEW_TOOLS = [
    _tool(
        "import_graph",
        "Import a graph.json document (the node-link graph the Python engine kept in "
        "this toolkit's artifact bucket) into the graph store, replacing the stored "
        "graph. Re-running it replaces the graph again. Refused while an ingestion "
        "runs, and refused over native ingestion state unless replace_ingestion_state "
        "is set.",
        [
            (
                "artifact_name",
                _arg(
                    "String",
                    False,
                    "Name of the graph document in this toolkit's artifact bucket",
                    "graph.json",
                ),
            ),
            (
                "replace_ingestion_state",
                _arg(
                    "Boolean",
                    False,
                    "Delete the toolkit's native ingestion state (source status, "
                    "document versions) with the old graph",
                    False,
                ),
            ),
            ("output_format", _arg("String", False, "'json' or 'text'", "text")),
        ],
    ),
    _tool(
        "export_graph",
        "Write the stored graph to this toolkit's artifact bucket as graph.json "
        "(the Python engine's node-link layout), replacing the object there.",
        [("output_format", _arg("String", False, "'json' or 'text'", "text"))],
    ),
]

REASONING_EFFORT_DESCRIPTION = (
    "Reasoning effort for model calls: none, low, medium or high (empty keeps the "
    "model's default). Use none for reasoning models such as Qwen3 to avoid long "
    "thinking. A caller-supplied llm_settings.reasoning_effort overrides it."
)

#: The arguments run_ingestion gains (#3889), after its own, in this order.
RUN_INGESTION_ARGS = [
    (
        "estimate_only",
        _arg(
            "Boolean",
            False,
            "Only estimate the run: clone the source and count the files the scope "
            "selects, their bytes, the chunks and the model calls. No model is called "
            "and the graph is not changed",
            False,
        ),
    ),
    (
        "confirm",
        _arg(
            "Boolean",
            False,
            "Run although the estimate is above the deployment's confirmation threshold. "
            "Without it, such a run is refused with the estimate's numbers",
            False,
        ),
    ),
]

#: The new tools go after the last maintenance tool, in this order.
INSERT_AFTER = "smart_normalize_types"

OFFSET_ARG = (
    "offset",
    _arg(
        "Integer",
        False,
        "Skip this many matches before the page (JSON form). Pages are stable "
        "within one graph revision, which the answer reports",
        0,
    ),
)
SORT_ARG = (
    "sort",
    _arg(
        "String",
        False,
        "Order: name, type, degree (most edges first) or score (relevance to the "
        "query). Every order ends in the entity id. Empty keeps the tool's own "
        "order: score for a query, graph order for a list",
        "",
    ),
)
MAX_NODES_ARG = (
    "max_nodes",
    _arg(
        "Integer",
        False,
        "Most entities to return; larger values are clamped to 2000",
        500,
    ),
)

#: The arguments existing tools gain (#3970), after their own, in this order.
ADDED_ARGS = {
    ("inventory", "search_graph"): [OFFSET_ARG, SORT_ARG],
    ("inventory", "list_entities_by_type"): [OFFSET_ARG, SORT_ARG],
    ("inventory", "list_entities_by_layer"): [OFFSET_ARG, SORT_ARG],
    ("inventory", "list_entities_by_source"): [OFFSET_ARG, SORT_ARG],
    ("inventory", "get_entities_by_ids"): [MAX_NODES_ARG],
    ("inventory_search", "investigate"): [
        (
            "history",
            _arg(
                "JSON",
                False,
                "The conversation before the question, oldest first: a list of "
                '{"role": "user" or "assistant", "content": text}. The last 10 turns '
                "are kept, each cut to 8 KB",
                [],
            ),
        ),
        (
            "llm_model",
            _arg(
                "String",
                False,
                "The model to answer with, instead of the toolkit's llm_model. It must "
                "be in the project's model catalogue, or the call is refused",
            ),
        ),
    ],
}

#: get_subgraph (#3970) goes after get_entity_neighbors.
SUBGRAPH_AFTER = "get_entity_neighbors"
SUBGRAPH = _tool(
    "get_subgraph",
    "Get a bounded neighbourhood of the graph for display: the entities within "
    "depth hops of the seeds (or of a search's hits), nearest and most connected "
    "first, at most max_nodes of them, with the edges between them. Reports whether "
    "the result was cut and how many entities were reachable.",
    [
        ("seeds", _arg("JSON", False, "Entity ids to start from", [])),
        (
            "query",
            _arg(
                "String",
                False,
                "Start from the entities this search finds, when no seeds are given",
            ),
        ),
        ("top_k", _arg("Integer", False, "Most search hits to start from", 10)),
        (
            "depth",
            _arg(
                "Integer",
                False,
                "Hops to walk (1, 2 or 3); values outside that range are clamped",
                1,
            ),
        ),
        MAX_NODES_ARG,
        (
            "entity_types",
            _arg("String", False, "Comma-separated entity types to keep (e.g., 'class,function')"),
        ),
        ("layers", _arg("String", False, "Comma-separated layers to keep (e.g., 'code,data')")),
        (
            "relation_types",
            _arg("String", False, "Comma-separated relation types to walk (e.g., 'calls,uses')"),
        ),
        (
            "source_toolkit",
            _arg("String", False, "Keep only entities cited by this source toolkit"),
        ),
        ("output_format", _arg("String", False, "'json' or 'text'", "json")),
    ],
)


def build() -> str:
    document = json.loads(V1.read_text(encoding="utf-8"), object_pairs_hook=collections.OrderedDict)
    inserted = 0
    for toolkit in document["provided_toolkits"]:
        for tool in toolkit["provided_tools"]:
            tool["args_schema"].update(ADDED_ARGS.get((toolkit["name"], tool["name"]), []))
        if toolkit["name"] != "inventory":
            continue
        expanded = []
        for tool in toolkit["provided_tools"]:
            if tool["name"] == "run_ingestion":
                tool["args_schema"].update(RUN_INGESTION_ARGS)
            if tool["name"] == SUBGRAPH_AFTER:
                expanded.extend([tool, SUBGRAPH])
                continue
            if tool["name"] == INSERT_AFTER:
                tool["description"] = SMART_NORMALIZE_DESCRIPTION
                expanded.append(tool)
                expanded.extend(NEW_TOOLS)
                inserted += 1
                continue
            expanded.append(tool)
        toolkit["provided_tools"] = expanded
        config = toolkit["toolkit_config"]
        order = config["fields_order"]
        order.insert(order.index("embedding_model") + 1, "reasoning_effort")
        config["parameters"]["reasoning_effort"] = _arg(
            "String", False, REASONING_EFFORT_DESCRIPTION, ""
        )
    if inserted != 1:
        raise SystemExit(f"{INSERT_AFTER} found {inserted} times in legacy-v1; expected once")
    return json.dumps(document, indent=2, ensure_ascii=False) + "\n"


def main() -> int:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--check", action="store_true")
    args = parser.parse_args()
    built = build()
    if args.check:
        failed = False
        for path in (V2, SERVED):
            if not path.exists() or path.read_text(encoding="utf-8") != built:
                print(f"{path} is not what this tool builds; re-run it", file=sys.stderr)
                failed = True
        if failed:
            return 1
        print("ok")
        return 0
    for path in (V2, SERVED):
        path.parent.mkdir(parents=True, exist_ok=True)
        path.write_text(built, encoding="utf-8")
        print(f"wrote {path}")
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
