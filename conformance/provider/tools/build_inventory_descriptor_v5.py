#!/usr/bin/env python3
"""Derive Inventory descriptor revision legacy-v5 from legacy-v4.

IDS ARE GUIDS (issue #4681). The fields that name a saved toolkit or a saved
configuration of the platform hold its GUID, so their type is UUID and no
longer Integer:

    toolkit_id           the source toolkit of a run
    inventory_toolkit    the Inventory toolkit an inventory_search toolkit reads

Nothing else changes. The host's conformance test diffs the two revisions.

    python tools/build_inventory_descriptor_v5.py            rewrite v5 and the served copy
    python tools/build_inventory_descriptor_v5.py --check    verify both are current
"""

from __future__ import annotations

import argparse
import collections
import json
import sys
from pathlib import Path

REPO_ROOT = Path(__file__).resolve().parents[3]
FIXTURES = REPO_ROOT / "conformance" / "provider" / "fixtures" / "inventory" / "descriptor"
BEFORE = FIXTURES / "legacy-v4" / "provider_descriptor.json"
AFTER = FIXTURES / "legacy-v5" / "provider_descriptor.json"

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

#: The fields that name a platform object, and how often each is declared.
ID_FIELDS = {"toolkit_id": 3, "inventory_toolkit": 1}


def _retype(node, seen: collections.Counter) -> None:
    if isinstance(node, list):
        for item in node:
            _retype(item, seen)
        return
    if not isinstance(node, dict):
        return
    for name, value in node.items():
        if name in ID_FIELDS and isinstance(value, dict) and value.get("type") == "Integer":
            value["type"] = "UUID"
            seen[name] += 1
        _retype(value, seen)


def build() -> str:
    document = json.loads(
        BEFORE.read_text(encoding="utf-8"), object_pairs_hook=collections.OrderedDict
    )
    seen: collections.Counter = collections.Counter()
    _retype(document, seen)
    if dict(seen) != ID_FIELDS:
        raise SystemExit(f"id fields found: {dict(seen)}; expected {ID_FIELDS}")
    return json.dumps(document, indent=2, ensure_ascii=False) + "\n"


def main() -> int:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--check", action="store_true")
    args = parser.parse_args()
    built = build()
    if args.check:
        failed = False
        for path in (AFTER, SERVED):
            if not path.exists() or path.read_text(encoding="utf-8") != built:
                print(f"{path} is not what this tool builds; re-run it", file=sys.stderr)
                failed = True
        if failed:
            return 1
        print("ok")
        return 0
    for path in (AFTER, SERVED):
        path.parent.mkdir(parents=True, exist_ok=True)
        path.write_text(built, encoding="utf-8")
        print(f"wrote {path}")
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
