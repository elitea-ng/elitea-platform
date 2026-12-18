"""The Inventory legacy-v2 descriptor is generated, so the generator is the gate.

legacy-v2 is the base legacy-v3 is derived from (#4008); the host serves
legacy-v3 (test_inventory_descriptor_v3_revision.py). Without this check, the
generator is a helper someone remembers to run, and the fixture can drift.
"""

from __future__ import annotations

import json
import subprocess
import sys
from pathlib import Path

PACKAGE_ROOT = Path(__file__).resolve().parents[1]
TOOL = PACKAGE_ROOT / "tools" / "build_inventory_descriptor_v2.py"
DESCRIPTORS = PACKAGE_ROOT / "fixtures" / "inventory" / "descriptor"


def _tools(revision: str) -> dict[str, list[dict]]:
    document = json.loads(
        (DESCRIPTORS / revision / "provider_descriptor.json").read_text(encoding="utf-8")
    )
    return {
        toolkit["name"]: toolkit["provided_tools"]
        for toolkit in document["provided_toolkits"]
    }


def test_the_generator_agrees_with_the_committed_fixture() -> None:
    result = subprocess.run(
        [sys.executable, str(TOOL), "--check"], capture_output=True, text=True
    )
    assert result.returncode == 0, result.stdout + result.stderr


def test_v2_declares_the_graph_transfer_tools_on_the_inventory_family_only() -> None:
    v1, v2 = _tools("legacy-v1"), _tools("legacy-v2")
    before = [tool["name"] for tool in v1["inventory"]]
    after = before.index("get_entity_neighbors") + 1
    before = before[:after] + ["get_subgraph"] + before[after:]
    names = [tool["name"] for tool in v2["inventory"]]
    at = names.index("import_graph")
    assert names == before[:at] + ["import_graph", "export_graph"] + before[at:]
    assert [t["name"] for t in v2["inventory_search"]] == [t["name"] for t in v1["inventory_search"]]
    schema = {tool["name"]: tool["args_schema"] for tool in v2["inventory"]}
    assert schema["import_graph"]["artifact_name"]["default"] == "graph.json"
    assert schema["import_graph"]["replace_ingestion_state"]["default"] is False


def test_smart_normalize_types_no_longer_claims_to_run_after_ingestion() -> None:
    (tool,) = [t for t in _tools("legacy-v2")["inventory"] if t["name"] == "smart_normalize_types"]
    assert "automatically" not in tool["description"]


def test_run_ingestion_declares_the_estimate_and_the_confirmation() -> None:
    v1, v2 = _tools("legacy-v1"), _tools("legacy-v2")
    (before,) = [t for t in v1["inventory"] if t["name"] == "run_ingestion"]
    (after,) = [t for t in v2["inventory"] if t["name"] == "run_ingestion"]
    schema = dict(after["args_schema"])
    for added in ("estimate_only", "confirm"):
        assert schema.pop(added)["type"] == "Boolean"
    assert schema == before["args_schema"]


#: The arguments #3970 adds to existing tools; nothing else of them changes.
ADDED_ARGS = {
    ("inventory", "search_graph"): ["offset", "sort"],
    ("inventory", "list_entities_by_type"): ["offset", "sort"],
    ("inventory", "list_entities_by_layer"): ["offset", "sort"],
    ("inventory", "list_entities_by_source"): ["offset", "sort"],
    ("inventory", "get_entities_by_ids"): ["max_nodes"],
    ("inventory_search", "investigate"): ["history", "llm_model"],
}


def test_the_ask_and_canvas_arguments_are_declared_and_nothing_else_changes() -> None:
    v1, v2 = _tools("legacy-v1"), _tools("legacy-v2")
    for (family, name), added in ADDED_ARGS.items():
        (before,) = [t for t in v1[family] if t["name"] == name]
        (after,) = [t for t in v2[family] if t["name"] == name]
        schema = dict(after["args_schema"])
        assert list(schema)[-len(added) :] == added, name
        for argument in added:
            assert schema.pop(argument)["required"] is False, (name, argument)
        assert schema == before["args_schema"], name
        assert after["description"] == before["description"], name
    history = next(t for t in v2["inventory_search"] if t["name"] == "investigate")["args_schema"]["history"]
    assert history["type"] == "JSON" and history["default"] == []


def test_get_subgraph_is_bounded_and_follows_get_entity_neighbors() -> None:
    names = [tool["name"] for tool in _tools("legacy-v2")["inventory"]]
    assert names[names.index("get_entity_neighbors") + 1] == "get_subgraph"
    (tool,) = [t for t in _tools("legacy-v2")["inventory"] if t["name"] == "get_subgraph"]
    schema = tool["args_schema"]
    assert schema["max_nodes"]["default"] == 500
    assert schema["depth"]["default"] == 1
    assert not any(argument["required"] for argument in schema.values())
