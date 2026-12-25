"""The DeepWiki legacy-v2 descriptor is generated from legacy-v1.

The host serves a byte copy of legacy-v2. The fields that name a platform
object are UUID and no longer Integer, and nothing else changes.
"""

from __future__ import annotations

import subprocess
import sys
from pathlib import Path

PACKAGE_ROOT = Path(__file__).resolve().parents[1]
TOOL = PACKAGE_ROOT / "tools" / "build_descriptor_v2.py"
DESCRIPTORS = PACKAGE_ROOT / "fixtures" / "deepwiki" / "descriptor"


def _lines(revision: str) -> list[str]:
    path = DESCRIPTORS / revision / "provider_descriptor.json"
    return path.read_text(encoding="utf-8").splitlines()


def test_the_generator_agrees_with_both_committed_copies() -> None:
    result = subprocess.run(
        [sys.executable, str(TOOL), "--check"], capture_output=True, text=True
    )
    assert result.returncode == 0, result.stdout + result.stderr


def test_only_the_type_of_the_id_fields_changes() -> None:
    before, after = _lines("legacy-v1"), _lines("legacy-v2")
    assert len(before) == len(after)
    changed = [
        (before[at - 1].strip(), old.strip(), new.strip())
        for at, (old, new) in enumerate(zip(before, after))
        if old != new
    ]
    assert sorted(changed) == sorted(
        (f'"{name}": {{', '"type": "Integer",', '"type": "UUID",') for name in ("code_toolkit", "wikis_toolkit")
    )
