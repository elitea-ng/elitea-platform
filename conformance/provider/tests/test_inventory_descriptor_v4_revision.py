"""The Inventory legacy-v4 descriptor is generated from legacy-v3.

The host serves a byte copy of legacy-v4 (services/elitea-subapp-host/
internal/apps/inventory/descriptor.json). legacy-v4 adds `get_index_status`
to the `inventory_search` family, right after `get_entity_content`, and
changes nothing else.
"""

from __future__ import annotations

import json
import subprocess
import sys
from pathlib import Path

PACKAGE_ROOT = Path(__file__).resolve().parents[1]
TOOL = PACKAGE_ROOT / "tools" / "build_inventory_descriptor_v4.py"
DESCRIPTORS = PACKAGE_ROOT / "fixtures" / "inventory" / "descriptor"


def _document(revision: str) -> dict:
    return json.loads(
        (DESCRIPTORS / revision / "provider_descriptor.json").read_text(encoding="utf-8")
    )


def test_the_generator_agrees_with_both_committed_copies() -> None:
    result = subprocess.run(
        [sys.executable, str(TOOL), "--check"], capture_output=True, text=True
    )
    assert result.returncode == 0, result.stdout + result.stderr


def test_v4_adds_get_index_status_after_get_entity_content_and_nothing_else() -> None:
    v3, v4 = _document("legacy-v3"), _document("legacy-v4")
    tools = {t["name"]: t["provided_tools"] for t in v4["provided_toolkits"]}
    names = [tool["name"] for tool in tools["inventory_search"]]
    assert names[names.index("get_entity_content") + 1] == "get_index_status"
    for toolkit in v4["provided_toolkits"]:
        if toolkit["name"] == "inventory_search":
            toolkit["provided_tools"] = [
                tool for tool in toolkit["provided_tools"] if tool["name"] != "get_index_status"
            ]
    assert v4 == v3


def test_get_index_status_takes_no_arguments() -> None:
    (tool,) = [
        tool
        for toolkit in _document("legacy-v4")["provided_toolkits"]
        if toolkit["name"] == "inventory_search"
        for tool in toolkit["provided_tools"]
        if tool["name"] == "get_index_status"
    ]
    assert tool["args_schema"] == {}
