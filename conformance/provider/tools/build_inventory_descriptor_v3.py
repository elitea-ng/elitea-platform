#!/usr/bin/env python3
"""Derive Inventory descriptor revision legacy-v3 from legacy-v2.

THREE TOOLS, ON THE SEARCH FAMILY (#4008). `inventory_search` gains, after
`investigate`:

    read_file           a source file's lines, numbered, in the untrusted envelope
    search_code         lines containing a text in the sources' files
    get_entity_content  the lines an entity is cited at; a byte copy of the
                        `inventory` family's tool, which agents do not get

Both were tools INSIDE Ask (`investigate`, #3974): the engine reads the
Inventory toolkit's own sources on demand, with each source's own
credential, which elitea-main's facade resolves per invocation and never
stores. Declaring them lets an agent or a chat that attaches the toolkit call
them directly (through the provider bridge, #3992). Their arguments are the
ones the engine's Ask offers (services/elitea-inventory-engine/src/
investigate/mod.rs, `file_tools`), and their limits are the engine's
(src/files.rs `Limits`).

Generated rather than hand-edited, so the diff against legacy-v2 is exactly
these three tools. The host's conformance test diffs the two revisions and
fails on any other difference.

    python tools/build_inventory_descriptor_v3.py            rewrite v3 and the served copy
    python tools/build_inventory_descriptor_v3.py --check    verify both are current
"""

from __future__ import annotations

import argparse
import collections
import copy
import json
import sys
from pathlib import Path

REPO_ROOT = Path(__file__).resolve().parents[3]
FIXTURES = REPO_ROOT / "conformance" / "provider" / "fixtures" / "inventory" / "descriptor"
V2 = FIXTURES / "legacy-v2" / "provider_descriptor.json"
V3 = FIXTURES / "legacy-v3" / "provider_descriptor.json"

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

#: The family that gains the tools, and the tool they follow.
SEARCH_FAMILY = "inventory_search"
#: The ingestion family whose get_entity_content the search family copies.
INGESTION_FAMILY = "inventory"
ENTITY_CONTENT = "get_entity_content"
INSERT_AFTER = "investigate"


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


SOURCE_ARG = (
    "source",
    _arg(
        "String",
        False,
        "The source to read: its name (or toolkit id) as citations and search "
        "results name it. Optional when the Inventory toolkit has one source",
    ),
)

NEW_TOOLS = [
    _tool(
        "read_file",
        "Read a file of one of this Inventory toolkit's sources: its lines with line "
        "numbers, read from the repository on demand with the source's own credential "
        "and never stored. Only text files inside the source's configured scope that the "
        "caller may see are read. An answer holds at most 256 KB and says where to read "
        "on; a file is read up to 4 MiB.",
        [
            (
                "path",
                _arg(
                    "String",
                    True,
                    "The file path inside the source, as citations and search results give "
                    "it; 'path:12-30' reads those lines",
                ),
            ),
            SOURCE_ARG,
            ("line_start", _arg("Integer", False, "First line to read, 1-based")),
            ("line_end", _arg("Integer", False, "Last line to read, inclusive")),
        ],
    ),
    _tool(
        "search_code",
        "Search the files of this Inventory toolkit's sources for a text "
        "(case-insensitive), read from the repositories on demand and never stored. "
        "Returns source:path:line matches; read a match with read_file before describing "
        "it. At most 50 matches and 64 MiB scanned per search.",
        [
            ("query", _arg("String", True, "The text to find")),
            (
                "source",
                _arg(
                    "String",
                    False,
                    "The source to search: its name (or toolkit id). Every readable source "
                    "when omitted",
                ),
            ),
            (
                "path_glob",
                _arg("String", False, "Only files whose path matches this glob, e.g. 'src/*.py'"),
            ),
            (
                "max_results",
                _arg("Integer", False, "Most matches to return (1 to 50)", 20),
            ),
        ],
    ),
]


def build() -> str:
    document = json.loads(V2.read_text(encoding="utf-8"), object_pairs_hook=collections.OrderedDict)
    (entity_content,) = [
        copy.deepcopy(tool)
        for toolkit in document["provided_toolkits"]
        if toolkit["name"] == INGESTION_FAMILY
        for tool in toolkit["provided_tools"]
        if tool["name"] == ENTITY_CONTENT
    ]
    inserted = 0
    for toolkit in document["provided_toolkits"]:
        if toolkit["name"] != SEARCH_FAMILY:
            continue
        expanded = []
        for tool in toolkit["provided_tools"]:
            expanded.append(tool)
            if tool["name"] == INSERT_AFTER:
                expanded.extend(NEW_TOOLS)
                expanded.append(entity_content)
                inserted += 1
        toolkit["provided_tools"] = expanded
    if inserted != 1:
        raise SystemExit(f"{SEARCH_FAMILY}/{INSERT_AFTER} found {inserted} times in legacy-v2; expected once")
    return json.dumps(document, indent=2, ensure_ascii=False) + "\n"


def main() -> int:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--check", action="store_true")
    args = parser.parse_args()
    built = build()
    if args.check:
        failed = False
        for path in (V3, SERVED):
            if not path.exists() or path.read_text(encoding="utf-8") != built:
                print(f"{path} is not what this tool builds; re-run it", file=sys.stderr)
                failed = True
        if failed:
            return 1
        print("ok")
        return 0
    for path in (V3, SERVED):
        path.parent.mkdir(parents=True, exist_ok=True)
        path.write_text(built, encoding="utf-8")
        print(f"wrote {path}")
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
