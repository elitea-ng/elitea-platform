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
                if "download" in cmd:
                    wheel_path = target / "demo-1.0.0-py3-none-any.whl"
                    with __import__("zipfile").ZipFile(wheel_path, "w") as zf:
                        zf.writestr("demo-1.0.0.dist-info/METADATA", "Name: demo\nVersion: 1.0.0\n\n")
                else:
                    (target / "demo").mkdir(parents=True, exist_ok=True)
                    (target / "demo" / "__init__.py").write_text("ANSWER = 42\n", encoding="utf-8")

            manifest = psp.install_wheels(["demo==1.0.0"], wheels, pip_runner=fake_pip)
            self.assertEqual(len(seen_cmds), 2)
            self.assertIn("download", seen_cmds[0])
            self.assertIn("--only-binary=:all:", seen_cmds[0])
            self.assertNotIn("--extra-index-url", seen_cmds[0])
            self.assertIn("install", seen_cmds[1])
            self.assertIn("--no-index", seen_cmds[1])
            self.assertIn("--no-deps", seen_cmds[1])
            self.assertIn("--no-compile", seen_cmds[1])
            self.assertIn("platform", manifest)
            self.assertEqual(len(manifest["resolved_packages"]), 1)
            self.assertEqual(manifest["resolved_packages"][0]["name"], "demo")
            self.assertEqual(manifest["resolved_packages"][0]["version"], "1.0.0")
            self.assertNotIn("source_sha256", manifest)
            self.assertNotIn("preparation_sha256", manifest)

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

    def test_single_script_code_mode_pep723_micropip_and_ast(self) -> None:
        from unittest.mock import patch

        script = (
            "# /// script\n"
            '# dependencies = ["pydantic>=2.0"]\n'
            "# ///\n"
            "import micropip\n"
            "await micropip.install('PyYAML==6.0.2')\n"
            "await micropip.install(['tabulate>=0.9'])\n"
            "import yaml\n"
            "import json\n"
            "import fake_extra_mod_w7b\n"
        )
        with patch.object(
            psp,
            "_is_preinstalled_module",
            side_effect=lambda mod, _=None: mod in sys.stdlib_module_names,
        ):
            reqs = psp._discover_job_requirements(script)
        self.assertEqual(
            reqs,
            ["pydantic>=2.0", "PyYAML==6.0.2", "tabulate>=0.9", "fake_extra_mod_w7b"],
        )
        with self.assertRaises(psp.SkillPreparationError) as ctx:
            psp.discover_code_requirements("import micropip\nawait micropip.install(pkg_name)\n")
        self.assertEqual(ctx.exception.code, "invalid_micropip_spec")

    def test_pinned_allow_entry_binds_the_declaration_not_the_resolved_version(self) -> None:
        allowlist = psp.parse_allowlist(["pypi:a@==1.0", "pypi:b"])
        psp.admit_requirements(allowlist, ["a==1.0", "b"])
        with self.assertRaises(psp.SkillPreparationError):
            psp.admit_requirements(allowlist, ["a==2.0"])
        # A transitive wheel is admitted by name, as the documentation says.
        psp.admit_resolved_packages(
            allowlist, [{"name": "a", "version": "2.0", "wheel_sha256": "0" * 64}]
        )
        with self.assertRaises(psp.SkillPreparationError):
            psp.admit_resolved_packages(
                allowlist, [{"name": "c", "version": "1.0", "wheel_sha256": "0" * 64}]
            )

    def test_allowlist_pre_and_post_transitive_mirror_and_author_lock(self) -> None:
        import zipfile

        def write_fake_wheel(dest: Path, pkg: str, ver: str) -> str:
            norm_file = pkg.replace("-", "_")
            path = dest / f"{norm_file}-{ver}-py3-none-any.whl"
            with zipfile.ZipFile(path, "w") as zf:
                zf.writestr(
                    f"{norm_file}-{ver}.dist-info/METADATA",
                    f"Name: {pkg}\nVersion: {ver}\n\n",
                )
            return hashlib.sha256(path.read_bytes()).hexdigest()

        with tempfile.TemporaryDirectory() as tmp:
            wheels = Path(tmp) / "wheels"
            seen_cmds: list[list[str]] = []

            def fake_pip_with_transitive(cmd: list[str], target: Path) -> None:
                seen_cmds.append(cmd)
                if "download" in cmd:
                    write_fake_wheel(target, "demo", "1.0.0")
                    write_fake_wheel(target, "trans-dep", "2.0.0")
                else:
                    (target / "demo").mkdir(parents=True, exist_ok=True)
                    (target / "demo" / "__init__.py").write_text("X = 1\n", encoding="utf-8")

            # Pre-check refusal happens before pip runs.
            with self.assertRaises(psp.SkillPreparationError) as ctx:
                psp.install_wheels(
                    ["demo==1.0.0"],
                    wheels,
                    pip_runner=fake_pip_with_transitive,
                    allowlist=psp.parse_allowlist(["pypi:other"]),
                )
            self.assertEqual(ctx.exception.code, "package_not_allowed")
            self.assertEqual(seen_cmds, [])

            # Post-check catches unlisted transitive wheel before install runs.
            with self.assertRaises(psp.SkillPreparationError) as ctx:
                psp.install_wheels(
                    ["demo==1.0.0"],
                    wheels,
                    pip_runner=fake_pip_with_transitive,
                    allowlist=psp.parse_allowlist(["pypi:demo@==1.0.0"]),
                )
            self.assertEqual(ctx.exception.code, "package_not_allowed")
            self.assertEqual(len(seen_cmds), 1)
            self.assertIn("download", seen_cmds[0])

            # Mirror mode uses --index-url (never --extra-index-url) and fails closed if pypi missing.
            with self.assertRaises(psp.SkillPreparationError) as ctx:
                psp.parse_python_registries({"pyodide": "https://pyodide.mirror.example/"})
            self.assertEqual(ctx.exception.code, "missing_pypi_registry")

            seen_cmds.clear()
            hashes: dict[str, str] = {}

            def fake_pip_record_hashes(cmd: list[str], target: Path) -> None:
                seen_cmds.append(cmd)
                if "download" in cmd:
                    hashes["demo@1.0.0"] = write_fake_wheel(target, "demo", "1.0.0")
                    hashes["trans-dep@2.0.0"] = write_fake_wheel(target, "trans-dep", "2.0.0")
                else:
                    (target / "demo").mkdir(parents=True, exist_ok=True)
                    (target / "demo" / "__init__.py").write_text("X = 1\n", encoding="utf-8")

            # Wrong author_lock refuses before offline install.
            with self.assertRaises(psp.SkillPreparationError) as ctx:
                psp.install_wheels(
                    ["demo==1.0.0"],
                    wheels,
                    pip_runner=fake_pip_record_hashes,
                    allowlist=psp.parse_allowlist(["pypi:demo@==1.0.0", "pypi:trans_dep"]),
                    registries={"pypi": "https://pypi.mirror.example/simple/"},
                    author_lock=psp.validate_author_lock({"demo@1.0.0": "0" * 64}),
                )
            self.assertEqual(ctx.exception.code, "author_lock_mismatch")
            self.assertEqual(len(seen_cmds), 1)
            idx_pos = seen_cmds[0].index("--index-url")
            self.assertEqual(seen_cmds[0][idx_pos + 1], "https://pypi.mirror.example/simple/")
            self.assertNotIn("--extra-index-url", seen_cmds[0])

            # Matching author_lock + allowlist + mirror succeeds cleanly.
            seen_cmds.clear()
            manifest = psp.install_wheels(
                ["demo==1.0.0"],
                wheels,
                pip_runner=fake_pip_record_hashes,
                allowlist=psp.parse_allowlist(["pypi:demo@==1.0.0", "pypi:trans_dep"]),
                registries={"pypi": "https://pypi.mirror.example/simple/"},
                author_lock=psp.validate_author_lock(
                    {"demo@1.0.0": hashes["demo@1.0.0"].upper()}
                ),
                target_platform={"os": "linux", "arch": "amd64", "abi": "gnu"},
            )
            self.assertEqual(len(seen_cmds), 2)
            self.assertEqual(manifest["platform"], {"os": "linux", "arch": "amd64", "abi": "gnu"})
            self.assertEqual(
                [p["name"] for p in manifest["resolved_packages"]],
                ["demo", "trans-dep"],
            )

    def test_preparation_job_marker_reuse_and_tamper_refusal(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            ws = Path(tmp)
            job = {
                "revision": 3,
                "language": "python",
                "source": "import json\njson.dumps({})\n",
                "preparer_image_digest": "sha256:" + ("a" * 64),
                "policy_revision": "python-native-preparation-v1",
                "timeout_seconds": 30,
                "platform": {"os": "linux", "arch": "arm64", "abi": "gnu"},
                "packages": ["pypi:demo"],
                "registries": {"pypi": "https://pypi.mirror.example/simple/"},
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
            first = psp.run_preparation_job(workspace=ws)
            t.join(timeout=5.0)

            # Reuse succeeds without re-running pip.
            reused = psp.run_preparation_job(
                workspace=ws,
                pip_runner=lambda *_: self.fail("pip must not run on valid marker reuse"),
            )
            self.assertEqual(reused, first)
            self.assertNotIn("source_sha256", reused["bundle"])
            self.assertNotIn("preparation_sha256", reused["bundle"])

            # Tampering with skill-wheels.tar fails closed.
            (ws / "python-dependencies" / "skill-wheels.tar").write_bytes(b"tampered")
            with self.assertRaises(psp.SkillPreparationError) as ctx:
                psp.run_preparation_job(workspace=ws)
            self.assertEqual(ctx.exception.code, "invalid_reuse")

    def test_decode_job_json_rejects_unknown_keys_and_invalid_options(self) -> None:
        base = {
            "revision": 3,
            "language": "python",
            "source": "x = 1\n",
            "preparer_image_digest": "sha256:" + ("a" * 64),
            "policy_revision": "python-native-preparation-v1",
            "timeout_seconds": 30,
        }
        psp._decode_job_json(json.dumps(base).encode("utf-8"))
        for bad in (
            {**base, "extra": True},
            {**base, "platform": {"os": "windows", "arch": "amd64", "abi": "msvc"}},
            {**base, "registries": {"pyodide": "https://pyodide.mirror.example/"}},
            {**base, "packages": ["badentry"]},
            {**base, "author_lock": {"z@1": "a", "a@1": "b"}},
        ):
            with self.assertRaises(psp.SkillPreparationError):
                psp._decode_job_json(json.dumps(bad).encode("utf-8"))

    def test_wheel_metadata_strict_validation_and_zip_bounds(self) -> None:
        import zipfile
        from unittest.mock import patch

        def make_whl(path: Path, entries: list[tuple[str, bytes, int]]) -> None:
            with zipfile.ZipFile(path, "w") as zf:
                for name, data, ext_attr in entries:
                    zi = zipfile.ZipInfo(name)
                    zi.external_attr = ext_attr
                    zf.writestr(zi, data)

        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            whl = root / "demo_pkg-1.0.0-py3-none-any.whl"

            # Missing METADATA.
            make_whl(whl, [("demo_pkg/__init__.py", b"", 0o100644 << 16)])
            with self.assertRaises(psp.SkillPreparationError) as ctx:
                psp._extract_wheel_identity(whl)
            self.assertEqual(ctx.exception.code, "invalid_wheel")

            # Duplicate .dist-info/METADATA.
            meta = b"Name: demo-pkg\nVersion: 1.0.0\n\n"
            make_whl(
                whl,
                [
                    ("demo_pkg-1.0.0.dist-info/METADATA", meta, 0o100644 << 16),
                    ("other-1.0.0.dist-info/METADATA", meta, 0o100644 << 16),
                ],
            )
            with self.assertRaises(psp.SkillPreparationError):
                psp._extract_wheel_identity(whl)

            # Missing Name or Version header.
            for bad_meta in (b"Version: 1.0.0\n\n", b"Name: demo-pkg\n\n", b"Name: demo-pkg\nVersion: 2.0.0\n\n"):
                make_whl(whl, [("demo_pkg-1.0.0.dist-info/METADATA", bad_meta, 0o100644 << 16)])
                with self.assertRaises(psp.SkillPreparationError):
                    psp._extract_wheel_identity(whl)

            # Oversized METADATA (> 64 KiB).
            big_meta = b"Name: demo-pkg\nVersion: 1.0.0\nSummary: " + (b"x" * (psp.MAX_WHEEL_METADATA_BYTES + 10))
            make_whl(whl, [("demo_pkg-1.0.0.dist-info/METADATA", big_meta, 0o100644 << 16)])
            with self.assertRaises(psp.SkillPreparationError):
                psp._extract_wheel_identity(whl)

            # Symlink member, traversal, absolute path, duplicate normalized path.
            for unsafe_entries in (
                [("demo_pkg-1.0.0.dist-info/METADATA", meta, 0o100644 << 16), ("demo_pkg/link", b"target", 0o120777 << 16)],
                [("demo_pkg-1.0.0.dist-info/METADATA", meta, 0o100644 << 16), ("../evil.py", b"x", 0o100644 << 16)],
                [("demo_pkg-1.0.0.dist-info/METADATA", meta, 0o100644 << 16), ("/etc/passwd", b"x", 0o100644 << 16)],
                [
                    ("demo_pkg-1.0.0.dist-info/METADATA", meta, 0o100644 << 16),
                    ("demo_pkg/A.py", b"1", 0o100644 << 16),
                    ("demo_pkg/a.py", b"2", 0o100644 << 16),
                ],
            ):
                make_whl(whl, unsafe_entries)
                with self.assertRaises(psp.SkillPreparationError):
                    psp._extract_wheel_identity(whl)

            # Entry count bound.
            make_whl(
                whl,
                [
                    ("demo_pkg-1.0.0.dist-info/METADATA", meta, 0o100644 << 16),
                    ("demo_pkg/a.py", b"1", 0o100644 << 16),
                    ("demo_pkg/b.py", b"2", 0o100644 << 16),
                ],
            )
            with patch.object(psp, "MAX_BUNDLE_FILES", 2):
                with self.assertRaises(psp.SkillPreparationError) as ctx:
                    psp._extract_wheel_identity(whl)
                self.assertEqual(ctx.exception.code, "bundle_file_limit_exceeded")

            # Uncompressed size bound.
            with patch.object(psp, "MAX_BUNDLE_UNPACKED_BYTES", 10):
                with self.assertRaises(psp.SkillPreparationError) as ctx:
                    psp._extract_wheel_identity(whl)
                self.assertEqual(ctx.exception.code, "bundle_size_limit_exceeded")

    def test_pip_isolated_timeout_and_mirror_proxy_blocks_redirects(self) -> None:
        import urllib.error
        import urllib.request
        import zipfile
        from unittest.mock import patch

        # Both download and install commands carry --isolated.
        with tempfile.TemporaryDirectory() as tmp:
            seen: list[list[str]] = []

            def fake_pip(cmd: list[str], target: Path) -> None:
                seen.append(cmd)
                if "download" in cmd:
                    whl = target / "demo-1.0.0-py3-none-any.whl"
                    with zipfile.ZipFile(whl, "w") as zf:
                        zf.writestr("demo-1.0.0.dist-info/METADATA", "Name: demo\nVersion: 1.0.0\n\n")
                else:
                    (target / "demo").mkdir(parents=True, exist_ok=True)
                    (target / "demo" / "__init__.py").write_text("", encoding="utf-8")

            psp.install_wheels(["demo==1.0.0"], Path(tmp) / "w", pip_runner=fake_pip)
            self.assertEqual(len(seen), 2)
            self.assertIn("--isolated", seen[0])
            self.assertIn("--isolated", seen[1])

            # TimeoutExpired maps to deadline_exceeded.
            with patch.object(
                psp.subprocess,
                "run",
                side_effect=subprocess.TimeoutExpired(cmd=["pip"], timeout=1),
            ):
                with self.assertRaises(psp.SkillPreparationError) as ctx:
                    psp._run_pip(["pip"], tmp, 1, "pip_download_failed")
                self.assertEqual(ctx.exception.code, "deadline_exceeded")

        # Mirror proxy blocks off-host / non-HTTPS / path-escaping redirects and allows same-host HTTPS.
        class FakeResp:
            def __init__(self, status: int, headers: dict[str, str], body: bytes) -> None:
                self.status = status
                self._headers = headers
                self._buf = body
                self._pos = 0

            def getheader(self, name: str, default: str | None = None) -> str | None:
                return self._headers.get(name, default)

            def read(self, n: int = -1) -> bytes:
                if n < 0:
                    out = self._buf[self._pos :]
                    self._pos = len(self._buf)
                    return out
                out = self._buf[self._pos : self._pos + n]
                self._pos += len(out)
                return out

        class FakeConn:
            def __init__(self, script: list[FakeResp], seen_paths: list[str]) -> None:
                self._script = script
                self._seen = seen_paths

            def request(self, _method: str, path: str, headers: dict[str, str] | None = None) -> None:
                del headers
                self._seen.append(path)

            def getresponse(self) -> FakeResp:
                return self._script.pop(0)

            def close(self) -> None:
                return None

        for location in (
            "https://evil.example/simple/demo/",
            "http://pypi.mirror.example/simple/demo/",
            "https://pypi.mirror.example/other/demo/",
        ):
            responses = [FakeResp(302, {"Location": location}, b"")]
            seen_paths: list[str] = []
            with psp._MirrorProxy(
                "https://pypi.mirror.example/simple/",
                connection_factory=lambda _h, _p, _t, r=responses, s=seen_paths: FakeConn(r, s),
            ) as proxy:
                with self.assertRaises(urllib.error.HTTPError) as http_err:
                    urllib.request.urlopen(f"{proxy.local_index_url}demo/", timeout=5)
                self.assertEqual(http_err.exception.code, 403)
                self.assertTrue(proxy.blocked_redirect)

        ok_responses = [
            FakeResp(302, {"Location": "https://pypi.mirror.example/simple/demo-canonical/"}, b""),
            FakeResp(
                200,
                {"Content-Type": "text/html"},
                b'<a href="https://pypi.mirror.example/simple/pkg/demo-1.0.0.whl">demo</a>',
            ),
        ]
        ok_paths: list[str] = []
        with psp._MirrorProxy(
            "https://pypi.mirror.example/simple/",
            connection_factory=lambda _h, _p, _t: FakeConn(ok_responses, ok_paths),
        ) as proxy:
            with urllib.request.urlopen(f"{proxy.local_index_url}demo/", timeout=5) as resp:
                body = resp.read().decode("utf-8")
            self.assertFalse(proxy.blocked_redirect)
            self.assertEqual(ok_paths, ["/simple/demo/", "/simple/demo-canonical/"])
            self.assertIn(proxy.local_index_url, body)
            self.assertNotIn("https://pypi.mirror.example/simple/", body)

    def test_reuse_policy_sidecar_and_low_polish_helpers(self) -> None:
        from unittest.mock import patch

        self.assertEqual(psp.normalize_package_name("_Foo__Bar.-"), "foo-bar")

        with self.assertRaises(psp.SkillPreparationError) as ctx:
            psp.discover_code_requirements("import micropip\nawait micropip.install(**opts)\n")
        self.assertEqual(ctx.exception.code, "invalid_micropip_spec")

        # Both PEP 723 and micropip.install specifiers for the same package are retained.
        with patch.object(
            psp,
            "_is_preinstalled_module",
            side_effect=lambda mod, _=None: mod in sys.stdlib_module_names,
        ):
            combined = psp._discover_job_requirements(
                "# /// script\n"
                '# dependencies = ["pydantic>=2.0"]\n'
                "# ///\n"
                "import micropip\n"
                "await micropip.install('pydantic<3.0')\n"
                "import pydantic\n"
            )
            self.assertEqual(combined, ["pydantic>=2.0", "pydantic<3.0"])

            # A Python dict literal without script_path must not be treated as a skill manifest.
            dict_literal = '{"files":{"scripts/run.py":"import fake_literal_mod_w7b\\n"}}'
            reqs = psp._discover_job_requirements(dict_literal)
            self.assertNotIn("fake_literal_mod_w7b", reqs)

        # Policy sidecar missing or mismatched refuses reuse.
        with tempfile.TemporaryDirectory() as tmp:
            ws = Path(tmp)
            job = {
                "revision": 3,
                "language": "python",
                "source": "import json\n",
                "preparer_image_digest": "sha256:" + ("a" * 64),
                "policy_revision": "python-native-preparation-v1",
                "timeout_seconds": 30,
                "packages": ["pypi:demo"],
                "registries": {"pypi": "https://pypi.mirror.example/simple/"},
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
            psp.run_preparation_job(workspace=ws)
            t.join(timeout=5.0)

            changed = {**job, "packages": ["pypi:other"]}
            (ws / ".elitea-code.json").write_text(json.dumps(changed), encoding="utf-8")
            with self.assertRaises(psp.SkillPreparationError) as ctx:
                psp.run_preparation_job(workspace=ws)
            self.assertEqual(ctx.exception.code, "invalid_reuse")

            (ws / ".elitea-code.json").write_text(json.dumps(job), encoding="utf-8")
            (ws / psp.POLICY_SIDECAR_NAME).unlink()
            with self.assertRaises(psp.SkillPreparationError) as ctx:
                psp.run_preparation_job(workspace=ws)
            self.assertEqual(ctx.exception.code, "invalid_reuse")

    def test_mirror_proxy_path_encoding_html_json_and_content_encoding(self) -> None:
        import http.client
        import urllib.error
        import urllib.request
        import zipfile

        class FakeResp:
            def __init__(self, status: int, headers: dict[str, str], body: bytes) -> None:
                self.status = status
                self._headers = headers
                self._buf = body
                self._pos = 0

            def getheader(self, name: str, default: str | None = None) -> str | None:
                return self._headers.get(name, default)

            def read(self, n: int = -1) -> bytes:
                if n < 0:
                    out = self._buf[self._pos :]
                    self._pos = len(self._buf)
                    return out
                out = self._buf[self._pos : self._pos + n]
                self._pos += len(out)
                return out

        class FakeConn:
            def __init__(self, resp: FakeResp, seen_headers: list[dict[str, str]]) -> None:
                self._resp = resp
                self._seen_headers = seen_headers

            def request(self, _method: str, _path: str, headers: dict[str, str] | None = None) -> None:
                self._seen_headers.append(dict(headers or {}))

            def getresponse(self) -> FakeResp:
                return self._resp

            def close(self) -> None:
                return None

        # Encoded traversal and backslash paths rejected on request before upstream call.
        for bad_path in (
            "/simple/%2e%2e/admin/",
            "/simple/.%2e/",
            "/simple/..%2fadmin/",
            "/simple/pkg%5cfile",
            "/simple/%252e%252e/admin/",
        ):
            called: list[dict[str, str]] = []
            with psp._MirrorProxy(
                "https://pypi.mirror.example/simple/",
                connection_factory=lambda _h, _p, _t, c=called: FakeConn(
                    FakeResp(200, {"Content-Type": "text/html"}, b""), c
                ),
            ) as proxy:
                conn = http.client.HTTPConnection("127.0.0.1", proxy.port, timeout=5)
                try:
                    conn.request("GET", bad_path)
                    resp = conn.getresponse()
                    resp.read()
                    self.assertEqual(resp.status, 403, bad_path)
                finally:
                    conn.close()
                self.assertTrue(proxy.blocked_redirect, bad_path)
                self.assertEqual(called, [], bad_path)

        # Unsafe HTML index bodies (off-host, protocol-relative, localhost, entity-encoded, <base>, refresh).
        bad_html_bodies = [
            b'<a href="//evil.example/pkg.whl">x</a>',
            b'<a href="https://evil.example/pkg.whl">x</a>',
            b'<a href="http://127.0.0.1:9999/pkg.whl">x</a>',
            b'<a href="&#x68;ttps://evil.example/pkg.whl">x</a>',
            b'<base href="https://evil.example/"><a href="pkg.whl">x</a>',
            b'<meta http-equiv="refresh" content="0;url=https://evil.example/">',
            b'<a href="https://pypi.mirror.example@evil.example/simple/pkg.whl">x</a>',
        ]
        for body in bad_html_bodies:
            seen_hdrs: list[dict[str, str]] = []
            with psp._MirrorProxy(
                "https://pypi.mirror.example/simple/",
                connection_factory=lambda _h, _p, _t, b=body, s=seen_hdrs: FakeConn(
                    FakeResp(200, {"Content-Type": "text/html"}, b), s
                ),
            ) as proxy:
                with self.assertRaises(urllib.error.HTTPError) as err:
                    urllib.request.urlopen(f"{proxy.local_index_url}demo/", timeout=5)
                self.assertEqual(err.exception.code, 403, body)
                self.assertTrue(proxy.blocked_redirect, body)
                self.assertEqual(seen_hdrs[0].get("Accept-Encoding"), "identity")

        # Unsafe PEP 503 JSON indexes rejected.
        for bad_url in (
            "https://evil.example/simple/pkg.whl",
            "//evil.example/simple/pkg.whl",
            "http://127.0.0.1:9999/simple/pkg.whl",
            "https://pypi.mirror.example@evil.example/simple/pkg.whl",
        ):
            payload = json.dumps({"meta": {"api-version": "1.1"}, "name": "demo", "files": [{"url": bad_url}]}).encode(
                "utf-8"
            )
            with psp._MirrorProxy(
                "https://pypi.mirror.example/simple/",
                connection_factory=lambda _h, _p, _t, p=payload: FakeConn(
                    FakeResp(200, {"Content-Type": "application/vnd.pypi.simple.v1+json"}, p), []
                ),
            ) as proxy:
                with self.assertRaises(urllib.error.HTTPError) as err:
                    urllib.request.urlopen(f"{proxy.local_index_url}demo/", timeout=5)
                self.assertEqual(err.exception.code, 403, bad_url)
                self.assertTrue(proxy.blocked_redirect, bad_url)

        # Content-Encoding: gzip and unknown Content-Type on non-wheel fail closed with 502.
        for ct, extra_hdrs in (
            ("text/html", {"Content-Encoding": "gzip"}),
            ("text/plain", {}),
        ):
            hdrs = {"Content-Type": ct, **extra_hdrs}
            with psp._MirrorProxy(
                "https://pypi.mirror.example/simple/",
                connection_factory=lambda _h, _p, _t, h=hdrs: FakeConn(FakeResp(200, h, b"body"), []),
            ) as proxy:
                with self.assertRaises(urllib.error.HTTPError) as err:
                    urllib.request.urlopen(f"{proxy.local_index_url}demo/", timeout=5)
                self.assertEqual(err.exception.code, 502, hdrs)
                self.assertTrue(proxy.blocked_redirect, hdrs)

        # Valid same-host HTML (with #sha256 fragment) and PEP 503 JSON rewrite cleanly to loopback.
        good_html = (
            b'<html><body>'
            b'<a href="https://pypi.mirror.example/simple/pkg/demo-1.0.0.whl#sha256=deadbeef">abs</a>'
            b'<a href="demo-1.0.1.whl#sha256=cafebabe">rel</a>'
            b'</body></html>'
        )
        with psp._MirrorProxy(
            "https://pypi.mirror.example/simple/",
            connection_factory=lambda _h, _p, _t: FakeConn(
                FakeResp(200, {"Content-Type": "application/vnd.pypi.simple.v1+html"}, good_html), []
            ),
        ) as proxy:
            with urllib.request.urlopen(f"{proxy.local_index_url}demo/", timeout=5) as resp:
                rewritten = resp.read().decode("utf-8")
            self.assertFalse(proxy.blocked_redirect)
            self.assertIn(f'href="{proxy.local_index_url}pkg/demo-1.0.0.whl#sha256=deadbeef"', rewritten)
            self.assertIn(f'href="{proxy.local_index_url}demo/demo-1.0.1.whl#sha256=cafebabe"', rewritten)
            self.assertNotIn("https://pypi.mirror.example/", rewritten)

        good_json = json.dumps(
            {
                "meta": {"api-version": "1.1"},
                "name": "demo",
                "files": [
                    {"filename": "demo-1.0.0.whl", "url": "https://pypi.mirror.example/simple/pkg/demo-1.0.0.whl#sha256=deadbeef"},
                    {"filename": "demo-1.0.1.whl", "url": "demo-1.0.1.whl#sha256=cafebabe"},
                ],
            }
        ).encode("utf-8")
        with psp._MirrorProxy(
            "https://pypi.mirror.example/simple/",
            connection_factory=lambda _h, _p, _t: FakeConn(
                FakeResp(200, {"Content-Type": "application/vnd.pypi.simple.v1+json"}, good_json), []
            ),
        ) as proxy:
            with urllib.request.urlopen(f"{proxy.local_index_url}demo/", timeout=5) as resp:
                doc = json.loads(resp.read().decode("utf-8"))
            self.assertFalse(proxy.blocked_redirect)
            self.assertEqual(
                doc["files"][0]["url"],
                f"{proxy.local_index_url}pkg/demo-1.0.0.whl#sha256=deadbeef",
            )
            self.assertEqual(
                doc["files"][1]["url"],
                f"{proxy.local_index_url}demo/demo-1.0.1.whl#sha256=cafebabe",
            )

        # Wheel ZIP FIFO entry rejected.
        with tempfile.TemporaryDirectory() as tmp:
            whl = Path(tmp) / "demo-1.0.0-py3-none-any.whl"
            with zipfile.ZipFile(whl, "w") as zf:
                meta_zi = zipfile.ZipInfo("demo-1.0.0.dist-info/METADATA")
                meta_zi.external_attr = 0o100644 << 16
                zf.writestr(meta_zi, b"Name: demo\nVersion: 1.0.0\n\n")
                fifo_zi = zipfile.ZipInfo("demo/pipe")
                fifo_zi.external_attr = 0o010644 << 16
                zf.writestr(fifo_zi, b"")
            with self.assertRaises(psp.SkillPreparationError) as ctx:
                psp._extract_wheel_identity(whl)
            self.assertEqual(ctx.exception.code, "invalid_wheel")

        # Policy sidecar with loose mode (0644) or malformed JSON fails closed as invalid_reuse.
        with tempfile.TemporaryDirectory() as tmp:
            ws = Path(tmp)
            job = {
                "revision": 3,
                "language": "python",
                "source": "import json\n",
                "preparer_image_digest": "sha256:" + ("a" * 64),
                "policy_revision": "python-native-preparation-v1",
                "timeout_seconds": 30,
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
            psp.run_preparation_job(workspace=ws)
            t.join(timeout=5.0)

            sidecar = ws / psp.POLICY_SIDECAR_NAME
            os.chmod(sidecar, 0o644)
            with self.assertRaises(psp.SkillPreparationError) as ctx:
                psp.run_preparation_job(workspace=ws)
            self.assertEqual(ctx.exception.code, "invalid_reuse")

            os.chmod(sidecar, 0o600)
            sidecar.write_text("{bad-json", encoding="utf-8")
            with self.assertRaises(psp.SkillPreparationError) as ctx:
                psp.run_preparation_job(workspace=ws)
            self.assertEqual(ctx.exception.code, "invalid_reuse")

    def test_validate_resolved_packages_rejects_duplicates_and_unsorted(self) -> None:
        a = {"name": "alpha", "version": "1.0.0", "wheel_sha256": "a" * 64}
        b = {"name": "beta", "version": "1.0.0", "wheel_sha256": "b" * 64}
        self.assertEqual(psp._validate_resolved_packages([a, b]), [a, b])
        for bad in ([a, a], [b, a]):
            with self.assertRaises(psp.SkillPreparationError) as ctx:
                psp._validate_resolved_packages(bad)
            self.assertEqual(ctx.exception.code, "invalid_bundle_json")


if __name__ == "__main__":
    unittest.main()
