"""The Inventory legacy-v3 descriptor (#4008) is generated from legacy-v2.

The host serves a byte copy of legacy-v3 (services/elitea-subapp-host/
internal/apps/inventory/descriptor.json). legacy-v3 adds `read_file`,
`search_code` and `get_entity_content` to the `inventory_search` family, right
after `investigate`, and changes nothing else.
"""

from __future__ import annotations

import json
import subprocess
import sys
from pathlib import Path

PACKAGE_ROOT = Path(__file__).resolve().parents[1]
TOOL = PACKAGE_ROOT / "tools" / "build_inventory_descriptor_v3.py"
DESCRIPTORS = PACKAGE_ROOT / "fixtures" / "inventory" / "descriptor"

ADDED = ["read_file", "search_code", "get_entity_content"]


def _document(revision: str) -> dict:
    return json.loads(
        (DESCRIPTORS / revision / "provider_descriptor.json").read_text(encoding="utf-8")
    )


def test_the_generator_agrees_with_both_committed_copies() -> None:
    result = subprocess.run(
        [sys.executable, str(TOOL), "--check"], capture_output=True, text=True
    )
    assert result.returncode == 0, result.stdout + result.stderr


def test_v3_adds_the_read_tools_after_investigate_and_nothing_else() -> None:
    v2, v3 = _document("legacy-v2"), _document("legacy-v3")
    tools = {t["name"]: t["provided_tools"] for t in v3["provided_toolkits"]}
    names = [tool["name"] for tool in tools["inventory_search"]]
    at = names.index("investigate") + 1
    assert names[at : at + len(ADDED)] == ADDED
    # Remove the three tools: what is left is legacy-v2, byte for byte.
    for toolkit in v3["provided_toolkits"]:
        if toolkit["name"] == "inventory_search":
            toolkit["provided_tools"] = [
                tool for tool in toolkit["provided_tools"] if tool["name"] not in ADDED
            ]
    assert v3 == v2


def test_the_read_tools_declare_the_engines_arguments() -> None:
    tools = {
        tool["name"]: tool["args_schema"]
        for toolkit in _document("legacy-v3")["provided_toolkits"]
        if toolkit["name"] == "inventory_search"
        for tool in toolkit["provided_tools"]
    }
    assert list(tools["read_file"]) == ["path", "source", "line_start", "line_end"]
    assert [name for name, arg in tools["read_file"].items() if arg["required"]] == ["path"]
    assert list(tools["search_code"]) == ["query", "source", "path_glob", "max_results"]
    assert [name for name, arg in tools["search_code"].items() if arg["required"]] == ["query"]
    assert tools["search_code"]["max_results"]["default"] == 20


def test_get_entity_content_is_the_ingestion_familys_tool_byte_for_byte() -> None:
    document = _document("legacy-v3")
    copies = [
        tool
        for toolkit in document["provided_toolkits"]
        if toolkit["name"] in ("inventory", "inventory_search")
        for tool in toolkit["provided_tools"]
        if tool["name"] == "get_entity_content"
    ]
    assert len(copies) == 2
    assert copies[0] == copies[1]
