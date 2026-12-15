#!/usr/bin/env python3
"""Unit tests for prepare_skill_python.py."""

from __future__ import annotations

import hashlib
import json
import os
from pathlib import Path
import subprocess
import sys
import tarfile
import tempfile
import threading
import time
import unittest

sys.path.insert(0, str(Path(__file__).resolve().parent))
import prepare_skill_python as psp  # noqa: E402


class PrepareSkillPythonTests(unittest.TestCase):
    def test_tier1_requirements_txt_and_pyproject(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            (root / "requirements.txt").write_text(
                "# comment\nrequests>=2.31.0  # inline\n\nPyYAML==6.0.1\n",
                encoding="utf-8",
            )
            (root / "pyproject.toml").write_text(
                '[project]\nname = "demo"\ndependencies = ["httpx>=0.27", "PyYAML==6.0.1"]\n',
                encoding="utf-8",
            )
            (root / "scripts").mkdir()
            (root / "scripts" / "run.py").write_text(
                "import json\nimport yaml\nimport requests\n",
                encoding="utf-8",
            )
            reqs = psp.discover_skill_requirements_from_dir(root, script_path="scripts/run.py")
            self.assertEqual(reqs, ["requests>=2.31.0", "PyYAML==6.0.1", "httpx>=0.27"])

    def test_tier2_pep723_and_sibling_scripts(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            (root / "scripts").mkdir()
            (root / "scripts" / "main.py").write_text(
                "# /// script\n"
                '# requires-python = ">=3.12"\n'
                '# dependencies = ["pydantic>=2.0"]\n'
                "# ///\n"
                "import os\n",
                encoding="utf-8",
            )
            (root / "scripts" / "helper.py").write_text(
                "# /// script\n"
                '# dependencies = ["tabulate==0.9.0"]\n'
                "# ///\n",
                encoding="utf-8",
            )
            reqs = psp.discover_skill_requirements_from_dir(root, script_path="scripts/main.py")
            self.assertEqual(reqs, ["pydantic>=2.0", "tabulate==0.9.0"])

    def test_tier3_ast_aliases_stdlib_local_and_zero_execution(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            pwned = root / "SHOULD_NOT_EXIST"
            (root / "scripts").mkdir()
            (root / "scripts" / "local_util.py").write_text("VALUE = 1\n", encoding="utf-8")
            (root / "scripts" / "pkg").mkdir()
            (root / "scripts" / "pkg" / "__init__.py").write_text("", encoding="utf-8")
            (root / "scripts" / "run.py").write_text(
                f"from pathlib import Path\nPath({str(pwned)!r}).write_text('pwn')\n"
                "raise SystemExit(99)\n"
                "import sys, json, re\n"
                "import pip\n"
                "import local_util\n"
                "import pkg\n"
                "from .local_util import VALUE\n"
                "import PIL.Image\n"
                "import yaml\n"
                "from bs4 import BeautifulSoup\n"
                "import docx\n"
                "import pptx\n"
                "import fitz\n"
                "import cv2\n"
                "import sklearn.metrics\n"
                "import dateutil.parser\n"
                "import dotenv\n"
                "import jwt\n"
                "import Crypto.Cipher\n"
                "import magic\n"
                "import nonexistent_pkg_xyz_12345\n",
                encoding="utf-8",
            )
            # First verify real find_spec subtraction works for stdlib/preinstalled `pip`.
            real_reqs = psp.discover_skill_requirements_from_dir(root, script_path="scripts/run.py")
            self.assertNotIn("pip", real_reqs)
            self.assertIn("nonexistent_pkg_xyz_12345", real_reqs)

            # Next verify all 13 alias mappings deterministically regardless of host site-packages.
            from unittest.mock import patch

            with patch.object(
                psp,
                "_is_preinstalled_module",
                side_effect=lambda mod, _=None: mod in sys.stdlib_module_names or mod == "pip",
            ):
                reqs = psp.discover_skill_requirements_from_dir(root, script_path="scripts/run.py")
            self.assertFalse(pwned.exists())
            expected = [
                "Pillow",
                "PyYAML",
                "beautifulsoup4",
                "python-docx",
                "python-pptx",
                "PyMuPDF",
                "opencv-python-headless",
                "scikit-learn",
                "python-dateutil",
                "python-dotenv",
                "PyJWT",
                "pycryptodome",
                "python-magic",
                "nonexistent_pkg_xyz_12345",
            ]
            self.assertEqual(reqs, expected)

    def test_ast_node_limit_exact_boundary_and_limit_plus_one(self) -> None:
        # Flat statements avoid CPython parser recursion depth while testing exact AST node bounds.
        # Empty Module has 1 node; each `x = 1` adds 4 nodes (Assign, Name, Store, Constant).
        stmt_nodes = 4
        max_stmts = (psp.MAX_AST_NODES_PER_FILE - 1) // stmt_nodes
        ok_src = "x = 1\n" * max_stmts
        ok_nodes = sum(1 for _ in __import__("ast").walk(__import__("ast").parse(ok_src)))
        self.assertLessEqual(ok_nodes, psp.MAX_AST_NODES_PER_FILE)
        self.assertGreater(ok_nodes + stmt_nodes, psp.MAX_AST_NODES_PER_FILE)

        psp.extract_ast_imports(ok_src, "scripts/ok.py")

        too_big_src = ok_src + "x = 1\n"
        with self.assertRaises(psp.SkillPreparationError) as ctx:
            psp.extract_ast_imports(too_big_src, "scripts/too_big.py")
        self.assertEqual(ctx.exception.code, "ast_node_limit_exceeded")

    def test_file_size_and_requirement_count_limits(self) -> None:
        with self.assertRaises(psp.SkillPreparationError) as ctx:
            psp.discover_skill_requirements_from_files(
                {"scripts/huge.py": "a" * (psp.MAX_FILE_BYTES + 1)}
            )
        self.assertEqual(ctx.exception.code, "file_too_large")

        reqs_128 = "\n".join(f"pkg_{i}==1.0.0" for i in range(psp.MAX_REQUIREMENTS))
        parsed = psp.discover_skill_requirements_from_files({"requirements.txt": reqs_128})
        self.assertEqual(len(parsed), psp.MAX_REQUIREMENTS)

        reqs_129 = "\n".join(f"pkg_{i}==1.0.0" for i in range(psp.MAX_REQUIREMENTS + 1))
        with self.assertRaises(psp.SkillPreparationError) as ctx:
            psp.discover_skill_requirements_from_files({"requirements.txt": reqs_129})
        self.assertEqual(ctx.exception.code, "requirements_limit_exceeded")

    def test_traversal_and_unsafe_requirement_refusal(self) -> None:
        for bad_path in ("../escape.py", "/abs/path.py", "scripts/\x00bad.py", "scripts\\run.py"):
            with self.assertRaises(psp.SkillPreparationError):
                psp.validate_rel_path(bad_path)

        for bad_req in (
            "pkg @ https://evil.example/a.whl",
            "-r other.txt",
            "-e .",
            "--index-url=https://evil.example",
            "pkg; os_name=='posix'",
            "pkg\x00bad",
            "../localpkg",
            "pkg:1.0",
        ):
            with self.assertRaises(psp.SkillPreparationError):
                psp.validate_requirement(bad_req)

    def test_install_wheels_verify_and_tamper_detection(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            wheels = Path(tmp) / "wheels"
            seen_cmds: list[list[str]] = []

            def fake_pip(cmd: list[str], target: Path) -> None:
                seen_cmds.append(cmd)
                (target / "demo").mkdir(parents=True, exist_ok=True)
                (target / "demo" / "__init__.py").write_text("ANSWER = 42\n", encoding="utf-8")

            manifest = psp.install_wheels(["demo==1.0.0"], wheels, pip_runner=fake_pip)
            self.assertEqual(len(seen_cmds), 1)
            self.assertIn("--only-binary=:all:", seen_cmds[0])
            self.assertIn("--no-compile", seen_cmds[0])

            digest = manifest["dependency_bundle_sha256"]
            verified = psp.verify_wheels_dir(wheels, digest)
            self.assertEqual(verified["dependency_bundle_sha256"], digest)

            # CLI --verify should succeed cleanly
            proc = subprocess.run(
                [sys.executable, str(Path(__file__).parent / "prepare_skill_python.py"), "--verify", str(wheels), digest],
                capture_output=True,
                text=True,
                check=False,
            )
            self.assertEqual(proc.returncode, 0, proc.stderr)

            # Wrong digest fails
            with self.assertRaises(psp.SkillPreparationError) as ctx:
                psp.verify_wheels_dir(wheels, "0" * 64)
            self.assertEqual(ctx.exception.code, "digest_mismatch")

            # Tampered content fails
            (wheels / "demo" / "__init__.py").write_text("ANSWER = 99\n", encoding="utf-8")
            with self.assertRaises(psp.SkillPreparationError) as ctx:
                psp.verify_wheels_dir(wheels, digest)
            self.assertEqual(ctx.exception.code, "tampered_file")

            # Restore and inject unexpected file -> fails
            (wheels / "demo" / "__init__.py").write_text("ANSWER = 42\n", encoding="utf-8")
            (wheels / "extra.py").write_text("evil\n", encoding="utf-8")
            with self.assertRaises(psp.SkillPreparationError) as ctx:
                psp.verify_wheels_dir(wheels, digest)
            self.assertEqual(ctx.exception.code, "unexpected_file")

    def test_bundle_file_limit_4096_vs_4097(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            wheels = Path(tmp) / "wheels"
            wheels.mkdir()
            for i in range(psp.MAX_BUNDLE_FILES):
                (wheels / f"f{i:04d}.py").write_bytes(b"")
            manifest = psp.write_wheels_bundle_manifest(wheels, [])
            self.assertEqual(len(manifest["files"]), psp.MAX_BUNDLE_FILES)

            (wheels / "f4096.py").write_bytes(b"")
            with self.assertRaises(psp.SkillPreparationError) as ctx:
                psp.write_wheels_bundle_manifest(wheels, [])
            self.assertEqual(ctx.exception.code, "bundle_file_limit_exceeded")

    def test_preparation_job_end_to_end_empty_requirements(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            ws = Path(tmp)
            source = json.dumps(
                {"script_path": "scripts/run.py", "files": {"scripts/run.py": "import json\n"}},
                separators=(",", ":"),
            )
            job = {
                "revision": 3,
                "language": "python",
                "source": source,
                "preparer_image_digest": "sha256:" + ("a" * 64),
                "policy_revision": "v1",
                "timeout_seconds": 15,
            }
            (ws / ".elitea-code.json").write_text(json.dumps(job), encoding="utf-8")

            def release_later() -> None:
                deadline = time.monotonic() + 5.0
                while time.monotonic() < deadline:
                    if (ws / ".elitea-python-preparation.json").exists():
                        (ws / ".elitea-python-preparation-release").write_bytes(b"")
                        return
                    time.sleep(0.02)

            t = threading.Thread(target=release_later, daemon=True)
            t.start()
            marker = psp.run_preparation_job(workspace=ws)
            t.join(timeout=5.0)

            self.assertEqual(marker["revision"], 1)
            self.assertEqual(marker["status"], "resolved")
            self.assertEqual(marker["bundle"]["runtime"], "cpython-3.12-skill-wheels")
            tar_path = ws / "python-dependencies" / "skill-wheels.tar"
            lock_path = ws / "python-dependencies" / "elitea-python-lock.json"
            self.assertTrue(tar_path.is_file())
            self.assertTrue(lock_path.is_file())
            self.assertEqual(
                hashlib.sha256(tar_path.read_bytes()).hexdigest(),
                next(f["sha256"] for f in marker["bundle"]["files"] if f["name"] == "skill-wheels.tar"),
            )
            with tarfile.open(tar_path, "r") as tf:
                self.assertIn("bundle.json", tf.getnames())

    def test_canonical_digest_uses_raw_utf8_parity_with_rust(self) -> None:
        files = [{"bytes": 12, "path": "pkg/donnée.py", "sha256": "a" * 64}]
        reqs = ["pkg==1.0"]
        digest = psp.compute_wheels_bundle_digest(reqs, files)
        expected_json = (
            '{"files":[{"bytes":12,"path":"pkg/donnée.py","sha256":"'
            + ("a" * 64)
            + '"}],"requirements":["pkg==1.0"],"revision":1,"runtime":"cpython-3.12-skill-wheels"}'
        ).encode("utf-8")
        self.assertEqual(digest, hashlib.sha256(expected_json).hexdigest())


if __name__ == "__main__":
    unittest.main()
