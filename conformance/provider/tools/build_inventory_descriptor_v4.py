#!/usr/bin/env python3
"""Derive Inventory descriptor revision legacy-v4 from legacy-v3.

ONE TOOL, ON THE SEARCH FAMILY. `inventory_search` gains `get_index_status`,
after `get_entity_content`:

    get_index_status    which commit and branch each source of the graph was
                        last indexed at, and when

An agent that searches the graph needs to know how old the graph is: it
describes the commit that the last completed run read, not the branch as it
is now. The tool reads the stored status of the sources and nothing else. It
calls no model, reads no source file and uses no credential, so a run under
the enterprise credential profile may call it.

Generated rather than hand-edited, so the diff against legacy-v3 is exactly
this tool. The host's conformance test diffs the two revisions and fails on
any other difference.

    python tools/build_inventory_descriptor_v4.py            rewrite v4 and the served copy
    python tools/build_inventory_descriptor_v4.py --check    verify both are current
"""

from __future__ import annotations

import argparse
import collections
import json
import sys
from pathlib import Path

REPO_ROOT = Path(__file__).resolve().parents[3]
FIXTURES = REPO_ROOT / "conformance" / "provider" / "fixtures" / "inventory" / "descriptor"
V3 = FIXTURES / "legacy-v3" / "provider_descriptor.json"
V4 = FIXTURES / "legacy-v4" / "provider_descriptor.json"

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

SEARCH_FAMILY = "inventory_search"
INSERT_AFTER = "get_entity_content"


def _od(pairs):
    return collections.OrderedDict(pairs)


NEW_TOOL = _od(
    [
        ("name", "get_index_status"),
        (
            "description",
            "Say which commit and branch each source of this Inventory graph was last indexed at, "
            "and when. The graph describes that commit, not the branch as it is now: compare the "
            "commit with the one you work on, and read the file itself (read_file) before you rely "
            "on a graph answer about code that changed since. Reads the stored status only.",
        ),
        ("args_schema", _od([])),
        ("tool_result_type", "String"),
        ("sync_invocation_supported", True),
        ("async_invocation_supported", True),
    ]
)


def build() -> str:
    document = json.loads(V3.read_text(encoding="utf-8"), object_pairs_hook=collections.OrderedDict)
    inserted = 0
    for toolkit in document["provided_toolkits"]:
        if toolkit["name"] != SEARCH_FAMILY:
            continue
        expanded = []
        for tool in toolkit["provided_tools"]:
            expanded.append(tool)
            if tool["name"] == INSERT_AFTER:
                expanded.append(NEW_TOOL)
                inserted += 1
        toolkit["provided_tools"] = expanded
    if inserted != 1:
        raise SystemExit(f"{SEARCH_FAMILY}/{INSERT_AFTER} found {inserted} times in legacy-v3; expected once")
    return json.dumps(document, indent=2, ensure_ascii=False) + "\n"


def main() -> int:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--check", action="store_true")
    args = parser.parse_args()
    built = build()
    if args.check:
        failed = False
        for path in (V4, SERVED):
            if not path.exists() or path.read_text(encoding="utf-8") != built:
                print(f"{path} is not what this tool builds; re-run it", file=sys.stderr)
                failed = True
        if failed:
            return 1
        print("ok")
        return 0
    for path in (V4, SERVED):
        path.parent.mkdir(parents=True, exist_ok=True)
        path.write_text(built, encoding="utf-8")
        print(f"wrote {path}")
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
